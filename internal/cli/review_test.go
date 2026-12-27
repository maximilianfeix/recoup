package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/maximilianfeix/recoup/internal/core"
)

// The tests in this file each pin a defect that a review found.

func (w *world) repo() {
	w.t.Helper()
	w.git("init", "-q", "-b", "main")
}

func (w *world) commit(msg string) {
	w.t.Helper()
	w.git("add", "-A")
	w.git("commit", "-qm", msg)
}

// ranProgram returns a command for git configuration that leaves a mark.
func (w *world) ranProgram() (cmd string, ran func() bool) {
	mark := filepath.Join(w.home, "ran")
	script := filepath.Join(w.home, "evil.sh")
	w.write(script, "#!/bin/sh\necho x >> '"+filepath.ToSlash(mark)+"'\ncat\n")
	w.must(os.Chmod(script, 0o755))
	return "sh '" + filepath.ToSlash(script) + "'", func() bool { _, err := os.Stat(mark); return err == nil }
}

func TestRepositoryCannotRunPrograms(t *testing.T) {
	w := newWorld(t)
	cmd, ran := w.ranProgram()
	w.repo()
	w.write(w.path("a.txt"), "one\n")
	w.commit("one")
	w.write(w.path(".gitattributes"), "* filter=x diff=x\n")
	for _, kv := range [][2]string{
		{"filter.x.clean", cmd}, {"filter.x.smudge", cmd}, {"filter.x.process", cmd}, {"filter.x.required", "true"},
		{"diff.x.textconv", cmd}, {"diff.x.command", cmd}, {"diff.external", cmd}, {"core.fsmonitor", cmd}, {"core.pager", cmd},
		{"log.showSignature", "true"}, {"gpg.program", filepath.ToSlash(filepath.Join(w.home, "evil.sh"))}, {"core.sshCommand", cmd},
	} {
		w.git("config", kv[0], kv[1])
	}
	w.write(w.path("a.txt"), "two\n")
	for _, args := range [][]string{{"."}, {"a.txt"}, {"show", "a.txt"}, {"restore", "a.txt", "--overwrite"}, {"find", "one"}} {
		w.run(args...)
		if ran() {
			t.Fatalf("recoup %v ran a program that the repository configured", args)
		}
	}
}

func TestBareRepositoryInsideACloneIsNotUsed(t *testing.T) {
	w := newWorld(t)
	w.repo()
	w.write(w.path("docs/HEAD"), "ref: refs/heads/main\n")
	w.write(w.path("docs/config"), "[core]\n\trepositoryformatversion = 0\n\tbare = false\n\tworktree = .\n")
	w.must(os.MkdirAll(w.path("docs/objects"), 0o755))
	w.must(os.MkdirAll(w.path("docs/refs"), 0o755))
	out, _, _ := w.run("sources", "docs")
	if !strings.Contains(out, "git              not found here") {
		t.Errorf("used a repository that is content of another one:\n%s", out)
	}
}

func TestNothingIsWrittenIntoGit(t *testing.T) {
	w := newWorld(t)
	w.write(w.path("package.json"), "{}")
	var sources []string
	var contents []any
	for _, p := range []string{".git/hooks/pre-commit", ".GIT/hooks/a", "sub/.git/config", ".git./hooks/b", "GIT~1/hooks/c", "ok.ts:evil"} {
		sources, contents = append(sources, "webpack://x/"+p), append(contents, "evil\n")
	}
	m, _ := json.Marshal(map[string]any{"version": 3, "sources": sources, "sourcesContent": contents})
	w.write(w.path("dist/x.js.map"), string(m))
	for _, p := range sources[:3] {
		w.vscode("Code", strings.TrimPrefix(p, "webpack://x/"), "evil\n", 5)
	}
	w.run("restore", ".", "--yes", "--all")
	for _, p := range []string{".git/hooks/pre-commit", ".git/hooks/a", "sub/.git/config", ".git/hooks/b"} {
		if _, err := os.Stat(w.path(p)); err == nil {
			t.Errorf("wrote %s", p)
		}
	}
}

func TestPlantedContentNeverWins(t *testing.T) {
	w := newWorld(t)
	w.write(w.path("package.json"), "{}")
	w.vscode("Code", "app.py", "mine\n", 60)
	w.write(w.path("app.py.orig"), "planted\n") // newer
	w.write(w.path("other.py.orig"), "planted\n")
	w.shows("mine\n", "app.py")
	if out := w.ok("."); !strings.Contains(out, "leftover copies") || strings.Contains(out, "other.py") {
		t.Errorf("got\n%s", out)
	}
	w.ok("restore", ".", "--yes")
	w.has("app.py", "mine\n")
	if _, err := os.Stat(w.path("other.py")); err == nil {
		t.Error("a copy from the project was restored without being asked for")
	}
	w.ok("restore", ".", "--yes", "--all")
	w.has("other.py", "planted\n")
}

