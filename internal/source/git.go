package source

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/maximilianfeix/recoup/internal/core"
)

// Git reads what a repository still holds outside its branches: the staging
// area, stashes, lost commits and objects that no commit refers to. It also
// adds the last committed version of every file that differs from it.
type Git struct{}

const (
	maxBlobs   = 5000
	maxBlob    = 2 << 20
	maxTracked = 5000
	maxCommits = 200
)

type repo struct {
	ctx     context.Context
	dir     string // an existing directory inside the work tree
	top     string // the root of the work tree
	common  string // the repository's folder, shared by all its work trees
	scope   core.Scope
	spec    string // the scope as a pathspec relative to dir
	hasHead bool
	c       *core.Collector
}

// hardened switches off every way in which git would start a program or
// contact a server because the repository says so. recoup runs in folders the
// user may just have downloaded.
var hardened = []string{
	"-c", "safe.bareRepository=explicit", // a normal clone can contain a repository with its own settings
	"-c", "log.showSignature=false",
	"-c", "core.fsmonitor=false",
	"-c", "core.hooksPath=" + os.DevNull,
	"-c", "core.quotePath=false",
	"-c", "diff.relative=false",
	"-c", "protocol.allow=never",
}

func (r repo) cmd(args ...string) *exec.Cmd {
	all := append([]string{"-C", r.dir, "--no-pager"}, hardened...)
	cmd := exec.CommandContext(r.ctx, "git", append(all, args...)...)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1",
		// Unlike protocol.allow, a repository cannot override this list of allowed
		// transports. It is empty.
		"GIT_ALLOW_PROTOCOL=")
	cmd.WaitDelay = time.Second
	return cmd
}

func (r repo) out(args ...string) (string, error) {
	b, err := r.cmd(args...).Output()
	return string(b), err
}

// abs turns a path from the top of the work tree into an absolute one, and
// reports whether it is in scope.
func (r repo) abs(p string) (string, bool) {
	p = filepath.Join(r.top, filepath.FromSlash(p))
	if m, ok := r.scope.Match(p); ok {
		return m, true
	}
	return p, false
}

type gitFile struct {
	path, id, detail string
	time             time.Time
	exec             bool
}

// Scan implements Source.
func (Git) Scan(ctx context.Context, c *core.Collector) core.Report {
	rep := core.Report{Source: "git"}
	warn := func(format string, args ...any) {
		if ctx.Err() == nil { // a search that ran out of time is reported once
			rep.Warnings = append(rep.Warnings, fmt.Sprintf(format, args...))
		}
	}
	if _, err := exec.LookPath("git"); err != nil {
		warn("git is not installed")
		return rep
	}
	r := repo{ctx: ctx, dir: c.Scope.Existing(), scope: c.Scope, c: c}
	info, err := r.out("rev-parse", "--is-inside-work-tree", "--show-prefix", "--git-common-dir", "--absolute-git-dir")
	lines := strings.Split(strings.TrimRight(info, "\r\n"), "\n")
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && bytes.Contains(ee.Stderr, []byte("dubious ownership")) {
			warn("git refuses this repository because another user owns it")
		}
		return rep
	}
	if len(lines) != 4 || lines[0] != "true" {
		return rep
	}
	rep.Found = true
	r.top = filepath.Join(r.dir, strings.Repeat(".."+string(filepath.Separator), strings.Count(lines[1], "/")))
	gitDir := filepath.FromSlash(lines[3])
	// git before 2.38 does not know safe.bareRepository and would also use a
	// repository that is ordinary content of another one.
	if !exists(filepath.Join(r.top, ".git")) {
		warn("the repository has no .git at %s, so it was not used", r.top)
		rep.Found = false
		return rep
	}
	if r.common = filepath.FromSlash(lines[2]); !filepath.IsAbs(r.common) {
		r.common = filepath.Join(r.dir, r.common)
	}
	rel, err := filepath.Rel(r.dir, c.Scope.Root)
	if err != nil {
		return rep
	}
	r.spec = ":(literal)" + filepath.ToSlash(rel)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		r.spec = ":(literal,icase)" + filepath.ToSlash(rel)
	}

	// The cheap and valuable finds come first, so that running out of time
	// costs only the rare ones.
	files, modules := r.workTree(gitDir)
	r.read(files, warn)
	if modules > 0 {
		warn("%d submodules were not searched; run recoup inside them", modules)
	}
	stashes := map[string]bool{}
	if list, err := r.out("stash", "list", "--format=%H"); err == nil {
		for _, id := range strings.Fields(list) {
			stashes[id] = true
		}
	}
	files, err = r.unreachable(slices.Collect(maps.Keys(stashes)), stashes)
	if err != nil {
		warn("the stashes could not be read")
	}
	r.read(files, warn)
	if st, err := os.Stat(c.Scope.Root); r.hasHead && (err != nil || !st.IsDir()) {
		// For one file, or a folder that is gone, old commits matter as well.
		out, err := r.out(append(slices.Clone(logArgs), "--all", "--max-count="+strconv.Itoa(maxCommits), "--", r.spec)...)
		if err != nil {
			warn("the commits could not be read")
		}
		r.read(r.parseLog(out, stashes, "commit"), warn)
	}

	tips, blobs, objects, err := r.dangling()
	if err != nil {
		warn("the search for lost objects failed")
	}
	rep.Looked = fmt.Sprintf("%d lost objects", objects)
	files, err = r.unreachable(tips, stashes)
	if err != nil {
		warn("the lost commits could not be read")
	}
	r.read(files, warn)
	if len(blobs) > maxBlobs {
		warn("only the first %d of %d nameless objects were read", maxBlobs, len(blobs))
		blobs = blobs[:maxBlobs]
	}
	err = r.contents(blobs, func(i int, content []byte) {
		if content == nil || len(content) > maxBlob {
			return
		}
		b := core.Blob{ID: blobs[i], Content: content}
		if st, err := os.Stat(filepath.Join(r.common, "objects", b.ID[:2], b.ID[2:])); err == nil {
			b.Time = st.ModTime()
		}
		c.AddBlob(b)
	})
	if err != nil {
		warn("some nameless objects could not be read")
	}
	return rep
}

