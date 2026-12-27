package core

import (
	"bytes"
	"context"
	"slices"
	"sort"
	"strings"
	"time"
)

// Hunk is one block of a patch. Lines start with ' ', '-' or '+'.
type Hunk struct {
	OldStart, NewStart int
	Lines              []string
}

// Patch is a logged edit without the full file. Old and New are set when the
// tool logged a text replacement as well.
type Patch struct {
	Path       string
	Time       time.Time
	Source     string
	Hunks      []Hunk
	Old, New   string
	ReplaceAll bool
	MoveTo     string // the file's new path, if the edit also renamed it
}

// after is the file's path once the edit is done.
func (p Patch) after() string {
	if p.MoveTo != "" {
		return p.MoveTo
	}
	return p.Path
}

// Replay turns patches into versions. A patch is applied forwards to the
// version before it, or backwards to the version after it, and every result
// becomes a starting point for the next patch. A patch only applies where all
// of its lines match, so most wrong starting points are refused. A change that
// nobody logged, on lines no patch touches, cannot be noticed: that is why the
// results are called rebuilt and not exact.
//
// It returns the new versions and how many patches found no starting point.
func Replay(ctx context.Context, versions []Version, patches []Patch) ([]Version, int) {
	r := replay{ctx: ctx}
	for _, v := range versions {
		if !v.Time.IsZero() {
			r.known = append(r.known, v)
		}
	}
	sort.SliceStable(r.known, func(i, j int) bool { return r.known[i].Time.Before(r.known[j].Time) })
	r.patches = append(r.patches, patches...)
	sort.SliceStable(r.patches, func(i, j int) bool { return r.patches[i].Time.Before(r.patches[j].Time) })
	r.done = make([]bool, len(patches))
	for progress := true; progress && ctx.Err() == nil; {
		progress = false
		for i := range r.patches {
			progress = !r.done[i] && r.step(i, true) || progress
		}
		for i := len(r.patches) - 1; i >= 0; i-- {
			progress = !r.done[i] && r.step(i, false) || progress
		}
	}
	left := 0
	for _, d := range r.done {
		if !d {
			left++
		}
	}
	return r.out, left
}

type replay struct {
	ctx     context.Context
	known   []Version // sorted by time
	patches []Patch   // sorted by time
	done    []bool
	out     []Version
}

// skew allows for a tool that logs an edit a moment after another tool saw it.
const skew = 2 * time.Second

// maxTries bounds how many versions one patch is tried on. The right one is
// next to it unless another tool saved many copies in between.
const maxTries = 100

func (r *replay) step(i int, forward bool) bool {
	p := r.patches[i]
	base, res, planted, ok := r.closest(i, forward)
	if !ok {
		return false
	}
	before, after := base, res
	if !forward {
		before, after = res, base
	}
	r.add(Version{Path: p.Path, Time: p.Time.Add(-time.Millisecond), Source: p.Source, Detail: "before an edit", Content: before, Planted: planted})
	r.add(Version{Path: p.after(), Time: p.Time, Source: p.Source, Detail: "after an edit", Content: after, Planted: planted})
	r.done[i] = true
	return true
}

func (r *replay) add(v Version) {
	v.Confidence = Rebuilt
	r.out = append(r.out, v)
	at := sort.Search(len(r.known), func(k int) bool { return r.known[k].Time.After(v.Time) })
	r.known = slices.Insert(r.known, at, v)
}

// closest finds the known version nearest in time to which patch i applies.
// Going forwards it considers versions up to the edit, going backwards later
// ones. It never looks past an edit that is still unresolved, because that
// would produce a file that never existed, nor past a rename, because then the
// same path meant another file.
func (r *replay) closest(i int, forward bool) (base, res []byte, planted, ok bool) {
	p := r.patches[i]
	path := Key(p.Path)
	if !forward {
		path = Key(p.after())
	}
	after := sort.Search(len(r.known), func(k int) bool { return r.known[k].Time.After(p.Time) })
	down, up := after-1, after
	for tries := 0; tries < maxTries && r.ctx.Err() == nil; {
		for down >= 0 && Key(r.known[down].Path) != path {
			down--
		}
		for up < len(r.known) && Key(r.known[up].Path) != path {
			up++
		}
		canDown := down >= 0
		if canDown {
			t := r.known[down].Time
			if forward {
				canDown = !r.gap(i, path, t, true)
			} else {
				canDown = !t.Before(p.Time.Add(-skew))
			}
		}
		canUp := !forward && up < len(r.known) && !r.gap(i, path, r.known[up].Time, false)
		var v Version
		switch {
		case canDown && (!canUp || p.Time.Sub(r.known[down].Time) <= r.known[up].Time.Sub(p.Time)):
			v = r.known[down]
			down--
		case canUp:
			v = r.known[up]
			up++
		default:
			return nil, nil, false, false
		}
		tries++
		if out, ok := p.Apply(v.Content, forward); ok {
			return v.Content, out, v.Planted, true
		}
	}
	return nil, nil, false, false
}

// gap reports an edit between patch i and time t that must not be crossed.
func (r *replay) gap(i int, path string, t time.Time, forward bool) bool {
	blocks := func(j int) bool {
		p := r.patches[j]
		if Key(p.Path) != path && Key(p.after()) != path {
			return false
		}
		return !r.done[j] || p.MoveTo != ""
	}
	if forward {
		for j := i - 1; j >= 0 && r.patches[j].Time.After(t); j-- {
			if blocks(j) {
				return true
			}
		}
		return false
	}
	for j := i + 1; j < len(r.patches) && !r.patches[j].Time.After(t); j++ {
		if blocks(j) {
			return true
		}
	}
	return false
}

