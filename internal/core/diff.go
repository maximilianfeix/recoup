package core

import (
	"fmt"
	"strings"
)

// maxEdits bounds the work for files that have little in common.
const maxEdits = 1500

type op struct {
	kind byte // ' ', '-' or '+'
	line string
}

// diffLines compares two files with Myers' algorithm.
func diffLines(a, b []string) []op {
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	post := 0
	for post < len(a)-pre && post < len(b)-pre && a[len(a)-1-post] == b[len(b)-1-post] {
		post++
	}
	var ops []op
	for _, l := range a[:pre] {
		ops = append(ops, op{' ', l})
	}
	ops = append(ops, myers(a[pre:len(a)-post], b[pre:len(b)-post])...)
	for _, l := range a[len(a)-post:] {
		ops = append(ops, op{' ', l})
	}
	return ops
}

func myers(a, b []string) []op {
	n, m := len(a), len(b)
	limit := min(n+m, maxEdits)
	v := make([]int, 2*limit+3)
	off := limit + 1
	var trace [][]int
	for d := 0; d <= limit; d++ {
		trace = append(trace, append([]int(nil), v[off-d-1:off+d+2]...))
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || k != d && v[off+k-1] < v[off+k+1] {
				x = v[off+k+1]
			} else {
				x = v[off+k-1] + 1
			}
			for x < n && x-k < m && a[x] == b[x-k] {
				x++
			}
			v[off+k] = x
			if x >= n && x-k >= m {
				return walk(a, b, trace)
			}
		}
	}
	// Too different to be worth aligning: show it as a full replacement.
	var ops []op
	for _, l := range a {
		ops = append(ops, op{'-', l})
	}
	for _, l := range b {
		ops = append(ops, op{'+', l})
	}
	return ops
}

func walk(a, b []string, trace [][]int) []op {
	x, y := len(a), len(b)
	var rev []op
	for d := len(trace) - 1; d >= 0; d-- {
		v := trace[d] // v[i] is diagonal i-d-1
		at := func(k int) int { return v[k+d+1] }
		k := x - y
		pk := k - 1
		if k == -d || k != d && at(k-1) < at(k+1) {
			pk = k + 1
		}
		px := at(pk)
		py := px - pk
		if d == 0 {
			px, py = 0, 0
		}
		for x > px && y > py {
			x--
			y--
			rev = append(rev, op{' ', a[x]})
		}
		if d == 0 {
			break
		}
		if x > px {
			x--
			rev = append(rev, op{'-', a[x]})
		} else if y > py {
			y--
			rev = append(rev, op{'+', b[y]})
		}
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev
}

// Stat counts the lines added and removed between two files.
func Stat(a, b []byte) (added, removed int) {
	for _, o := range diffLines(Lines(a), Lines(b)) {
		switch o.kind {
		case '+':
			added++
		case '-':
			removed++
		}
	}
	return
}

// Unified returns a unified diff with three lines of context, or "" if the
// files have the same lines.
func Unified(a, b []byte, nameA, nameB string) string {
	const context = 3
	ops := diffLines(Lines(a), Lines(b))
	show := make([]bool, len(ops))
	changed := false
	for i, o := range ops {
		if o.kind != ' ' {
			changed = true
			for j := max(0, i-context); j <= min(len(ops)-1, i+context); j++ {
				show[j] = true
			}
		}
	}
	if !changed {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "--- %s\n+++ %s\n", nameA, nameB)
	la, lb := 1, 1
	for i := 0; i < len(ops); {
		if !show[i] {
			la++
			lb++
			i++
			continue
		}
		j, ca, cb := i, 0, 0
		for ; j < len(ops) && show[j]; j++ {
			if ops[j].kind != '+' {
				ca++
			}
			if ops[j].kind != '-' {
				cb++
			}
		}
		sa, sbb := la, lb
		if ca == 0 {
			sa--
		}
		if cb == 0 {
			sbb--
		}
		fmt.Fprintf(&sb, "@@ -%d,%d +%d,%d @@\n", sa, ca, sbb, cb)
		for _, o := range ops[i:j] {
			sb.WriteByte(o.kind)
			sb.WriteString(o.line)
			sb.WriteByte('\n')
		}
		la += ca
		lb += cb
		i = j
	}
	return sb.String()
}