// read fetches the content of files and hands it to the collector.
func (r repo) read(files []gitFile, warn func(string, ...any)) {
	uses := map[string][]gitFile{}
	var ids, paths []string
	for _, f := range files {
		if uses[f.id] == nil {
			ids = append(ids, f.id)
		}
		uses[f.id] = append(uses[f.id], f)
		paths = append(paths, f.path)
	}
	crlf := r.crlf(paths)
	pointers := 0
	err := r.contents(ids, func(i int, content []byte) {
		if content == nil {
			r.c.TooBig()
			return
		}
		if real, isPointer := r.lfs(content); isPointer {
			if real == nil {
				pointers++
				return
			}
			content = real
		}
		for _, f := range uses[ids[i]] {
			b := content
			if crlf[f.path] && core.IsText(b) && !bytes.Contains(b, []byte("\r")) {
				b = bytes.ReplaceAll(b, []byte("\n"), []byte("\r\n"))
			}
			r.c.AddVersion(core.Version{Path: f.path, Time: f.time, Source: "git", Detail: f.detail, Content: b, Exec: f.exec})
		}
	})
	if err != nil {
		warn("some objects could not be read")
	}
	if pointers > 0 {
		warn("%d versions are in Git LFS and not on this machine; git lfs fetch --all may get them", pointers)
	}
}

var lfsPointer = regexp.MustCompile(`(?s)^version https://git-lfs\.github\.com/spec/.*\noid sha256:([0-9a-f]{64})\n`)

// lfs returns the file a Git LFS pointer stands for, or nil if only the
// pointer is here.
func (r repo) lfs(b []byte) (real []byte, isPointer bool) {
	if len(b) > 1024 {
		return nil, false
	}
	m := lfsPointer.FindSubmatch(b)
	if m == nil {
		return nil, false
	}
	oid := string(m[1])
	real, _ = core.ReadFile(filepath.Join(r.common, "lfs", "objects", oid[:2], oid[2:4], oid))
	return real, true
}