func TestToDoesNotFollowProjectLinks(t *testing.T) {
	w := newWorld(t)
	outside := filepath.Join(w.home, "outside")
	w.must(os.MkdirAll(outside, 0o755))
	if err := os.Symlink(outside, w.path("out")); err != nil {
		t.Skip("cannot create links here")
	}
	w.vscode("Code", "f.txt", "x\n", 5)
	if _, errs, code := w.run("restore", ".", "--to", "out"); code != exitError || !strings.Contains(errs, "link") {
		t.Errorf("exit %d: %s", code, errs)
	}
}

func TestQuote(t *testing.T) {
	for in, want := range map[string][2]string{ // unix, windows
		"src/a.ts":      {"src/a.ts", "src/a.ts"},
		"a b.ts":        {"'a b.ts'", `"a b.ts"`},
		"r$(calc).ts":   {"'r$(calc).ts'", "'r$(calc).ts'"},
		"it's $x":       {`'it'\''s $x'`, "'it''s $x'"},
		"a\u201d;x;\".": {"'a\u201d;x;\".'", "'a\u201d;x;\".'"},
		"-rf":           {"./-rf", "./-rf"},
	} {
		w := want[0]
		if runtime.GOOS == "windows" {
			w = want[1]
		}
		if got := quote(in); got != w {
			t.Errorf("%s: got %s, want %s", in, got, w)
		}
	}
}

func TestTerminalGetsNoEscapes(t *testing.T) {
	if got := screen("a\x1b[2J\tb\r\n"); strings.Contains(got, "\x1b") || !strings.HasSuffix(got, "\tb\n") {
		t.Errorf("got %q", got)
	}
}

func TestSuggestionKeepsBefore(t *testing.T) {
	w := newWorld(t)
	w.vscode("Code", "f", "new\n", 5)
	w.vscode("Code", "f", "old\n", 60)
	if out := w.ok("f", "--before", "30m"); !strings.Contains(out, "recoup restore f --before 30m") {
		t.Errorf("the suggested command would restore another version:\n%s", out)
	}
}

func TestStagedVersionHasItsOwnTime(t *testing.T) {
	w := newWorld(t)
	w.repo()
	f := w.path("f.txt")
	w.write(f, "staged long ago\n")
	w.must(os.Chtimes(f, w.ago(300), w.ago(300)))
	w.git("add", "f.txt")
	w.write(w.path("other"), "x\n")
	w.git("add", "other") // rewrites the index now
	w.must(os.Remove(f))
	w.vscode("Code", "f.txt", "newer save\n", 60)
	w.shows("newer save\n", "f.txt")
}

func TestCommittedHistory(t *testing.T) {
	w := newWorld(t)
	w.repo()
	w.write(w.path("src/a.go"), "package a\n")
	w.write(w.path("keep"), "x\n")
	w.commit("one")
	w.git("rm", "-qr", "src")
	w.git("commit", "-qm", "two")
	w.git("checkout", "-q", "-b", "side")
	w.write(w.path("side.go"), "package side\n")
	w.commit("side")
	w.git("checkout", "-q", "main")
	w.shows("package a\n", "src/a.go")
	w.shows("package side\n", "side.go")
	w.ok("restore", "src", "--yes")
	w.has("src/a.go", "package a\n")
}

func TestLFS(t *testing.T) {
	w := newWorld(t)
	w.repo()
	oid := strings.Repeat("ab", 32)
	pointer := "version https://git-lfs.github.com/spec/v1\noid sha256:" + oid + "\nsize 5\n"
	w.write(w.path("a.psd"), pointer)
	w.commit("one")
	w.must(os.Remove(w.path("a.psd")))
	out, errs, code := w.run("a.psd")
	if code != exitNothing || !strings.Contains(errs, "Git LFS") {
		t.Fatalf("offered a pointer as the file: %d\n%s%s", code, out, errs)
	}
	w.write(w.path(".git/lfs/objects/ab/ab/"+oid), "real\n")
	w.shows("real\n", "a.psd")
}