// Apply runs the patch on content, or undoes it if forward is false.
func (p Patch) Apply(content []byte, forward bool) ([]byte, bool) {
	// The hunks are the stricter description. If they do not fit, this is not
	// the file that was edited, even if the replaced text occurs in it.
	if len(p.Hunks) > 0 {
		return applyHunks(content, p.Hunks, forward)
	}
	if p.Old == p.New {
		return content, p.MoveTo != "" // renamed without an edit
	}
	from, to := p.Old, p.New
	if !forward {
		from, to = to, from
	}
	// Undoing "replace all" is only safe if nothing else already read like New,
	// which cannot be known.
	if strings.TrimSpace(from) == "" || p.ReplaceAll && !forward {
		return nil, false
	}
	n := bytes.Count(content, []byte(from))
	if n == 0 && bytes.Contains(content, []byte("\r\n")) && !strings.Contains(from, "\r") {
		from, to = strings.ReplaceAll(from, "\n", "\r\n"), strings.ReplaceAll(to, "\n", "\r\n")
		n = bytes.Count(content, []byte(from))
	}
	if n == 0 || n > 1 && !p.ReplaceAll {
		return nil, false
	}
	return bytes.ReplaceAll(content, []byte(from), []byte(to)), true
}

// line is a line of text and the way it ends. An added line has no ending of
// its own and gets the one most lines of the file have.
type line struct{ text, eol string }

func splitLines(b []byte) (out []line, eol string) {
	crlf := 0
	for len(b) > 0 {
		var l line
		if i := bytes.IndexByte(b, '\n'); i < 0 {
			l.text, b = string(b), nil
		} else {
			l.text, l.eol, b = string(b[:i]), "\n", b[i+1:]
			if strings.HasSuffix(l.text, "\r") {
				l.text, l.eol = l.text[:len(l.text)-1], "\r\n"
				crlf++
			}
		}
		out = append(out, l)
	}
	if crlf*2 > len(out) {
		return out, "\r\n"
	}
	return out, "\n"
}

func applyHunks(content []byte, hunks []Hunk, forward bool) ([]byte, bool) {
	src, eol := splitLines(content)
	endNL := len(content) == 0 || content[len(content)-1] == '\n'
	var keepOpen, dropOpen bool // which side ends without a newline
	var out []line
	pos := 0
	for _, h := range hunks {
		start, drop, keep := h.OldStart, byte('-'), byte('+')
		if !forward {
			start, drop, keep = h.NewStart, '+', '-'
		}
		// A hunk that removes nothing names the line before it.
		touches := false
		for _, l := range h.Lines {
			if l == "" || l[0] == ' ' || l[0] == drop {
				touches = true
				break
			}
		}
		at := start - 1
		if !touches {
			at = start
			if start <= 1 && len(src) == 0 {
				at = 0
			}
		}
		if at < pos || at > len(src) {
			return nil, false
		}
		out = append(out, src[pos:at]...)
		pos = at
		for i, l := range h.Lines {
			if l == "" {
				l = " " // some writers trim empty context lines
			}
			switch l[0] {
			case ' ', drop:
				if pos >= len(src) || src[pos].text != strings.TrimSuffix(l[1:], "\r") {
					return nil, false
				}
				if l[0] == ' ' {
					out = append(out, src[pos])
				}
				pos++
			case keep:
				out = append(out, line{text: strings.TrimSuffix(l[1:], "\r")})
			case '\\': // "\ No newline at end of file" belongs to the line above
				if i > 0 && h.Lines[i-1] != "" {
					switch h.Lines[i-1][0] {
					case keep, ' ':
						keepOpen = true
					case drop:
						dropOpen = true
					}
				}
			default:
				return nil, false
			}
		}
	}
	out = append(out, src[pos:]...)
	var b bytes.Buffer
	for i, l := range out {
		b.WriteString(l.text)
		if i == len(out)-1 && (keepOpen || !endNL && !dropOpen) {
			break
		}
		if l.eol == "" {
			l.eol = eol
		}
		b.WriteString(l.eol)
	}
	return append([]byte{}, b.Bytes()...), true
}

// ParseUnified reads the hunks of a unified diff and ignores file headers.
func ParseUnified(diff string) ([]Hunk, bool) {
	var hunks []Hunk
	for _, l := range strings.Split(strings.TrimSuffix(diff, "\n"), "\n") {
		if strings.HasPrefix(l, "@@") {
			o, n, ok := hunkStarts(l)
			if !ok {
				return nil, false
			}
			hunks = append(hunks, Hunk{OldStart: o, NewStart: n})
			continue
		}
		if len(hunks) == 0 {
			continue
		}
		h := &hunks[len(hunks)-1]
		h.Lines = append(h.Lines, l)
	}
	return hunks, len(hunks) > 0
}

func hunkStarts(l string) (o, n int, ok bool) {
	f := strings.Fields(l)
	if len(f) < 3 || !strings.HasPrefix(f[1], "-") || !strings.HasPrefix(f[2], "+") {
		return 0, 0, false
	}
	o, ok1 := leadingInt(f[1][1:])
	n, ok2 := leadingInt(f[2][1:])
	return o, n, ok1 && ok2
}

func leadingInt(s string) (int, bool) {
	n, i := 0, 0
	for ; i < len(s) && s[i] >= '0' && s[i] <= '9' && n < 1<<30; i++ {
		n = n*10 + int(s[i]-'0')
	}
	return n, i > 0
}