// crlf returns the paths that git checks out with Windows line endings. This
// follows gitattributes(5) without running git's own conversion, which could
// start a filter program.
func (r repo) crlf(paths []string) map[string]bool {
	if len(paths) == 0 {
		return nil
	}
	conf := func(name string) string {
		v, _ := r.out("config", "--get", name)
		return strings.ToLower(strings.TrimSpace(v))
	}
	auto, eol := conf("core.autocrlf"), conf("core.eol")
	attrs := map[string]map[string]string{}
	rels := map[string]string{}
	var in strings.Builder
	for _, p := range paths {
		if rel, err := filepath.Rel(r.dir, p); err == nil {
			rels[filepath.ToSlash(rel)] = p
		}
	}
	for rel := range rels {
		attrs[rel] = map[string]string{}
		in.WriteString(rel + "\x00")
	}
	cmd := r.cmd("check-attr", "--stdin", "-z", "text", "eol")
	cmd.Stdin = strings.NewReader(in.String())
	b, _ := cmd.Output()
	f := strings.Split(string(b), "\x00")
	for i := 0; i+2 < len(f); i += 3 {
		if attrs[f[i]] != nil {
			attrs[f[i]][f[i+1]] = f[i+2]
		}
	}
	out := map[string]bool{}
	for rel, a := range attrs {
		isTrue := auto == "true" || auto == "yes" || auto == "on" || auto == "1"
		switch {
		case a["text"] == "unset" || a["eol"] == "lf":
		case a["eol"] == "crlf" || isTrue:
			out[rels[rel]] = true
		case (a["text"] == "set" || a["text"] == "auto") && auto != "input":
			out[rels[rel]] = eol == "crlf" || eol != "lf" && runtime.GOOS == "windows"
		}
	}
	return out
}

// tree is one file as HEAD and the index know it.
type tree struct {
	head, index, stat string
	headExec, exec    bool
}

// workTree compares HEAD, the index and the disk. Git could do that itself,
// but then it may run filter programs the repository configures.
func (r *repo) workTree(gitDir string) (out []gitFile, modules int) {
	var when time.Time
	files := map[string]*tree{}
	get := func(p string) *tree {
		if files[p] == nil {
			files[p] = &tree{}
		}
		return files[p]
	}
	inHead := map[string]bool{}
	var tracked []string
	if head, err := r.out("log", "-1", "--format=%ct", "HEAD", "--"); err == nil {
		r.hasHead = true
		when = parseUnix(head)
		wantExt := ""
		if st, err := os.Stat(r.scope.Root); err != nil || !st.IsDir() {
			wantExt = filepath.Ext(r.scope.Root)
		}
		list, _ := r.out("ls-tree", "-r", "-z", "--full-tree", "HEAD")
		for _, l := range strings.Split(list, "\x00") {
			meta, name, ok := strings.Cut(l, "\t")
			f := strings.Fields(meta)
			if !ok || len(f) != 3 || f[1] != "blob" || f[0] == "120000" {
				continue
			}
			p, in := r.abs(name)
			if in {
				t := get(p)
				t.head, t.headExec = f[2], f[0] == "100755"
				inHead[core.Key(p)] = true
			}
			if len(tracked) < maxTracked && (in || wantExt != "" && filepath.Ext(p) == wantExt) {
				tracked = append(tracked, p)
			}
		}
	}
	var written time.Time
	if st, err := os.Stat(filepath.Join(gitDir, "index")); err == nil {
		written = st.ModTime()
	}
	// With --debug every entry is followed by what git knew about the file.
	list, _ := r.out("ls-files", "-s", "--debug", "-z", "--full-name", "--", r.spec)
	var last *tree
	for _, l := range strings.Split(list, "\x00") {
		stat, entry := "", l
		if strings.HasPrefix(l, "  ctime:") {
			parts := strings.SplitAfterN(l, "\n", 6)
			stat, entry = strings.Join(parts[:len(parts)-1], ""), parts[len(parts)-1]
		}
		if last != nil {
			last.stat = stat
		}
		last = nil
		meta, name, ok := strings.Cut(entry, "\t")
		f := strings.Fields(meta)
		if ok && len(f) == 3 && f[0] == "160000" {
			modules++
		}
		if !ok || len(f) != 3 || f[0] == "160000" || f[0] == "120000" {
			continue
		}
		if p, ok := r.abs(name); ok {
			t := get(p)
			t.index, t.exec, last = f[1], f[0] == "100755", t
		}
	}

	var check []string
	for p, t := range files {
		if t.head != "" {
			check = append(check, p)
		}
		if t.index != "" && t.index != t.head {
			// The index remembers when the staged file was last changed. Its own
			// time would make old content look new after any later git add.
			mtime, _ := t.seen()
			out = append(out, gitFile{p, t.index, "staged", mtime, t.exec})
		}
	}
	r.c.SetRepo(tracked, inHead, when, r.removed)

	var mu sync.Mutex
	changed := map[string]string{} // path to object
	each(r.ctx, check, func(p string) {
		if t := files[p]; !unchanged(p, *t, written) {
			mu.Lock()
			changed[p] = t.head
			mu.Unlock()
		}
	})
	for p, last := range r.lastCommits(changed) {
		out = append(out, gitFile{p, changed[p], last.detail, last.time, files[p].headExec})
	}
	return out, modules
}

