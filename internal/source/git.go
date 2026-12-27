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
	"os"
	"os/exec"
	"path/filepath"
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
)

type repo struct {
	ctx    context.Context
	dir    string // an existing directory inside the work tree
	prefix string // dir as seen from the top of the work tree, "" or "a/b/"
	scope  core.Scope
	spec   string // the scope as a pathspec relative to dir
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
	"-c", "protocol.allow=never",
}

func (r repo) cmd(args ...string) *exec.Cmd {
	return r.run([]string{"--no-pager", "--literal-pathspecs"}, args...)
}

func (r repo) run(global []string, args ...string) *exec.Cmd {
	all := append(append([]string{"-C", r.dir}, hardened...), global...)
	cmd := exec.CommandContext(r.ctx, "git", append(all, args...)...)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1")
	cmd.WaitDelay = time.Second
	return cmd
}

func (r repo) out(args ...string) (string, error) {
	b, err := r.cmd(args...).Output()
	return string(b), err
}

// abs turns a path from the top of the work tree into an absolute one.
func (r repo) abs(p string) (string, bool) {
	rest, ok := strings.CutPrefix(p, r.prefix)
	if !ok {
		return "", false
	}
	return r.scope.Match(filepath.Join(r.dir, filepath.FromSlash(rest)))
}

type gitFile struct {
	path, id, detail string
	time             time.Time
}

// Scan implements Source.
func (Git) Scan(ctx context.Context, c *core.Collector) core.Report {
	rep := core.Report{Source: "git"}
	if _, err := exec.LookPath("git"); err != nil {
		rep.Warnings = append(rep.Warnings, "git is not installed")
		return rep
	}
	r := repo{ctx: ctx, dir: c.Scope.Existing(), scope: c.Scope}
	info, err := r.out("rev-parse", "--is-inside-work-tree", "--show-prefix", "--git-common-dir", "--absolute-git-dir")
	lines := strings.Split(strings.TrimRight(info, "\r\n"), "\n")
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && bytes.Contains(ee.Stderr, []byte("dubious ownership")) {
			rep.Warnings = append(rep.Warnings, "git refuses this repository because another user owns it")
		}
		return rep
	}
	if len(lines) != 4 || lines[0] != "true" {
		return rep
	}
	rep.Found = true
	r.prefix = lines[1]
	common, gitDir := filepath.FromSlash(lines[2]), filepath.FromSlash(lines[3])
	if !filepath.IsAbs(common) {
		common = filepath.Join(r.dir, common)
	}
	rel, err := filepath.Rel(r.dir, c.Scope.Root)
	if err != nil {
		return rep
	}
	r.spec = filepath.ToSlash(rel)

	files := r.workTree(c, gitDir)
	lost, blobs, objects, err := r.lost()
	files = append(files, lost...)
	if err != nil {
		rep.Warnings = append(rep.Warnings, "the search for lost objects did not finish; try --wait 5m")
	}
	if len(blobs) > maxBlobs {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("only the first %d of %d nameless objects were read", maxBlobs, len(blobs)))
		blobs = blobs[:maxBlobs]
	}
	rep.Looked = fmt.Sprintf("%d lost objects", objects)

	uses := map[string][]gitFile{}
	var ids []string
	for _, f := range files {
		if uses[f.id] == nil {
			ids = append(ids, f.id)
		}
		uses[f.id] = append(uses[f.id], f)
	}
	named := len(ids)
	ids = append(ids, blobs...)
	err = r.contents(ids, func(i int, content []byte) {
		id := ids[i]
		if i < named {
			for _, f := range uses[id] {
				c.AddVersion(core.Version{Path: f.path, Time: f.time, Source: "git", Detail: f.detail, Content: content})
			}
			return
		}
		b := core.Blob{ID: id, Content: content}
		if st, err := os.Stat(filepath.Join(common, "objects", id[:2], id[2:])); err == nil {
			b.Time = st.ModTime()
		}
		if len(content) <= maxBlob {
			c.AddBlob(b)
		}
	})
	if err != nil {
		rep.Warnings = append(rep.Warnings, "some git objects could not be read")
	}
	return rep
}

// tree is one file as HEAD and the index know it.
type tree struct{ head, index, stat string }

