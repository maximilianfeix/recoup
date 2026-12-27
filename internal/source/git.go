package source

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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

func (r repo) cmd(args ...string) *exec.Cmd {
	// recoup runs in directories the user may not have checked, so nothing
	// from the repository's own configuration should start a program.
	base := []string{"-C", r.dir, "-c", "core.fsmonitor=false", "-c", "core.quotepath=false", "--literal-pathspecs"}
	cmd := exec.CommandContext(r.ctx, "git", append(base, args...)...)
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

	files := r.committed(c)
	files = append(files, r.staged(gitDir)...)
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

	ids := make([]string, 0, len(files)+len(blobs))
	for _, f := range files {
		ids = append(ids, f.id)
	}
	ids = append(ids, blobs...)
	err = r.contents(ids, func(i int, content []byte) {
		if i < len(files) {
			f := files[i]
			c.AddVersion(core.Version{Path: f.path, Time: f.time, Source: "git", Detail: f.detail, Content: content})
			return
		}
		id := ids[i]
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

// committed returns HEAD's version of the files that no longer match it.
func (r repo) committed(c *core.Collector) []gitFile {
	head, err := r.out("log", "-1", "--format=%h %ct", "HEAD", "--")
	if err != nil {
		return nil // no commit yet
	}
	short, unix, _ := strings.Cut(strings.TrimSpace(head), " ")
	when := parseUnix(unix)

	inHead := map[string]bool{}
	var tracked []string
	entries := map[string]string{}
	tree, _ := r.out("ls-tree", "-r", "-z", "--full-name", "HEAD", "--", r.spec)
	for _, l := range strings.Split(tree, "\x00") {
		meta, name, ok := strings.Cut(l, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 3 || f[1] != "blob" || f[0] == "120000" {
			continue
		}
		p, ok := r.abs(name)
		if !ok {
			continue
		}
		inHead[core.Key(p)] = true
		entries[p] = f[2]
		if len(tracked) < maxTracked {
			tracked = append(tracked, p)
		}
	}
	c.SetRepo(tracked, inHead, when, r.ignored)

	var out []gitFile
	changed, _ := r.out("diff-index", "--name-only", "--no-ext-diff", "--no-renames", "-z", "HEAD", "--", r.spec)
	for _, name := range strings.Split(changed, "\x00") {
		if p, ok := r.abs(name); ok && name != "" && entries[p] != "" {
			out = append(out, gitFile{p, entries[p], "last commit " + short, when})
		}
	}
	return out
}

func (r repo) ignored(p string) bool {
	rel, err := filepath.Rel(r.dir, p)
	if err != nil {
		return false
	}
	// check-ignore does not accept --literal-pathspecs.
	cmd := exec.CommandContext(r.ctx, "git", "-C", r.dir, "check-ignore", "-q", "--no-index", "--", filepath.ToSlash(rel))
	return cmd.Run() == nil
}

// staged returns the versions waiting in the index that HEAD does not have.
func (r repo) staged(gitDir string) []gitFile {
	st, err := os.Stat(filepath.Join(gitDir, "index"))
	if err != nil {
		return nil
	}
	list, err := r.out("ls-files", "-s", "-z", "--full-name", "--", r.spec)
	if err != nil {
		return nil
	}
	head := map[string]string{}
	tree, _ := r.out("ls-tree", "-r", "-z", "--full-name", "HEAD", "--", r.spec)
	for _, l := range strings.Split(tree, "\x00") {
		if meta, name, ok := strings.Cut(l, "\t"); ok {
			if f := strings.Fields(meta); len(f) == 3 {
				head[name] = f[2]
			}
		}
	}
	var out []gitFile
	for _, l := range strings.Split(list, "\x00") {
		meta, name, ok := strings.Cut(l, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 3 || f[0] == "160000" || f[0] == "120000" || head[name] == f[1] {
			continue
		}
		if p, ok := r.abs(name); ok {
			out = append(out, gitFile{p, f[1], "staged", st.ModTime()})
		}
	}
	return out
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
