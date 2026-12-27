// Package cli is recoup's command line.
package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/maximilianfeix/recoup/internal/core"
	"github.com/maximilianfeix/recoup/internal/source"
)

// Exit codes.
const (
	exitOK      = 0
	exitNothing = 1 // nothing was found
	exitError   = 2
)

// version is set when a release is built.
var version = ""

const usage = `recoup finds every version of a file that still exists on this machine.

Usage
  recoup [path]                  list versions of a file, or lost files in a folder
  recoup show <file> [n]         print version n (default: the newest that is not
                                 the file as it is now)
  recoup diff <file> [n]         compare version n with the file as it is now
  recoup restore <path> [n]      bring back a file, or all lost files in a folder
  recoup find <text> [folder]    search all versions, also of files without a name
  recoup sources [folder]        show where recoup looks and how far back that goes

Options
      --before <time>   ignore newer versions: 14:30, 2h, 3d, "2026-12-24 18:00"
      --to <folder>     restore into another folder
      --overwrite       also replace files that exist (keeps a .before-recoup copy)
  -n, --dry-run         show what restore would write
  -y, --yes             restore a folder without asking
  -a, --all             include files probably deleted on purpose, and files known
                        only from the project itself (source maps, *.orig, ...)
      --wait <time>     how long to search, default 20s
      --json            machine-readable output
  -h, --help            show this help
  -V, --version         show the version

recoup only reads until you run restore. Nothing leaves your machine.
Exit codes: 0 found, 1 nothing found, 2 error.
`

type app struct {
	out, err io.Writer
	st       style
	now      time.Time
	env      source.Env
	in       io.Reader
	tty      bool // someone can answer a question
	screen   bool // stdout is a terminal
}

// Main runs recoup and returns its exit code.
func Main(argv []string, stdout, stderr io.Writer) int {
	env, err := source.DefaultEnv()
	if err != nil {
		fmt.Fprintln(stderr, "recoup:", err)
		return exitError
	}
	a := app{out: stdout, err: stderr, st: newStyle(stdout, os.Getenv), now: time.Now(), env: env, in: os.Stdin}
	a.screen = isTerminal(stdout)
	a.tty = a.screen && isCharDevice(os.Stdin)
	return a.run(argv)
}

func isCharDevice(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func (a app) fail(format string, args ...any) int {
	fmt.Fprintf(a.err, "recoup: "+format+"\n", args...)
	return exitError
}

func (a app) run(argv []string) int {
	o, err := parse(argv, a.now)
	if err != nil {
		return a.fail("%v (see recoup --help)", err)
	}
	if o.help || o.command == "help" {
		fmt.Fprint(a.out, usage)
		return exitOK
	}
	if o.version {
		fmt.Fprintln(a.out, "recoup", buildVersion())
		return exitOK
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, o.wait)
	defer cancel()

	switch o.command {
	case "":
		return a.list(ctx, o)
	case "show", "diff":
		return a.print(ctx, o)
	case "restore":
		return a.restore(ctx, o)
	case "find":
		return a.find(ctx, o)
	default:
		return a.sources(ctx, o)
	}
}

func buildVersion() string {
	if version != "" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" {
		return bi.Main.Version
	}
	return "(unknown)"
}

// maxRows is how much a list shows without --all.
const maxRows = 20

type scan struct {
	core.Result
	gone    bool // the path itself is missing, so nothing below it is "on purpose"
	scope   core.Scope
	reports []core.Report
	took    time.Duration
	stopped error // the search ended early, so something may be missing
}

func (a app) scan(ctx context.Context, path string, before time.Time) (scan, error) {
	start := time.Now()
	scope, err := core.NewScope(path)
	if err != nil {
		return scan{}, err
	}
	c := core.NewCollector(scope)
	reports := source.Scan(ctx, source.All(a.env), c)
	for range 3 { // a renamed file has a past under other names
		next, more := c.Follow()
		if !more || ctx.Err() != nil {
			break
		}
		c = next
		reports = source.Scan(ctx, source.All(a.env), c)
	}
	_, err = os.Stat(scope.Root)
	s := scan{scope: scope, gone: err != nil, reports: reports, Result: c.Build(ctx, before)}
	s.took, s.stopped = time.Since(start), ctx.Err()
	if errors.Is(s.stopped, context.Canceled) {
		return s, errors.New("interrupted")
	}
	return s, nil
}