// workTree compares HEAD, the index and the disk. Git could do that itself,
// but then it may run filter programs the repository configures.
func (r repo) workTree(c *core.Collector, gitDir string) []gitFile {
	var short string
	var when time.Time
	files := map[string]*tree{}
	get := func(name string) *tree {
		p, ok := r.abs(name)
		if !ok {
			return nil
		}
		if files[p] == nil {
			files[p] = &tree{}
		}
		return files[p]
	}
	if head, err := r.out("log", "-1", "--format=%h %ct", "HEAD", "--"); err == nil {
		var unix string
		short, unix, _ = strings.Cut(strings.TrimSpace(head), " ")
		when = parseUnix(unix)
		list, _ := r.out("ls-tree", "-r", "-z", "--full-name", "HEAD", "--", r.spec)
		for _, l := range strings.Split(list, "\x00") {
			meta, name, ok := strings.Cut(l, "\t")
			f := strings.Fields(meta)
			if !ok || len(f) != 3 || f[1] != "blob" || f[0] == "120000" {
				continue
			}
			if t := get(name); t != nil {
				t.head = f[2]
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
		if !ok || len(f) != 3 || f[0] == "160000" || f[0] == "120000" {
			continue
		}
		if t := get(name); t != nil {
			t.index, last = f[1], t
		}
	}

	inHead := map[string]bool{}
	var tracked []string
	var check []string
	var out []gitFile
	for p, t := range files {
		if t.head != "" {
			inHead[core.Key(p)] = true
			if len(tracked) < maxTracked {
				tracked = append(tracked, p)
			}
			check = append(check, p)
		}
		if t.index != "" && t.index != t.head {
			out = append(out, gitFile{p, t.index, "staged", written})
		}
	}
	c.SetRepo(tracked, inHead, when, r.ignored)

	var mu sync.Mutex
	each(r.ctx, check, func(p string) {
		if t := files[p]; !unchanged(p, *t, written) {
			mu.Lock()
			out = append(out, gitFile{p, t.head, "last commit " + short, when})
			mu.Unlock()
		}
	})
	return out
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
		var sec, nsec, size int64
		for _, l := range strings.Split(t.stat, "\n") {
			if v, ok := strings.CutPrefix(l, "  mtime: "); ok {
				_, _ = fmt.Sscanf(v, "%d:%d", &sec, &nsec)
			}
			if v, ok := strings.CutPrefix(l, "  size: "); ok {
				_, _ = fmt.Sscanf(v, "%d", &size)
			}
		}
		if st.ModTime().Unix() == sec && (nsec == 0 || int64(st.ModTime().Nanosecond()) == nsec) &&
			st.Size() == size && size > 0 && st.ModTime().Before(indexWritten) {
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

func (r repo) ignored(p string) bool {
	rel, err := filepath.Rel(r.dir, p)
	if err != nil {
		return false
	}
	// check-ignore does not accept --literal-pathspecs.
	return r.run(nil, "check-ignore", "-q", "--no-index", "--", filepath.ToSlash(rel)).Run() == nil
}

// lost finds commits that no branch or tag reaches, including stashes, and
// blobs that nothing refers to.
func (r repo) lost() (files []gitFile, blobs []string, objects int, err error) {
	var tips []string
	fsck, err := r.out("fsck", "--no-reflogs", "--dangling", "--no-progress", "--connectivity-only")
	if r.ctx.Err() == nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			err = nil // fsck also exits non-zero for harmless findings
		}
	}
	for _, l := range strings.Split(fsck, "\n") {
		f := strings.Fields(l)
		if len(f) < 3 || f[0] != "dangling" {
			continue
		}
		objects++
		switch f[1] {
		case "commit":
			tips = append(tips, f[2])
		case "blob":
			blobs = append(blobs, f[2])
		}
	}
	stashes := map[string]bool{}
	if list, e := r.out("stash", "list", "--format=%H"); e == nil {
		for _, id := range strings.Fields(list) {
			stashes[id] = true
			tips = append(tips, id)
		}
	}
	if len(tips) == 0 {
		return files, blobs, objects, err
	}
	cmd := r.cmd("log", "--stdin", "--raw", "--no-abbrev", "--no-renames", "-m", "-z", "--root",
		"--no-ext-diff", "--no-show-signature", "--full-history", "--format=%x01%H %ct %s%x00")
	in := strings.Join(tips, "\n") + "\n--not\n--branches\n--tags\n--remotes\nHEAD\n--\n" + r.spec + "\n"
	cmd.Stdin = strings.NewReader(in)
	b, e := cmd.Output()
	if e != nil && err == nil {
		err = e
	}
	var cur gitFile
	toks := strings.Split(string(b), "\x00")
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
				cur.detail = "lost commit " + id[:7]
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
			g.path, g.id = p, f[3]
			files = append(files, g)
		}
	}
	return files, blobs, objects, err
}

// contents reads objects through one git process.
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
			_, err = io.CopyN(io.Discard, br, size+1)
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
	return time.Unix(n, 0)
}