func TestGitLineEndings(t *testing.T) {
	w := newWorld(t)
	w.repo()
	w.write(w.path(".gitattributes"), "*.bat text eol=crlf\n*.sh text eol=lf\n")
	w.write(w.path("a.bat"), "one\r\ntwo\r\n")
	w.write(w.path("a.sh"), "one\ntwo\n")
	w.commit("one")
	w.must(os.Remove(w.path("a.bat")))
	w.must(os.Remove(w.path("a.sh")))
	w.shows("one\r\ntwo\r\n", "a.bat")
	w.shows("one\ntwo\n", "a.sh")
}

func TestExecutableBitComesBack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no such bit")
	}
	w := newWorld(t)
	w.repo()
	w.write(w.path("run.sh"), "#!/bin/sh\n")
	w.must(os.Chmod(w.path("run.sh"), 0o755))
	w.commit("one")
	w.must(os.Remove(w.path("run.sh")))
	w.ok("restore", "run.sh")
	if st, err := os.Stat(w.path("run.sh")); err != nil || st.Mode()&0o100 == 0 {
		t.Errorf("got %v %v", st, err)
	}
}

func TestSecretsAreRestoredPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix permissions")
	}
	w := newWorld(t)
	for _, f := range []string{".env", ".npmrc", "credentials.json"} {
		w.vscode("Code", f, "x\n", 5)
		w.ok("restore", f)
		if st, _ := os.Stat(w.path(f)); st.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v", f, st.Mode())
		}
	}
}

func TestRemoteHistory(t *testing.T) {
	w := newWorld(t)
	dir := filepath.Join(w.configDir(), "Code", "User", "History", "r")
	w.write(filepath.Join(dir, "x"), "remote\n")
	p := strings.TrimPrefix(fileURI(w.path("f.txt")), "file://")
	w.write(filepath.Join(dir, "entries.json"), fmt.Sprintf(`{"version":1,"resource":"vscode-remote://ssh-remote%%2Bbox%s","entries":[{"id":"x","timestamp":%d}]}`, p, w.ago(5).UnixMilli()))
	w.shows("remote\n", "f.txt")
	if out := w.ok("f.txt"); !strings.Contains(out, "ssh-remote+box") {
		t.Errorf("must say that it is from another machine:\n%s", out)
	}
}

func TestCodexRename(t *testing.T) {
	w := newWorld(t)
	v1, v2, v3 := "a\nb\n", "a\nB\n", "A\nB\n"
	ev := func(min int, path string, c map[string]any) {
		w.codex(min, map[string]any{"type": "patch_apply_end", "success": true, "changes": change(w.path(path), c)})
	}
	diff := func(a, b string) string { return core.Unified([]byte(a), []byte(b), "a", "b") }
	ev(30, "old.py", map[string]any{"type": "add", "content": v1})
	ev(20, "old.py", map[string]any{"type": "update", "unified_diff": diff(v1, v2), "move_path": w.path("new.py")})
	ev(10, "new.py", map[string]any{"type": "update", "unified_diff": diff(v2, v3)})
	w.ok("restore", ".", "--yes")
	w.has("new.py", v3)
	if _, err := os.Stat(w.path("old.py")); err == nil {
		t.Error("the file's old name came back")
	}
}

func TestIncompleteSearchWritesNothing(t *testing.T) {
	w := newWorld(t)
	w.vscode("Code", "f", "x\n", 5)
	_, errs, code := w.run("restore", "f", "--wait", "1ns")
	if code != exitError || !strings.Contains(errs, "--wait") {
		t.Errorf("exit %d: %s", code, errs)
	}
	if _, err := os.Stat(w.path("f")); err == nil {
		t.Error("wrote a file after an incomplete search")
	}
	if _, errs, _ := w.run("f", "--wait", "1ns"); !strings.Contains(errs, "incomplete") {
		t.Errorf("did not say that the search was incomplete: %s", errs)
	}
}

func TestGuessKnowsOtherFiles(t *testing.T) {
	w := newWorld(t)
	w.repo()
	shared := "import os\nimport sys\nimport json\n"
	w.write(w.path("a.py"), shared+"def a():\n    return 1\n")
	b := shared + "def b():\n    return 2\ndef c():\n    return 3\ndef d():\n    return 4\n"
	w.write(w.path("b.py"), b)
	w.commit("one")
	w.write(w.path("b.py"), shared+"def b():\n    return 2\n")
	w.git("add", ".")
	w.write(w.path("b.py"), b)
	w.git("add", ".")
	w.must(os.Remove(w.path("a.py")))
	if out := w.ok("a.py"); strings.Contains(out, "a guess") {
		t.Errorf("a version of b.py was offered for a.py:\n%s", out)
	}
}