// lastCommits finds the commit that last changed each file. HEAD's own time
// would make old content look newer than work that was never committed.
func (r repo) lastCommits(paths map[string]string) map[string]gitFile {
	out := map[string]gitFile{}
	if len(paths) == 0 {
		return out
	}
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()
	r.ctx = ctx
	cmd := r.cmd("log", "--name-only", "--no-renames", "--root", "-z", "--no-ext-diff", "--format=%x01%ct %h%x00", "HEAD", "--", r.spec)
	pipe, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	var cur gitFile
	if err == nil {
		br := bufio.NewReaderSize(pipe, 1<<16)
		for len(out) < len(paths) {
			tok, err := br.ReadString(0)
			if err != nil {
				break
			}
			tok = strings.TrimLeft(strings.TrimSuffix(tok, "\x00"), "\n")
			if h, ok := strings.CutPrefix(tok, "\x01"); ok {
				unix, short, _ := strings.Cut(h, " ")
				cur = gitFile{time: parseUnix(unix), detail: "last commit " + short}
				continue
			}
			p, ok := r.abs(tok)
			if _, want := paths[p]; ok && want {
				if _, seen := out[p]; !seen {
					out[p] = cur
				}
			}
		}
		cancel()
		_ = cmd.Wait()
	}
	// Whatever was not reached is older than the last commit that was read.
	for p := range paths {
		if _, ok := out[p]; !ok {
			out[p] = gitFile{time: cur.time, detail: "committed"}
		}
	}
	return out
}

// seen returns what the index remembers about the file on disk.
func (t tree) seen() (mtime time.Time, size int64) {
	var sec, nsec int64
	for _, l := range strings.Split(t.stat, "\n") {
		if v, ok := strings.CutPrefix(l, "  mtime: "); ok {
			_, _ = fmt.Sscanf(v, "%d:%d", &sec, &nsec)
		}
		if v, ok := strings.CutPrefix(l, "  size: "); ok {
			_, _ = fmt.Sscanf(v, "%d", &size)
		}
	}
	if sec == 0 {
		return time.Time{}, size
	}
	return time.Unix(sec, nsec), size
}