// file returns the history of the scope itself.
func (s scan) file() *core.History {
	for i := range s.Histories {
		if core.Key(s.Histories[i].Path) == core.Key(s.scope.Root) {
			return &s.Histories[i]
		}
	}
	return nil
}

func (a app) onePath(o options, fallback string) (string, error) {
	switch len(o.args) {
	case 0:
		if fallback == "" {
			return "", errors.New("which file?")
		}
		return fallback, nil
	case 1:
		return o.args[0], nil
	}
	return "", fmt.Errorf("unexpected argument %q", o.args[1])
}

func (a app) list(ctx context.Context, o options) int {
	path, err := a.onePath(o, ".")
	if err != nil {
		return a.fail("%v", err)
	}
	s, err := a.scan(ctx, path, o.before)
	if err != nil {
		return a.fail("%v", err)
	}
	if o.json {
		return a.listJSON(s)
	}
	defer a.warnings(s)
	if h := s.file(); h != nil {
		a.listFile(*h, path, o)
		return exitCode(h.Other())
	}
	if st, err := os.Stat(s.scope.Root); err != nil && len(s.Histories) == 0 || err == nil && !st.IsDir() {
		a.nothing(s, path)
		return exitNothing
	}
	return a.listDir(s, path, o)
}

func exitCode(found bool) int {
	if found {
		return exitOK
	}
	return exitNothing
}

func (a app) listFile(h core.History, path string, o options) {
	st := a.st
	state := ""
	if !h.Exists {
		state = "  " + st.red("gone from disk")
	}
	fmt.Fprintf(a.out, "%s%s\n\n", st.bold(clean(path)), state)
	fmt.Fprintln(a.out, st.dim("   #  last seen         lines  change       found in"))
	for i, e := range h.Entries {
		if i == maxRows && !o.all {
			fmt.Fprintln(a.out, st.dim(fmt.Sprintf("      and %d older, --all shows them", len(h.Entries)-i)))
			break
		}
		change := ""
		lines := "binary"
		if core.IsText(e.Content) {
			lines = strconv.Itoa(len(core.Lines(e.Content)))
			if i+1 < len(h.Entries) && core.IsText(h.Entries[i+1].Content) {
				add, del := core.Stat(h.Entries[i+1].Content, e.Content)
				change = st.green(pad(fmt.Sprintf("+%d", add), 6)) + st.red(pad(fmt.Sprintf("−%d", del), 6))
			}
		}
		if change == "" {
			change = strings.Repeat(" ", 12)
		}
		mark := " "
		if e.OnDisk {
			mark = st.green("=")
		}
		fmt.Fprintf(a.out, " %s%s  %s %s  %s %s\n", mark, st.cyan(padLeft(strconv.Itoa(e.N), 2)), pad(ago(e.Time, a.now), 16), padLeft(lines, 6), change, a.where(e))
	}
	fmt.Fprintln(a.out)
	for _, e := range h.Entries {
		if e.OnDisk {
			fmt.Fprintf(a.out, "%s is the file as it is now.\n", st.green("="))
			break
		}
	}
	q := quote(path)
	if o.beforeArg != "" { // the numbers are only right with the same limit
		q += " --before " + quote(o.beforeArg)
	}
	if b := h.Best(); b != nil {
		if h.Exists {
			fmt.Fprintf(a.out, "%s  compare it with the file now\n", st.bold(fmt.Sprintf("recoup diff %s %d", q, b.N)))
			fmt.Fprintf(a.out, "%s  replace the file, keep a copy\n", st.bold(fmt.Sprintf("recoup restore %s %d --overwrite", q, b.N)))
		} else {
			fmt.Fprintf(a.out, "%s  bring back #%d\n", st.bold("recoup restore "+q), b.N)
		}
	}
}

// where describes the places an entry was found, without repeating a source.
func (a app) where(e core.Entry) string {
	var parts []string
	seen := map[string]bool{}
	for _, s := range e.Sightings {
		if seen[s.Source] {
			continue
		}
		seen[s.Source] = true
		t := s.Source
		if s.Detail != "" {
			t += a.st.dim(", " + clean(s.Detail))
		}
		parts = append(parts, t)
	}
	switch e.Confidence {
	case core.Rebuilt:
		parts = append(parts, a.st.yellow("rebuilt"))
	case core.Guess:
		parts = append(parts, a.st.yellow("a guess"))
	}
	return strings.Join(parts, " · ")
}

