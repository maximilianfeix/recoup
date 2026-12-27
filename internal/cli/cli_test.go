package cli

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/klauspost/compress/zstd"

	"github.com/maximilianfeix/recoup/internal/core"
	"github.com/maximilianfeix/recoup/internal/source"
)

// world is a made-up home folder with one project in it.
type world struct {
	t       *testing.T
	home    string
	project string
	now     time.Time
	n       int
}

func newWorld(t *testing.T) *world {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, home: filepath.Join(root, "home"), project: filepath.Join(root, "home", "shop"), now: time.Now()}
	w.must(os.MkdirAll(w.project, 0o755))
	t.Chdir(w.project)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	return w
}

func (w *world) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) write(path, content string) {
	w.t.Helper()
	w.must(os.MkdirAll(filepath.Dir(path), 0o755))
	w.must(os.WriteFile(path, []byte(content), 0o644))
}

func (w *world) path(rel string) string { return filepath.Join(w.project, filepath.FromSlash(rel)) }

func (w *world) git(args ...string) string {
	w.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", w.project, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "core.autocrlf=false", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (w *world) ago(min int) time.Time { return w.now.Add(-time.Duration(min) * time.Minute) }

func (w *world) configDir() string {
	switch runtime.GOOS {
	case "windows":
		return filepath.Join(w.home, "AppData", "Roaming")
	case "darwin":
		return filepath.Join(w.home, "Library", "Application Support")
	}
	return filepath.Join(w.home, ".config")
}

func fileURI(p string) string {
	p = filepath.ToSlash(p)
	if p[0] != '/' {
		p = "/" + strings.ToLower(p[:1]) + "%3A" + (&url.URL{Path: p[2:]}).EscapedPath()
		return "file://" + p
	}
	return "file://" + (&url.URL{Path: p}).EscapedPath()
}

func (w *world) vscode(app, rel, content string, minutes int) {
	w.t.Helper()
	w.n++
	dir := filepath.Join(w.configDir(), app, "User", "History", fmt.Sprintf("h%d", w.n))
	w.write(filepath.Join(dir, "Ab1c.ts"), content)
	b, _ := json.Marshal(map[string]any{"version": 1, "resource": fileURI(w.path(rel)), "entries": []any{map[string]any{"id": "Ab1c.ts", "timestamp": w.ago(minutes).UnixMilli()}}})
	w.write(filepath.Join(dir, "entries.json"), string(b))
}

func (w *world) log(file string, minutes int, fields map[string]any) {
	w.t.Helper()
	fields["timestamp"] = w.ago(minutes).UTC().Format(time.RFC3339Nano)
	b, err := json.Marshal(fields)
	w.must(err)
	w.must(os.MkdirAll(filepath.Dir(file), 0o755))
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	w.must(err)
	_, err = f.Write(append(b, '\n'))
	w.must(err)
	w.must(f.Close())
}

func (w *world) claude(minutes int, result any) {
	w.log(filepath.Join(w.home, ".claude", "projects", "p", "s1.jsonl"), minutes, map[string]any{"type": "user", "toolUseResult": result})
}

func (w *world) codex(minutes int, payload any) {
	w.log(filepath.Join(w.home, ".codex", "sessions", "2026", "r.jsonl"), minutes, map[string]any{"type": "event_msg", "payload": payload})
}

func (w *world) run(args ...string) (string, string, int) {
	w.t.Helper()
	var out, errb bytes.Buffer
	env := source.Env{Home: w.home, GOOS: runtime.GOOS, Getenv: func(string) string { return "" }}
	a := app{out: &out, err: &errb, now: w.now, env: env, in: strings.NewReader("")}
	code := a.run(args)
	return out.String(), errb.String(), code
}

func (w *world) ok(args ...string) string {
	w.t.Helper()
	out, errs, code := w.run(args...)
	if code != exitOK {
		w.t.Fatalf("recoup %v: exit %d\n%s%s", args, code, out, errs)
	}
	return out
}

func (w *world) shows(want, path string, n ...string) {
	w.t.Helper()
	if got := w.ok(append([]string{"show", path}, n...)...); got != want {
		w.t.Fatalf("show %s %v:\ngot  %q\nwant %q", path, n, got, want)
	}
}

func hunk(old, new string) []any {
	d := core.Unified([]byte(old), []byte(new), "", "")
	hs, _ := core.ParseUnified(d)
	var out []any
	for _, h := range hs {
		out = append(out, map[string]any{"oldStart": h.OldStart, "newStart": h.NewStart, "lines": h.Lines})
	}
	return out
}

func TestVSCodeHistory(t *testing.T) {
	w := newWorld(t)
	w.vscode("Code", "src/a b.ts", "one\n", 30)
	w.vscode("Cursor", "src/a b.ts", "two\n", 10)
	w.vscode("Code", "../elsewhere.ts", "no\n", 5)
	w.shows("two\n", "src/a b.ts")
	w.shows("one\n", "src/a b.ts", "2")
	out := w.ok("src/a b.ts")
	for _, want := range []string{"gone from disk", "Cursor, local history", "VS Code, local history", "10 min ago"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestUnsavedBuffer(t *testing.T) {
	w := newWorld(t)
	w.write(filepath.Join(w.configDir(), "Code", "Backups", "ws", "file", "1a2b"), fileURI(w.path("n.md"))+` {"mtime":1}`+"\nnever saved\n")
	w.shows("never saved\n", "n.md")
}

func TestClaudeCurrentFormatHasNoOriginal(t *testing.T) {
	w := newWorld(t)
	v1, v2, v3 := "a\nb\nc\n", "a\nB\nc\n", "z\nB\nc\n"
	f := w.path("f.go")
	w.claude(30, map[string]any{"type": "text", "file": map[string]any{"filePath": f, "content": v1, "startLine": 1, "numLines": 3, "totalLines": 3}})
	w.claude(20, map[string]any{"filePath": f, "oldString": "b", "newString": "B", "originalFile": nil, "structuredPatch": hunk(v1, v2)})
	w.claude(10, map[string]any{"filePath": f, "oldString": "a", "newString": "z", "originalFile": nil, "structuredPatch": hunk(v2, v3)})
	w.shows(v3, "f.go")
	w.shows(v2, "f.go", "2")
	w.shows(v1, "f.go", "3")
}

// The user's own text survives when an agent replaces the whole file: the log
// holds the new file and the patch, and the patch can be undone.
func TestClaudeOverwriteIsUndone(t *testing.T) {
	w := newWorld(t)
	mine, theirs := "my work\nline 2\nline 3\n", "rewritten\nline 3\n"
	f := w.path("notes.md")
	w.claude(5, map[string]any{"type": "update", "filePath": f, "content": theirs, "originalFile": nil, "structuredPatch": hunk(mine, theirs)})
	w.write(f, theirs)
	w.shows(mine, "notes.md")
	if out := w.ok("notes.md"); !strings.Contains(out, "rebuilt") {
		t.Errorf("a rebuilt version must say so:\n%s", out)
	}
}

func TestClaudeBackupFile(t *testing.T) {
	w := newWorld(t)
	w.write(filepath.Join(w.home, ".claude", "file-history", "s1", "abc@v1"), "backup\n")
	name := "abc@v1"
	w.log(filepath.Join(w.home, ".claude", "projects", "p", "s1.jsonl"), 9, map[string]any{"type": "file-history-snapshot", "snapshot": map[string]any{
		"trackedFileBackups": map[string]any{w.path("x.txt"): map[string]any{"backupFileName": name, "version": 1, "backupTime": w.ago(9)}}}})
	w.log(filepath.Join(w.home, ".claude", "projects", "p", "s1.jsonl"), 8, map[string]any{"type": "file-history-delta", "trackingPath": "y.txt",
		"backup": map[string]any{"backupFileName": "../../../secret", "backupTime": w.ago(8), "realParentDir": w.project}})
	w.write(filepath.Join(w.home, "secret"), "no\n")
	w.shows("backup\n", "x.txt")
	if _, _, code := w.run("y.txt"); code != exitNothing {
		t.Error("a backup name led outside the backup folder")
	}
}

func TestPartialReadIsNotAVersion(t *testing.T) {
	w := newWorld(t)
	w.claude(5, map[string]any{"type": "text", "file": map[string]any{"filePath": w.path("f"), "content": "part\n", "startLine": 10, "numLines": 1, "totalLines": 90}})
	if _, _, code := w.run("f"); code != exitNothing {
		t.Error("a partial read was offered as a version")
	}
}

func change(path string, c map[string]any) map[string]any { return map[string]any{path: c} }

func TestCodex(t *testing.T) {
	w := newWorld(t)
	f := w.path("c.py")
	item := func(status string, ch map[string]any) map[string]any {
		return map[string]any{"type": "item_completed", "item": map[string]any{"type": "FileChange", "status": status, "changes": ch}}
	}
	v1, v2 := "x = 1\ny = 2\n", "x = 1\ny = 3\n"
	w.codex(30, item("completed", change(f, map[string]any{"type": "add", "content": v1})))
	w.codex(20, item("completed", change(f, map[string]any{"type": "update", "unified_diff": core.Unified([]byte(v1), []byte(v2), "a", "b")})))
	w.codex(10, item("failed", change(f, map[string]any{"type": "add", "content": "never written\n"})))
	w.shows(v2, "c.py")
	w.shows(v1, "c.py", "2")
	if out := w.ok("c.py"); strings.Contains(out, " 3  ") {
		t.Errorf("a refused patch was listed:\n%s", out)
	}
}

func TestCodexOldEventAndCompressedLog(t *testing.T) {
	w := newWorld(t)
	line, _ := json.Marshal(map[string]any{"timestamp": w.ago(3), "type": "event_msg", "payload": map[string]any{
		"type": "patch_apply_end", "success": true, "changes": change(w.path("d.txt"), map[string]any{"type": "delete", "content": "deleted text\n"})}})
	var buf bytes.Buffer
	z, _ := zstd.NewWriter(&buf)
	_, _ = z.Write(append(line, '\n'))
	w.must(z.Close())
	w.write(filepath.Join(w.home, ".codex", "archived_sessions", "r.jsonl.zst"), buf.String())
	w.shows("deleted text\n", "d.txt")
}

func TestUnknownFormatsAreReported(t *testing.T) {
	w := newWorld(t)
	w.claude(5, map[string]any{"type": "update", "filePath": w.path("f"), "delta": "??"})
	w.codex(5, map[string]any{"type": "item_completed", "item": map[string]any{"type": "FileChange", "status": "completed", "changes": change(w.path("f"), map[string]any{"type": "binary"})}})
	w.write(filepath.Join(w.configDir(), "Code", "User", "History", "x", "entries.json"), `{"version":2}`)
	_, errs, _ := w.run("sources")
	for _, want := range []string{"Claude Code: 1 log entries", "Codex: 1 file changes", "VS Code family: 1 histories"} {
		if !strings.Contains(errs, want) {
			t.Errorf("missing %q in\n%s", want, errs)
		}
	}
}

func TestGit(t *testing.T) {
	w := newWorld(t)
	f := w.path("src/app.js")
	base := "function price(a) {\n  return a.price\n}\nfunction tax(a) {\n  return a.tax\n}\n"
	w.git("init", "-q", "-b", "main")
	w.write(f, base)
	w.git("add", ".")
	w.git("commit", "-qm", "one")

	w.write(f, base+"// in a dropped stash\n")
	w.git("stash", "-q")
	w.git("stash", "drop", "-q")

	w.write(f, base+"// staged once, then replaced\n")
	w.git("add", ".")
	w.write(f, base+"// staged now\n")
	w.git("add", ".")

	w.git("checkout", "-q", "-b", "tmp")
	w.git("commit", "-qm", "lost")
	w.git("checkout", "-q", "main")
	w.git("branch", "-qD", "tmp")
	w.must(os.RemoveAll(w.path("src")))

	out := w.ok("src/app.js")
	for _, want := range []string{"last commit", "stash", "lost commit", "nameless object", "a guess"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	// From a subfolder and for a folder that is gone, results are the same.
	t.Chdir(w.home)
	if got := w.ok("shop/src/app.js"); strings.Count(got, "\n") != strings.Count(out, "\n") {
		t.Errorf("result depends on the working directory:\n%s\n%s", got, out)
	}
}

func TestSettledFilesAreLeftOut(t *testing.T) {
	w := newWorld(t)
	w.git("init", "-q", "-b", "main")
	w.write(w.path(".gitignore"), ".env\n")
	w.git("add", ".")
	w.git("commit", "-qm", "one")
	w.write(w.path("old-idea.ts"), "x\n")
	w.commit("add")
	w.must(os.Remove(w.path("old-idea.ts")))
	w.commit("remove")
	w.vscode("Code", "old-idea.ts", "x\n", 60*24*9)
	w.vscode("Code", "never-committed.ts", "x\n", 60*24*9)
	w.vscode("Code", ".env", "KEY=1\n", 60*24*9)
	w.ok("restore", ".", "--yes")
	if _, err := os.Stat(w.path(".env")); err != nil {
		t.Error("an ignored file is never in a commit, so it must be restored")
	}
	w.has("never-committed.ts", "x\n") // git clean may have taken it
	if _, err := os.Stat(w.path("old-idea.ts")); err == nil {
		t.Error("a file that a commit deleted came back")
	}
	w.ok("restore", ".", "--yes", "--all")
	if _, err := os.Stat(w.path("old-idea.ts")); err != nil {
		t.Error("--all did not restore it")
	}
}

func TestRestoreFolder(t *testing.T) {
	w := newWorld(t)
	w.vscode("Code", "src/a.ts", "a new\n", 5)
	w.vscode("Code", "src/a.ts", "a old\n", 50)
	w.vscode("Code", "src/deep/b.ts", "b\n", 40)
	w.vscode("Code", "src/kept.ts", "older\n", 40)
	w.write(w.path("src/kept.ts"), "on disk\n")

	if _, errs, code := w.run("restore", "src"); code != exitError || !strings.Contains(errs, "--yes") {
		t.Fatalf("restored a folder without asking: %d %s", code, errs)
	}
	w.ok("restore", "src", "--dry-run")
	if _, err := os.Stat(w.path("src/a.ts")); err == nil {
		t.Fatal("--dry-run wrote a file")
	}
	w.ok("restore", "src", "--yes")
	w.has("src/a.ts", "a new\n")
	w.has("src/deep/b.ts", "b\n")
	w.has("src/kept.ts", "on disk\n")

	w.ok("restore", "src", "--before", "30m", "--to", "out")
	w.has("out/a.ts", "a old\n")
	w.has("out/kept.ts", "older\n")
}

func (w *world) has(rel, want string) {
	w.t.Helper()
	b, err := os.ReadFile(w.path(rel))
	if err != nil || string(b) != want {
		w.t.Fatalf("%s: got %q %v, want %q", rel, b, err, want)
	}
}

func TestRestoreNeverLosesTheCurrentFile(t *testing.T) {
	w := newWorld(t)
	w.vscode("Code", "f.txt", "older\n", 5)
	w.write(w.path("f.txt"), "current\n")
	if _, _, code := w.run("restore", "f.txt"); code != exitError {
		t.Fatal("replaced a file without --overwrite")
	}
	w.has("f.txt", "current\n")
	w.ok("restore", "f.txt", "--overwrite")
	w.has("f.txt", "older\n")
	w.has("f.txt.before-recoup", "current\n")
	// Undoing the restore works the same way, and keeps both.
	w.ok("restore", "f.txt", "--overwrite")
	w.has("f.txt", "current\n")
	w.has("f.txt.before-recoup-2", "older\n")
	w.has("f.txt.before-recoup", "current\n")
}

func TestRestoreDoesNotFollowLinksOut(t *testing.T) {
	w := newWorld(t)
	outside := filepath.Join(w.home, "outside")
	w.must(os.MkdirAll(outside, 0o755))
	if err := os.Symlink(outside, w.path("link")); err != nil {
		t.Skip("cannot create links here")
	}
	w.vscode("Code", "link/f.txt", "x\n", 5)
	if _, errs, code := w.run("restore", ".", "--yes"); code != exitError || !strings.Contains(errs, "link") {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if _, err := os.Stat(filepath.Join(outside, "f.txt")); err == nil {
		t.Fatal("wrote outside the folder")
	}
}

func TestSourceMaps(t *testing.T) {
	w := newWorld(t)
	w.write(w.path("package.json"), "{}")
	m, _ := json.Marshal(map[string]any{"version": 3, "sources": []string{"../src/rel.ts", "webpack://shop/./src/pack.ts?1a2b", "webpack://shop/../../escape.ts", "../node_modules/x/i.js"},
		"sourcesContent": []any{"rel\n", "pack\n", "bad\n", "dep\n"}})
	w.write(w.path("dist/app.js.map"), string(m))
	w.shows("rel\n", "src/rel.ts")
	w.shows("pack\n", "src/pack.ts")
	if out := w.ok("--json"); strings.Contains(out, "escape") || strings.Contains(out, "node_modules/x") {
		t.Errorf("unexpected file in\n%s", out)
	}
}

func TestBackupCopies(t *testing.T) {
	w := newWorld(t)
	w.write(w.path("a.py~"), "emacs\n")
	w.write(w.path("b.py.orig"), "merge\n")
	w.shows("emacs\n", "a.py")
	w.shows("merge\n", "b.py")
}

func TestFreedesktopTrash(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux only")
	}
	w := newWorld(t)
	trash := filepath.Join(w.home, ".local", "share", "Trash")
	w.write(filepath.Join(trash, "files", "src", "in dir.ts"), "from the trash\n")
	w.write(filepath.Join(trash, "info", "src.trashinfo"), "[Trash Info]\nPath="+(&url.URL{Path: w.path("src")}).EscapedPath()+"\nDeletionDate=2026-12-01T10:00:00\n")
	w.shows("from the trash\n", "src/in dir.ts")
}

func TestFindSearchesNamelessObjects(t *testing.T) {
	w := newWorld(t)
	w.git("init", "-q")
	w.write(w.path("x"), "first line of this\nthe magicWord is here\nand a third line\n")
	w.git("add", ".")
	w.git("rm", "-q", "--cached", "x")
	w.must(os.Remove(w.path("x")))
	if out := w.ok("find", "magicWord"); !strings.Contains(out, "nameless git object") || !strings.Contains(out, "2:") {
		t.Errorf("got\n%s", out)
	}
	if _, _, code := w.run("find", "nowhere"); code != exitNothing {
		t.Error("exit code must say that nothing was found")
	}
}

func TestNothingFoundExplains(t *testing.T) {
	w := newWorld(t)
	out, _, code := w.run("missing.ts")
	if code != exitNothing || !strings.Contains(out, "Codex") || !strings.Contains(out, "not found here") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestDiff(t *testing.T) {
	w := newWorld(t)
	w.vscode("Code", "f", "a\nold\n", 5)
	w.write(w.path("f"), "a\nnew\n")
	out := w.ok("diff", "f")
	if !strings.Contains(out, "-new\n+old\n") {
		t.Errorf("got\n%s", out)
	}
}

func TestControlCharactersAreNotPrinted(t *testing.T) {
	w := newWorld(t)
	w.codex(5, map[string]any{"type": "patch_apply_end", "success": true, "changes": change(w.path("evil\x1b[2Jname"), map[string]any{"type": "add", "content": "\x1b[31mhi\n"})})
	for _, args := range [][]string{{"."}, {"find", "hi"}, {"restore", ".", "--dry-run"}} {
		if out, errs, _ := w.run(args...); strings.Contains(out+errs, "\x1b") {
			t.Errorf("%v printed an escape sequence", args)
		}
	}
}

func TestJSON(t *testing.T) {
	w := newWorld(t)
	w.vscode("Code", "f.ts", "x\ny\n", 5)
	var v struct {
		Files []struct {
			Exists   bool
			Versions []struct {
				Lines      int
				Confidence string
			}
		}
	}
	w.must(json.Unmarshal([]byte(w.ok("--json")), &v))
	if len(v.Files) != 1 || v.Files[0].Exists || v.Files[0].Versions[0].Lines != 2 || v.Files[0].Versions[0].Confidence != "exact" {
		t.Errorf("got %+v", v)
	}
}

func TestParseTime(t *testing.T) {
	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	for in, want := range map[string]string{
		"2h": "2026-12-27 07:00", "3d": "2026-12-24 09:00", "08:30": "2026-12-27 08:30", "14:30": "2026-12-26 14:30",
		"2026-12-24 18:00": "2026-12-24 18:00", "2026-12-24": "2026-12-24 00:00",
	} {
		got, err := parseTime(in, now)
		if err != nil || got.Format("2006-01-02 15:04") != want {
			t.Errorf("%s: got %v %v, want %s", in, got, err, want)
		}
	}
	if _, err := parseTime("soon", now); err == nil {
		t.Error("accepted nonsense")
	}
}

func TestBadArguments(t *testing.T) {
	w := newWorld(t)
	for _, args := range [][]string{{"--nope"}, {"show"}, {"a", "b"}, {"restore"}, {"--before"}, {"--before", "x"}, {"--wait=0s"}, {"--json=1"}, {"find", ""}} {
		if _, errs, code := w.run(args...); code != exitError || errs == "" {
			t.Errorf("%v: exit %d, %q", args, code, errs)
		}
	}
}

func TestRecycleBinRecord(t *testing.T) {
	name := utf16.Encode([]rune(`C:\shop\src` + "\x00"))
	b := make([]byte, 28+2*len(name))
	binary.LittleEndian.PutUint64(b, 2)
	binary.LittleEndian.PutUint64(b[16:], uint64(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).UnixNano()/100+116444736000000000))
	for i, u := range name {
		binary.LittleEndian.PutUint16(b[28+2*i:], u)
	}
	p, when, ok := source.RecycleInfo(b)
	if !ok || p != `C:\shop\src` || !when.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("got %q %v %v", p, when, ok)
	}
}