// unchanged reports whether the file on disk still is what HEAD contains.
func unchanged(p string, t tree, indexWritten time.Time) bool {
	st, err := os.Lstat(p)
	if err != nil {
		return false
	}
	if t.index == t.head {
		// The same shortcut git uses: size and time are as they were when the
		// index was written, and the file is not younger than the index.
		mtime, size := t.seen()
		if now := st.ModTime(); now.Unix() == mtime.Unix() && (mtime.Nanosecond() == 0 || now.Nanosecond() == mtime.Nanosecond()) &&
			st.Size() == size && size > 0 && now.Before(indexWritten) {
			return true
		}
	}
	b, ok := core.ReadFile(p)
	return ok && (blobID(b, len(t.head)) == t.head ||
		bytes.Contains(b, []byte("\r\n")) && blobID(bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")), len(t.head)) == t.head)
}

func blobID(b []byte, hexLen int) string {
	var h hash.Hash = sha1.New()
	if hexLen == 64 {
		h = sha256.New()
	}
	fmt.Fprintf(h, "blob %d\x00", len(b))
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

// removed returns when commits since a time deleted files, by path key.
func (r repo) removed(since time.Time) map[string]time.Time {
	b, _ := r.out("log", "--diff-filter=D", "--name-only", "--no-renames", "-m", "-z", "--no-ext-diff", "--full-history",
		"--since="+strconv.FormatInt(since.Unix()-1, 10), "--format=%x01%ct%x00", "HEAD", "--", r.spec)
	out := map[string]time.Time{}
	var when time.Time
	for _, tok := range strings.Split(b, "\x00") {
		tok = strings.TrimLeft(tok, "\n")
		if unix, ok := strings.CutPrefix(tok, "\x01"); ok {
			when = parseUnix(unix)
		} else if p, ok := r.abs(tok); ok && tok != "" {
			if k := core.Key(p); when.After(out[k]) {
				out[k] = when
			}
		}
	}
	return out
}

// dangling finds commits and blobs that nothing refers to.
func (r repo) dangling() (commits, blobs []string, objects int, err error) {
	fsck, err := r.out("fsck", "--no-reflogs", "--dangling", "--no-progress", "--connectivity-only")
	var ee *exec.ExitError
	if r.ctx.Err() == nil && errors.As(err, &ee) {
		err = nil // fsck also exits non-zero for harmless findings
	}
	for _, l := range strings.Split(fsck, "\n") {
		f := strings.Fields(l)
		if len(f) < 3 || f[0] != "dangling" {
			continue
		}
		switch f[1] {
		case "commit":
			objects++
			commits = append(commits, f[2])
		case "blob":
			objects++
			blobs = append(blobs, f[2])
		}
	}
	return commits, blobs, objects, err
}

var logArgs = []string{"log", "--raw", "--no-abbrev", "--no-renames", "-m", "-z", "--root",
	"--no-ext-diff", "--no-textconv", "--no-show-signature", "--full-history", "--format=%x01%H %ct %s%x00"}

// unreachable lists the files in commits that no branch or tag leads to.
func (r repo) unreachable(tips []string, stashes map[string]bool) ([]gitFile, error) {
	if len(tips) == 0 {
		return nil, nil
	}
	args := append(slices.Clone(logArgs), "--stdin", "--not", "--branches", "--tags", "--remotes")
	if r.hasHead {
		args = append(args, "HEAD")
	}
	cmd := r.cmd(append(args, "--", r.spec)...)
	cmd.Stdin = strings.NewReader(strings.Join(tips, "\n") + "\n")
	b, err := cmd.Output()
	return r.parseLog(string(b), stashes, "lost commit"), err
}

func (r repo) parseLog(out string, stashes map[string]bool, kind string) (files []gitFile) {
	var cur gitFile
	toks := strings.Split(out, "\x00")
	for i := 0; i < len(toks); i++ {
		t := strings.TrimLeft(toks[i], "\n")
		if h, ok := strings.CutPrefix(t, "\x01"); ok {
			id, rest, _ := strings.Cut(h, " ")
			unix, subject, _ := strings.Cut(rest, " ")
			cur = gitFile{time: parseUnix(unix)}
			switch {
			case stashes[id]:
				cur.detail = "stash"
			case strings.HasPrefix(subject, "WIP on ") || strings.HasPrefix(subject, "On ") || strings.HasPrefix(subject, "index on ") || strings.HasPrefix(subject, "untracked files on "):
				cur.detail = "stash " + id[:7]
			default:
				cur.detail = kind + " " + id[:7]
			}
			continue
		}
		f := strings.Fields(t)
		if !strings.HasPrefix(t, ":") || len(f) != 5 || i+1 >= len(toks) {
			continue
		}
		i++
		if strings.Trim(f[3], "0") == "" || f[1] == "160000" || f[1] == "120000" {
			continue
		}
		if p, ok := r.abs(toks[i]); ok {
			g := cur
			g.path, g.id, g.exec = p, f[3], f[1] == "100755"
			files = append(files, g)
		}
	}
	return files
}

// contents reads objects through one git process. An object that is too big
// is passed on as nil.
func (r repo) contents(ids []string, fn func(int, []byte)) error {
	if len(ids) == 0 {
		return nil
	}
	cmd := r.cmd("cat-file", "--batch")
	cmd.Stdin = strings.NewReader(strings.Join(ids, "\n") + "\n")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	br := bufio.NewReaderSize(pipe, 1<<16)
	var bad error
	for i := range ids {
		head, err := br.ReadString('\n')
		if err != nil {
			bad = err
			break
		}
		f := strings.Fields(head)
		if len(f) != 3 {
			bad = errors.New("missing object")
			continue
		}
		size, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil {
			bad = err
			break
		}
		if size > core.MaxFile {
			if _, err = io.CopyN(io.Discard, br, size+1); err == nil {
				fn(i, nil)
			}
		} else {
			buf := make([]byte, size+1)
			if _, err = io.ReadFull(br, buf); err == nil {
				fn(i, buf[:size:size])
			}
		}
		if err != nil {
			bad = err
			break
		}
	}
	_, _ = io.Copy(io.Discard, br)
	return errors.Join(bad, cmd.Wait())
}

func parseUnix(s string) time.Time {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return time.Time{}
	}
	// A commit can claim any date. One from the future would always win.
	if t := time.Unix(n, 0); t.Before(time.Now()) {
		return t
	}
	return time.Now()
}