func (a app) listDir(s scan, path string, o options) int {
	st := a.st
	var lost, changed []core.History
	settled, planted, guesses := 0, 0, 0
	for _, h := range s.Histories {
		b := h.Best()
		if b == nil {
			if h.Other() {
				guesses++
			}
			continue
		}
		switch {
		case b.Planted && !o.all:
			planted++
		case h.Exists:
			changed = append(changed, h)
		case h.Settled && !o.all && !s.gone:
			settled++
		default:
			lost = append(lost, h)
		}
	}
	if len(lost)+len(changed)+settled+planted+guesses == 0 {
		a.nothing(s, path)
		return exitNothing
	}
	limit := maxRows
	if o.all {
		limit = len(s.Histories)
	}
	table := func(title string, hs []core.History) {
		if len(hs) == 0 {
			return
		}
		fmt.Fprintf(a.out, "%s\n", st.bold(title))
		width := 24
		for _, h := range hs[:min(limit, len(hs))] {
			width = max(width, min(48, len([]rune(a.rel(s, h.Path)))))
		}
		for _, h := range hs[:min(limit, len(hs))] {
			b := h.Best()
			fmt.Fprintf(a.out, "  %s  %s  %s  %s\n", pad(clean(a.rel(s, h.Path)), width), pad(ago(b.Time, a.now), 16),
				pad(count(len(h.Entries), "version", "versions"), 12), a.where(*b))
		}
		if n := len(hs) - limit; n > 0 {
			fmt.Fprintln(a.out, st.dim(fmt.Sprintf("  and %d more, --all shows them", n)))
		}
		fmt.Fprintln(a.out)
	}
	table(count(len(lost), "lost file", "lost files")+" can come back", lost)
	table(count(len(changed), "file has", "files have")+" other versions", changed)
	if settled > 0 {
		fmt.Fprintln(a.out, st.dim(fmt.Sprintf("%s left out, probably deleted on purpose. --all shows them.", count(settled, "file", "files"))))
	}
	if planted > 0 {
		fmt.Fprintln(a.out, st.dim(fmt.Sprintf("%s only in source maps or leftover copies in the project. --all shows them.", count(planted, "file is", "files are"))))
	}
	if guesses > 0 {
		fmt.Fprintln(a.out, st.dim(fmt.Sprintf("%s only a guessed version. Name the file to see it, or use --json.", count(guesses, "file has", "files have"))))
	}
	before := ""
	if o.beforeArg != "" {
		before = " --before " + quote(o.beforeArg)
	}
	if len(lost) > 0 {
		fmt.Fprintf(a.out, "%s  bring back what is lost, newest version first\n", st.bold("recoup restore "+quote(path)+before))
	}
	example := lost
	if len(example) == 0 {
		example = changed
	}
	if len(example) > 0 {
		p := example[0].Path
		if rel, err := filepath.Rel(mustCwd(), p); err == nil {
			p = rel
		}
		fmt.Fprintf(a.out, "%s  see all versions of one file\n", st.bold("recoup "+quote(p)+before))
	}
	return exitOK
}

func mustCwd() string {
	d, _ := os.Getwd()
	return d
}

func (a app) rel(s scan, p string) string {
	if r, err := filepath.Rel(s.scope.Root, p); err == nil {
		return r
	}
	return p
}

// nothing explains an empty result, so that the user knows what was ruled out.
func (a app) nothing(s scan, path string) {
	fmt.Fprintf(a.out, "No other version of %s was found.\n\n", a.st.bold(clean(path)))
	a.reports(s.reports)
	if n := len(s.Unnamed); n > 0 {
		fmt.Fprintf(a.out, "\n%s in git resemble no known file. Search them with: recoup find <text you remember>\n", count(n, "nameless object", "nameless objects"))
	}
}

func (a app) reports(rs []core.Report) {
	for _, r := range rs {
		if !r.Found {
			fmt.Fprintf(a.out, "  %s  %s\n", pad(r.Source, 15), a.st.dim("not found here"))
			continue
		}
		line := r.Looked
		if !r.Oldest.IsZero() {
			line += ", oldest from " + r.Oldest.Local().Format("Jan 2 2006")
		}
		fmt.Fprintf(a.out, "  %s  %s\n", pad(r.Source, 15), line)
	}
}