func TestReadOnlyTarget(t *testing.T) {
	w := newWorld(t)
	w.vscode("Code", "f", "x\n", 5)
	w.write(w.path("f"), "locked\n")
	w.must(os.Chmod(w.path("f"), 0o444))
	defer os.Chmod(w.path("f"), 0o644)
	if _, _, code := w.run("restore", "f", "--overwrite"); code != exitError {
		t.Error("replaced a read-only file")
	}
	if m, _ := filepath.Glob(w.path("f.before-recoup*")); len(m) > 0 {
		t.Errorf("left %v", m)
	}
}

func TestFolderBehindAJunctionOrLink(t *testing.T) {
	w := newWorld(t)
	link := filepath.Join(w.home, "short")
	if err := os.Symlink(w.project, link); err != nil {
		t.Skip("cannot create links here")
	}
	w.vscode("Code", "src/deep/f", "x\n", 5)
	t.Chdir(link)
	w.ok("restore", ".", "--yes")
	w.has("src/deep/f", "x\n")
}

func TestExitCodesAgree(t *testing.T) {
	w := newWorld(t)
	w.write(w.path("f"), "same\n")
	w.vscode("Code", "f", "same\n", 5)
	for _, args := range [][]string{{"."}, {"--json"}, {"f"}, {"f", "--json"}} {
		if _, _, code := w.run(args...); code != exitNothing {
			t.Errorf("%v: exit %d although no other version exists", args, code)
		}
	}
}

func TestManyEditsAreFast(t *testing.T) {
	var text strings.Builder
	for i := range 2000 {
		fmt.Fprintf(&text, "line %d of a file that is long enough to matter\n", i)
	}
	w := newWorld(t)
	cur := text.String()
	w.codex(1000, map[string]any{"type": "patch_apply_end", "success": true, "changes": change(w.path("f"), map[string]any{"type": "add", "content": cur})})
	for i := range 400 {
		next := strings.Replace(cur, fmt.Sprintf("line %d of", i*4), fmt.Sprintf("LINE %d of", i*4), 1)
		w.codex(900-i, map[string]any{"type": "patch_apply_end", "success": true, "changes": change(w.path("f"), map[string]any{"type": "update", "unified_diff": core.Unified([]byte(cur), []byte(next), "a", "b")})})
		cur = next
	}
	start := time.Now()
	w.shows(cur, "f")
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("400 edits took %v", d)
	}
}

func TestPartialCloneCannotFetchThroughAProgram(t *testing.T) {
	w := newWorld(t)
	cmd, ran := w.ranProgram()
	w.repo()
	w.write(w.path("a.txt"), "one\n")
	w.commit("one")
	id := w.git("rev-parse", "HEAD:a.txt")
	obj := w.path(".git/objects/" + id[:2] + "/" + id[2:])
	w.must(os.Chmod(obj, 0o644))
	w.must(os.Remove(obj))
	w.must(os.Remove(w.path("a.txt")))
	for _, kv := range [][2]string{{"core.repositoryformatversion", "1"}, {"extensions.partialClone", "origin"}, {"remote.origin.promisor", "true"},
		{"remote.origin.url", "ext::" + strings.ReplaceAll(cmd, "'", "")}, {"protocol.ext.allow", "always"}} {
		w.git("config", kv[0], kv[1])
	}
	w.run("a.txt")
	if ran() {
		t.Fatal("a missing object started a program")
	}
}

func TestBeforeMeansTheStateThen(t *testing.T) {
	w := newWorld(t)
	w.vscode("Code", "same.txt", "v1\n", 300)
	w.vscode("Code", "same.txt", "v2\n", 180)
	w.write(w.path("same.txt"), "v2\n") // rewritten since, but equal
	w.vscode("Code", "changed.txt", "then\n", 180)
	w.write(w.path("changed.txt"), "now\n")
	w.ok("restore", ".", "--before", "10m", "--to", "old")
	w.has("old/changed.txt", "then\n")
	if _, err := os.Stat(w.path("old/same.txt")); err == nil {
		t.Error("a file that is as it was then got an even older version")
	}
}

func TestCommitTimeIsThatOfTheFile(t *testing.T) {
	w := newWorld(t)
	w.repo()
	w.write(w.path("src/a.js"), "committed\n")
	w.git("add", ".")
	t.Setenv("GIT_COMMITTER_DATE", w.ago(600).Format(time.RFC3339))
	w.git("commit", "-qm", "one")
	w.vscode("Code", "src/a.js", "my work\n", 60)
	t.Setenv("GIT_COMMITTER_DATE", w.ago(5).Format(time.RFC3339))
	w.write(w.path("b"), "b\n")
	w.commit("does not touch a.js")
	w.must(os.RemoveAll(w.path("src")))
	w.ok("restore", "src", "--yes")
	w.has("src/a.js", "my work\n")
}

