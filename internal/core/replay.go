package core

import (
	"bytes"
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
}

// Replay turns patches into versions. A patch is applied forwards to the
// version before it, or backwards to the version after it, and every result
// becomes a starting point for the next patch. A patch only applies where all
// of its lines match, so a wrong starting point is refused, not blended in.
//
// It returns the new versions and how many patches found no starting point.
func Replay(known []Version, patches []Patch) ([]Version, int) {
	known = append([]Version(nil), known...)
	patches = append([]Patch(nil), patches...)
	sort.SliceStable(patches, func(i, j int) bool { return patches[i].Time.Before(patches[j].Time) })
	var out []Version
	done := make([]bool, len(patches))
	add := func(p Patch, t time.Time, detail string, content []byte) {
		v := Version{Path: p.Path, Time: t, Source: p.Source, Detail: detail, Confidence: Rebuilt, Content: content}
		known = append(known, v)
		out = append(out, v)
	}
	forward := func(i int) bool {
		p := patches[i]
		base, res := closest(known, patches, done, i, true)
		if base == nil {
			return false
		}
		add(p, p.Time.Add(-time.Millisecond), "before an edit", base)
		add(p, p.Time, "after an edit", res)
		return true
	}
	backward := func(i int) bool {
		p := patches[i]
		base, res := closest(known, patches, done, i, false)
		if base == nil {
			return false
		}
		add(p, p.Time.Add(-time.Millisecond), "before an edit", res)
		add(p, p.Time, "after an edit", base)
		return true
	}
	for progress := true; progress; {
		progress = false
		for i := range patches {
			if !done[i] && forward(i) {
				done[i], progress = true, true
			}
		}
		for i := len(patches) - 1; i >= 0; i-- {
			if !done[i] && backward(i) {
				done[i], progress = true, true
			}
		}
	}
	left := 0
	for _, d := range done {
		if !d {
			left++
		}
	}
	return out, left
}

// skew allows for a tool that logs an edit a moment after another tool saw it.
const skew = 2 * time.Second

// closest finds the known version nearest in time to which patch i applies.
// Going forwards it considers versions up to the edit, going backwards later
// ones. A version is refused if an edit between it and patch i is still
// unresolved: using it would produce a file that never existed.
func closest(known []Version, patches []Patch, done []bool, i int, forward bool) (base, res []byte) {
	p := patches[i]
	var best time.Duration
	for _, v := range known {
		d := p.Time.Sub(v.Time)
		if !forward {
			d = -d
		}
		if v.Time.IsZero() || forward && d < 0 || !forward && d < -skew {
			continue
		}
		d = max(d, 0)
		if base != nil && d >= best || gap(patches, done, i, v.Time, forward) {
			continue
		}
		if r, ok := p.Apply(v.Content, forward); ok {
			base, res, best = v.Content, r, d
		}
	}
	return base, res
}

func gap(patches []Patch, done []bool, i int, t time.Time, forward bool) bool {
	if forward {
		for j := i - 1; j >= 0 && patches[j].Time.After(t); j-- {
			if !done[j] {
				return true
			}
		}
		return false
	}
	for j := i + 1; j < len(patches) && !patches[j].Time.After(t); j++ {
		if !done[j] {
			return true
		}
	}
	return false
}

// Apply runs the patch on content, or undoes it if forward is false.
func (p Patch) Apply(content []byte, forward bool) ([]byte, bool) {
	if len(p.Hunks) > 0 {
		if r, ok := applyHunks(content, p.Hunks, forward); ok {
			return r, true
		}
	}
	from, to := p.Old, p.New
	if !forward {
		from, to = to, from
	}
	if strings.TrimSpace(from) == "" || p.Old == p.New {
		return nil, false
	}
	n := bytes.Count(content, []byte(from))
	if n == 0 || n > 1 && !p.ReplaceAll {
		return nil, false
	}
	// Undoing "replace all" is only safe if nothing else already read like New,
	// which cannot be known.
	if p.ReplaceAll && !forward {
		return nil, false
	}
	return bytes.ReplaceAll(content, []byte(from), []byte(to)), true
}

func applyHunks(content []byte, hunks []Hunk, forward bool) ([]byte, bool) {
	eol := "\n"
	if bytes.Contains(content, []byte("\r\n")) {
		eol = "\r\n"
	}
	src := Lines(content)
	endNL := len(content) == 0 || content[len(content)-1] == '\n'
	var keepOpen, dropOpen bool // which side ends without a newline
	var out []string
	pos := 0
	for _, h := range hunks {
		start, drop, keep := h.OldStart, byte('-'), byte('+')
		if !forward {
			start, drop, keep = h.NewStart, '+', '-'
		}
		// A hunk that removes nothing names the line before it.
		touches := false
		for _, l := range h.Lines {
			if l != "" && (l[0] == ' ' || l[0] == drop) {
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
				if pos >= len(src) || src[pos] != strings.TrimSuffix(l[1:], "\r") {
					return nil, false
				}
				if l[0] == ' ' {
					out = append(out, src[pos])
				}
				pos++
			case keep:
				out = append(out, strings.TrimSuffix(l[1:], "\r"))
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
	if len(out) == 0 {
		return []byte{}, true
	}
	s := strings.Join(out, eol)
	if endNL && !keepOpen || dropOpen && !keepOpen {
		s += eol
	}
	return []byte(s), true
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