func (a app) warnings(s scan) {
	for _, r := range s.reports {
		for _, w := range r.Warnings {
			fmt.Fprintf(a.err, "%s %s: %s\n", a.st.yellow("note"), r.Source, clean(w))
		}
	}
	if s.stopped != nil {
		fmt.Fprintf(a.err, "%s the search stopped after %s and is incomplete; --wait 5m gives it more time\n", a.st.yellow("note"), s.took.Round(100*time.Millisecond))
	}
	if s.TooBig > 0 {
		fmt.Fprintf(a.err, "%s %s larger than 20 MB skipped\n", a.st.yellow("note"), count(s.TooBig, "version", "versions"))
	}
	if s.Full {
		fmt.Fprintf(a.err, "%s more than 1 GB of versions found, the rest was skipped; name a smaller folder\n", a.st.yellow("note"))
	}
	if s.Unapplied > 0 {
		fmt.Fprintf(a.err, "%s %s in agent logs could not be rebuilt, because no matching full version survived\n", a.st.yellow("note"), count(s.Unapplied, "edit", "edits"))
	}
}

type entryJSON struct {
	N          int             `json:"n"`
	Time       time.Time       `json:"time,omitzero"`
	Bytes      int             `json:"bytes"`
	Lines      int             `json:"lines,omitempty"`
	SHA256     string          `json:"sha256"`
	Confidence string          `json:"confidence"`
	OnDisk     bool            `json:"on_disk"`
	Sightings  []core.Sighting `json:"found_in"`
}

type fileJSON struct {
	Path     string      `json:"path"`
	Exists   bool        `json:"exists"`
	Settled  bool        `json:"probably_deleted_on_purpose"`
	Versions []entryJSON `json:"versions"`
}

func (a app) listJSON(s scan) int {
	files := []fileJSON{}
	for _, h := range s.Histories {
		f := fileJSON{Path: h.Path, Exists: h.Exists, Settled: h.Settled}
		for _, e := range h.Entries {
			j := entryJSON{N: e.N, Time: e.Time, Bytes: len(e.Content), SHA256: e.SHA(), Confidence: e.Confidence.String(), OnDisk: e.OnDisk, Sightings: e.Sightings}
			if core.IsText(e.Content) {
				j.Lines = len(core.Lines(e.Content))
			}
			f.Versions = append(f.Versions, j)
		}
		files = append(files, f)
	}
	a.writeJSON(map[string]any{"root": s.scope.Root, "files": files, "nameless_objects": len(s.Unnamed), "edits_not_rebuilt": s.Unapplied, "sources": s.reports, "complete": s.stopped == nil})
	for _, h := range s.Histories {
		if h.Other() {
			return exitOK
		}
	}
	return exitNothing
}