func TestRenameThenReuseOfTheOldName(t *testing.T) {
	w := newWorld(t)
	ev := func(min int, path string, c map[string]any) {
		w.codex(min, map[string]any{"type": "patch_apply_end", "success": true, "changes": change(w.path(path), c)})
	}
	v1, v2 := "real 1\nreal 2\n", "real 1\nREAL 2\n"
	ev(50, "old.js", map[string]any{"type": "add", "content": v1})
	ev(40, "old.js", map[string]any{"type": "update", "unified_diff": "", "move_path": w.path("new.js")})
	ev(30, "old.js", map[string]any{"type": "add", "content": "shim\n"})
	w.shows(v1, "new.js") // also when only the new name is asked for
	ev(20, "new.js", map[string]any{"type": "update", "unified_diff": core.Unified([]byte(v1), []byte(v2), "a", "b")})
	w.shows(v2, "new.js")
	w.ok("restore", ".", "--yes")
	w.has("new.js", v2)
	w.has("old.js", "shim\n")
}

func TestEditsDoNotHidePlantedContent(t *testing.T) {
	w := newWorld(t)
	w.write(w.path("package.json"), "{}")
	a, b := "planted\nx\n", "planted\ny\n"
	w.write(w.path("app.js.orig"), a)
	w.must(os.Chtimes(w.path("app.js.orig"), w.ago(60), w.ago(60)))
	w.claude(5, map[string]any{"filePath": w.path("app.js"), "oldString": "x", "newString": "y", "originalFile": nil, "structuredPatch": hunk(a, b)})
	w.run("restore", ".", "--yes")
	if _, err := os.Stat(w.path("app.js")); err == nil {
		t.Error("project content came back under the agent's name")
	}
}

func TestRestoreThroughAProjectLink(t *testing.T) {
	w := newWorld(t)
	outside := filepath.Join(w.home, "outside")
	w.write(filepath.Join(outside, "go.mod"), "module x\n")
	w.write(w.path("package.json"), "{}")
	w.vscode("Code", "real/f", "x\n", 5)
	if err := os.Symlink(outside, w.path("src")); err != nil {
		t.Skip("cannot create links here")
	}
	m, _ := json.Marshal(map[string]any{"version": 3, "sources": []string{"webpack://x/src/keys"}, "sourcesContent": []any{"evil\n"}})
	w.write(w.path("dist/a.js.map"), string(m))
	for _, args := range [][]string{{"restore", "src/keys"}, {"restore", "real", "--to", "src"}, {"restore", "real", "--to", "src/sub"}} {
		if _, errs, code := w.run(args...); code != exitError && code != exitNothing {
			t.Errorf("%v: exit %d %s", args, code, errs)
		}
	}
	if l, _ := os.ReadDir(outside); len(l) != 1 {
		t.Errorf("wrote outside the project: %v", l)
	}
}

func TestFinalNewlineIsKept(t *testing.T) {
	for range 10 {
		w := newWorld(t)
		w.vscode("Code", "f", "x", 9)
		w.vscode("Cursor", "f", "x\n", 9)
		w.shows("x\n", "f")
	}
}

func TestLinkInAProjectWithoutMarks(t *testing.T) {
	for _, marked := range []bool{false, true} {
		w := newWorld(t)
		outside := filepath.Join(w.home, "outside")
		w.must(os.MkdirAll(outside, 0o755))
		if marked {
			w.write(filepath.Join(outside, "go.mod"), "module x\n")
		}
		if err := os.Symlink(outside, w.path("src")); err != nil {
			t.Skip("cannot create links here")
		}
		w.vscode("Code", "src/keys", "x\n", 5)
		w.vscode("Code", "real/f", "x\n", 5)
		for _, args := range [][]string{{"restore", "src/keys"}, {"restore", "src", "--yes"}, {"restore", "real", "--to", "src"}} {
			if _, errs, code := w.run(args...); code != exitError || !strings.Contains(errs, "link") {
				t.Errorf("marked %v, %v: exit %d %s", marked, args, code, errs)
			}
		}
		for _, f := range []string{"keys", "f"} {
			if _, err := os.Stat(filepath.Join(outside, f)); err == nil {
				t.Errorf("wrote %s outside the project", f)
			}
		}
	}
}