func (a app) writeJSON(v any) {
	enc := json.NewEncoder(a.out)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// pick returns the version a command should use: the numbered one or the best.
func (a app) pick(s scan, h *core.History, args []string) (*core.Entry, error) {
	if len(args) == 0 {
		if b := h.Best(); b != nil {
			return b, nil
		}
		if h.AsOf {
			return nil, errors.New("the file is already as it was then; name a version by its number")
		}
		return nil, errors.New("the only versions are the file as it is now, or guesses; name one by its number")
	}
	n, err := strconv.Atoi(strings.TrimPrefix(args[0], "#"))
	if err != nil || n < 1 || n > len(h.Entries) {
		return nil, fmt.Errorf("there is no version %q, recoup found %d", args[0], len(h.Entries))
	}
	return &h.Entries[n-1], nil
}

func (a app) print(ctx context.Context, o options) int {
	if len(o.args) == 0 || len(o.args) > 2 {
		return a.fail("usage: recoup %s <file> [n]", o.command)
	}
	s, err := a.scan(ctx, o.args[0], o.before)
	if err != nil {
		return a.fail("%v", err)
	}
	h := s.file()
	if h == nil {
		if len(s.Histories) > 0 {
			return a.fail("%s is a folder; name one file", clean(o.args[0]))
		}
		a.nothing(s, o.args[0])
		return exitNothing
	}
	e, err := a.pick(s, h, o.args[1:])
	if err != nil {
		return a.fail("%v", err)
	}
	if o.command == "show" {
		if a.screen {
			if !core.IsText(e.Content) {
				return a.fail("this is a binary file; send it to a file or use restore --to")
			}
			fmt.Fprint(a.out, screen(string(e.Content)))
			return exitOK
		}
		if _, err := a.out.Write(e.Content); err != nil {
			return a.fail("%v", err)
		}
		return exitOK
	}
	now, name := []byte(nil), clean(o.args[0])
	if h.Exists {
		var ok bool
		if now, ok = core.ReadFile(h.Path); !ok {
			return a.fail("%s cannot be read as it is now", name)
		}
	}
	if !core.IsText(now) || !core.IsText(e.Content) {
		return a.fail("this is a binary file; use restore --to to compare it yourself")
	}
	d := core.Unified(now, e.Content, name+" (now)", fmt.Sprintf("%s (#%d, %s)", name, e.N, ago(e.Time, a.now)))
	if d == "" {
		if h.Exists && !bytes.Equal(now, e.Content) {
			fmt.Fprintln(a.err, "Only line endings differ.")
			return exitOK
		}
		fmt.Fprintln(a.err, "No difference.")
		return exitOK
	}
	for _, l := range strings.SplitAfter(d, "\n") {
		text := strings.TrimSuffix(l, "\n")
		if a.screen {
			text = screen(text)
		}
		switch {
		case strings.HasPrefix(l, "+"):
			text = a.st.green(text)
		case strings.HasPrefix(l, "-"):
			text = a.st.red(text)
		case strings.HasPrefix(l, "@@"):
			text = a.st.cyan(text)
		}
		if l != "" {
			fmt.Fprintln(a.out, text)
		}
	}
	return exitOK
}

func (a app) restore(ctx context.Context, o options) int {
	if len(o.args) == 0 || len(o.args) > 2 {
		return a.fail("usage: recoup restore <path> [n]")
	}
	s, err := a.scan(ctx, o.args[0], o.before)
	if err != nil {
		return a.fail("%v", err)
	}
	defer a.warnings(s)
	if s.stopped != nil && !o.dryRun {
		return a.fail("nothing was written, because a better version may be in a place not searched yet. Try again with --wait 5m")
	}
	root := s.scope.Existing()
	if o.to != "" {
		if root, err = filepath.Abs(o.to); err != nil {
			return a.fail("%v", err)
		}
	}
	if l := linked(a.trusted(s.scope.Existing()), root); l != "" {
		return a.fail("%s is a link inside the project; name the folder it leads to", clean(l))
	}
	h := s.file()
	if h != nil {
		return a.restoreFile(s, h, o, root)
	}
	if len(o.args) == 2 {
		return a.fail("a version number needs a file, and %s is a folder or unknown", clean(o.args[0]))
	}
	if s.gone && len(s.Histories) == 0 {
		a.nothing(s, o.args[0])
		return exitNothing
	}
	return a.restoreDir(s, o, root)
}

// trusted returns the folder below which links are not followed. The files that
// mark a project may be missing or lie behind a link, so the working directory
// counts as well if it is further up.
func (a app) trusted(dir string) string {
	top := source.Outermost(a.env.Home, dir)
	if rel, err := filepath.Rel(mustCwd(), top); err == nil && filepath.IsLocal(rel) {
		return mustCwd()
	}
	return top
}

func (a app) restoreFile(s scan, h *core.History, o options, root string) int {
	e, err := a.pick(s, h, o.args[1:])
	if err != nil {
		return a.fail("%v", err)
	}
	w := write{target: h.Path, entry: e, replace: o.overwrite}
	if o.to != "" {
		w.target = filepath.Join(root, filepath.Base(h.Path))
	} else if h.Exists && !o.overwrite {
		return a.fail("%s exists. Add --overwrite to replace it (a copy is kept), or --to <folder>", clean(o.args[0]))
	}
	return a.writeAll(s, []write{w}, root, o)
}

func (a app) restoreDir(s scan, o options, root string) int {
	var plan []write
	settled, kept, planted := 0, 0, 0
	for i := range s.Histories {
		h := &s.Histories[i]
		e := h.Best()
		if e == nil {
			continue
		}
		if h.Settled && !o.all && !s.gone {
			settled++
			continue
		}
		// Whoever made the project decides what is in its source maps and
		// leftover copies, so they are only written back when asked for.
		if e.Planted && !o.all && o.to == "" {
			planted++
			continue
		}
		w := write{target: h.Path, entry: e, replace: o.overwrite}
		if o.to != "" {
			rel, err := filepath.Rel(s.scope.Root, h.Path)
			if err != nil || !filepath.IsLocal(rel) {
				continue
			}
			w.target = filepath.Join(root, rel)
		} else if h.Exists && !o.overwrite {
			kept++
			continue
		}
		plan = append(plan, w)
	}
	if kept > 0 {
		fmt.Fprintln(a.err, a.st.dim(fmt.Sprintf("%s on disk with other versions, left alone. --overwrite replaces them.", count(kept, "file is", "files are"))))
	}
	if settled > 0 {
		fmt.Fprintln(a.err, a.st.dim(fmt.Sprintf("%s left out, probably deleted on purpose. --all includes them.", count(settled, "file was", "files were"))))
	}
	if planted > 0 {
		fmt.Fprintln(a.err, a.st.dim(fmt.Sprintf("%s known only from the project itself (source maps, leftover copies), left out. Check, then use --all or --to.", count(planted, "file is", "files are"))))
	}
	if len(plan) == 0 {
		fmt.Fprintln(a.out, "Nothing to restore.")
		return exitNothing
	}
	if !o.dryRun && !o.yes && o.to == "" {
		if !a.tty {
			return a.fail("restoring a folder needs --yes when nobody can be asked (--dry-run shows the plan)")
		}
		a.showPlan(plan)
		fmt.Fprintf(a.out, "\nWrite %s? [y/N] ", count(len(plan), "file", "files"))
		line, _ := bufio.NewReader(a.in).ReadString('\n')
		if l := strings.ToLower(strings.TrimSpace(line)); l != "y" && l != "yes" {
			fmt.Fprintln(a.out, "Nothing was written.")
			return exitOK
		}
	}
	return a.writeAll(s, plan, root, o)
}

func (a app) showPlan(plan []write) {
	for _, w := range plan {
		fmt.Fprintf(a.out, "  %s  %s  %s\n", clean(short(w.target)), a.st.dim(ago(w.entry.Time, a.now)), a.where(*w.entry))
	}
}

func short(p string) string {
	if rel, err := filepath.Rel(mustCwd(), p); err == nil && filepath.IsLocal(rel) {
		return rel
	}
	return p
}

func (a app) writeAll(s scan, plan []write, root string, o options) int {
	if o.dryRun {
		var free []write
		for _, w := range plan {
			if _, err := os.Lstat(w.target); err == nil && !w.replace {
				fmt.Fprintf(a.err, "%s exists and would be left alone\n", clean(short(w.target)))
				continue
			}
			free = append(free, w)
		}
		a.showPlan(free)
		fmt.Fprintf(a.out, "\n%s would be written. Nothing was changed.\n", count(len(free), "file", "files"))
		return exitOK
	}
	if o.to != "" {
		if err := os.MkdirAll(root, 0o755); err != nil {
			return a.fail("%v", err)
		}
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return a.fail("%v", err)
	}
	defer dir.Close()
	done, failed, rebuilt := 0, 0, 0
	for _, w := range plan {
		backup, err := w.run(dir)
		if err != nil {
			failed++
			fmt.Fprintf(a.err, "%s %s: %s\n", a.st.red("failed"), clean(short(w.target)), clean(err.Error()))
			continue
		}
		done++
		fmt.Fprintf(a.out, "%s %s  %s  %s\n", a.st.green("restored"), clean(short(w.target)), a.st.dim(ago(w.entry.Time, a.now)), a.where(*w.entry))
		if w.entry.Confidence == core.Rebuilt && !w.entry.Planted {
			rebuilt++
		}
		if backup != "" {
			fmt.Fprintf(a.out, "         %s\n", a.st.dim("previous content is in "+clean(short(backup))))
		}
	}
	if len(plan) > 1 {
		fmt.Fprintf(a.out, "\n%s restored", count(done, "file", "files"))
		if failed > 0 {
			fmt.Fprintf(a.out, ", %d failed", failed)
		}
		fmt.Fprintln(a.out, ".")
	}
	if rebuilt > 0 {
		fmt.Fprintln(a.err, a.st.dim("Rebuilt means put together from logged edits. A change that no tool logged can be missing, so read it once."))
	}
	if failed > 0 {
		return exitError
	}
	return exitOK
}

type match struct {
	Path   string          `json:"path,omitempty"`
	N      int             `json:"n,omitempty"`
	Object string          `json:"object,omitempty"`
	Time   time.Time       `json:"time,omitzero"`
	Line   int             `json:"line"`
	Text   string          `json:"text"`
	Found  []core.Sighting `json:"found_in,omitempty"`
}

func (a app) find(ctx context.Context, o options) int {
	if len(o.args) == 0 || len(o.args) > 2 || o.args[0] == "" {
		return a.fail("usage: recoup find <text> [folder]")
	}
	dir := "."
	if len(o.args) == 2 {
		dir = o.args[1]
	}
	s, err := a.scan(ctx, dir, o.before)
	if err != nil {
		return a.fail("%v", err)
	}
	hits := []match{}
	for _, h := range s.Histories {
		for _, e := range h.Entries {
			if n, t, ok := findLine(e.Content, o.args[0]); ok {
				hits = append(hits, match{Path: h.Path, N: e.N, Time: e.Time, Line: n, Text: t, Found: e.Sightings})
			}
		}
	}
	for _, b := range s.Unnamed {
		if n, t, ok := findLine(b.Content, o.args[0]); ok {
			hits = append(hits, match{Object: b.ID, Time: b.Time, Line: n, Text: t})
		}
	}
	if o.json {
		a.writeJSON(map[string]any{"root": s.scope.Root, "matches": hits, "sources": s.reports})
	} else {
		last := ""
		for _, m := range hits {
			head := "nameless git object"
			if m.Path != "" {
				head = short(m.Path)
			}
			if head != last || m.Path == "" {
				fmt.Fprintln(a.out, a.st.bold(clean(head)))
				last = head
			}
			id := "#" + strconv.Itoa(m.N)
			if m.Path == "" {
				id = "git cat-file -p " + m.Object[:12]
			}
			fmt.Fprintf(a.out, "  %s  %s  %s %s\n", a.st.cyan(id), pad(ago(m.Time, a.now), 16), a.st.dim(strconv.Itoa(m.Line)+":"), clean(m.Text))
		}
		if len(hits) == 0 {
			fmt.Fprintf(a.out, "No surviving version contains %q.\n\n", o.args[0])
			a.reports(s.reports)
		}
		a.warnings(s)
	}
	if len(hits) == 0 {
		return exitNothing
	}
	return exitOK
}

func findLine(content []byte, text string) (int, string, bool) {
	if !core.IsText(content) || !bytes.Contains(content, []byte(text)) {
		return 0, "", false
	}
	for i, l := range core.Lines(content) {
		if at := strings.Index(l, text); at >= 0 {
			l = strings.TrimSpace(l)
			if r := []rune(l); len(r) > 100 {
				l = string(r[:100]) + "…"
			}
			return i + 1, l, true
		}
	}
	return 0, "", false
}

func (a app) sources(ctx context.Context, o options) int {
	path, err := a.onePath(o, ".")
	if err != nil {
		return a.fail("%v", err)
	}
	s, err := a.scan(ctx, path, o.before)
	if err != nil {
		return a.fail("%v", err)
	}
	if o.json {
		a.writeJSON(s.reports)
		return exitOK
	}
	a.reports(s.reports)
	versions := 0
	for _, h := range s.Histories {
		versions += len(h.Entries)
	}
	fmt.Fprintf(a.out, "\n%s of %s in %s, searched in %s.\n", count(versions, "version", "versions"), count(len(s.Histories), "file", "files"), clean(path), s.took.Round(10*time.Millisecond))
	a.warnings(s)
	return exitOK
}

// quote makes a path safe to paste into a shell.
func quote(p string) string {
	p = filepath.ToSlash(clean(p)) // a backslash would vanish in Git Bash
	if strings.HasPrefix(p, "-") {
		p = "./" + p
	}
	plain := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_-+=./:", r)
	}
	if strings.IndexFunc(p, func(r rune) bool { return !plain(r) }) < 0 {
		return p
	}
	if runtime.GOOS != "windows" {
		return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
	}
	// Double quotes work in every Windows shell, but PowerShell expands $ and
	// ` in them and also ends a string at a typographic quote.
	if !strings.ContainsAny(p, "$`\u2018\u2019\u201a\u201b\u201c\u201d\u201e") {
		return `"` + p + `"`
	}
	var b strings.Builder
	for _, r := range p {
		if strings.ContainsRune("'\u2018\u2019\u201a\u201b", r) {
			b.WriteRune(r)
		}
		b.WriteRune(r)
	}
	return "'" + b.String() + "'"
}
