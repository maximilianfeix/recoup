package core

import (
	"context"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func at(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }

func randomFile(r *rand.Rand, words int) string {
	var sb strings.Builder
	for range r.Intn(40) {
		sb.WriteString(strings.Repeat(string(rune('a'+r.Intn(words))), 1+r.Intn(3)))
		sb.WriteByte('\n')
	}
	return sb.String()
}

// A diff between two files must turn each one into the other.
func TestDiffRoundTrip(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for i := range 5000 {
		a, b := randomFile(r, 4), randomFile(r, 4)
		d := Unified([]byte(a), []byte(b), "a", "b")
		if d == "" {
			if a != b {
				t.Fatalf("#%d: no diff for different files %q %q", i, a, b)
			}
			continue
		}
		hunks, ok := ParseUnified(d)
		if !ok {
			t.Fatalf("#%d: cannot parse\n%s", i, d)
		}
		p := Patch{Hunks: hunks}
		if got, ok := p.Apply([]byte(a), true); !ok || string(got) != b {
			t.Fatalf("#%d forward: ok=%v\na %q\nb %q\ngot %q\n%s", i, ok, a, b, got, d)
		}
		if got, ok := p.Apply([]byte(b), false); !ok || string(got) != a {
			t.Fatalf("#%d backward: ok=%v\na %q\nb %q\ngot %q\n%s", i, ok, a, b, got, d)
		}
	}
}

func TestStat(t *testing.T) {
	add, del := Stat([]byte("a\nb\nc\n"), []byte("a\nx\ny\nc\n"))
	if add != 2 || del != 1 {
		t.Fatalf("got +%d -%d", add, del)
	}
}

func TestApplyRefusesWrongBase(t *testing.T) {
	hunks, _ := ParseUnified("@@ -1,3 +1,3 @@\n a\n-b\n+B\n c\n")
	if _, ok := (Patch{Hunks: hunks}).Apply([]byte("a\nother\nc\n"), true); ok {
		t.Fatal("patch applied to a file it does not describe")
	}
}

func TestApplyKeepsLineEndings(t *testing.T) {
	hunks, _ := ParseUnified("@@ -1,3 +1,3 @@\n a\n-b\n+B\n c\n")
	got, ok := (Patch{Hunks: hunks}).Apply([]byte("a\r\nb\r\nc\r\n"), true)
	if !ok || string(got) != "a\r\nB\r\nc\r\n" {
		t.Fatalf("got %q %v", got, ok)
	}
}

func TestApplyNoNewlineAtEnd(t *testing.T) {
	d := "@@ -1,2 +1,2 @@\n a\n-b\n\\ No newline at end of file\n+B\n\\ No newline at end of file\n"
	hunks, _ := ParseUnified(d)
	got, ok := (Patch{Hunks: hunks}).Apply([]byte("a\nb"), true)
	if !ok || string(got) != "a\nB" {
		t.Fatalf("got %q %v", got, ok)
	}
	got, ok = (Patch{Hunks: hunks}).Apply([]byte("a\nB"), false)
	if !ok || string(got) != "a\nb" {
		t.Fatalf("back: got %q %v", got, ok)
	}
}

func TestApplyTextReplacement(t *testing.T) {
	p := Patch{Old: "one", New: "two"}
	if _, ok := p.Apply([]byte("one one"), true); ok {
		t.Fatal("an ambiguous replacement was applied")
	}
	if got, ok := p.Apply([]byte("x two"), false); !ok || string(got) != "x one" {
		t.Fatalf("got %q %v", got, ok)
	}
	p.ReplaceAll = true
	if got, ok := p.Apply([]byte("one one"), true); !ok || string(got) != "two two" {
		t.Fatalf("got %q %v", got, ok)
	}
	if _, ok := p.Apply([]byte("two two"), false); ok {
		t.Fatal("undid replace-all, which is not decidable")
	}
}

// One full version is enough to rebuild a chain of edits in both directions.
func TestReplayBothDirections(t *testing.T) {
	states := []string{"a\nb\nc\n", "a\nB\nc\n", "a\nB\nc\nd\n", "A\nB\nc\nd\n"}
	var patches []Patch
	for i := 1; i < len(states); i++ {
		h, _ := ParseUnified(Unified([]byte(states[i-1]), []byte(states[i]), "", ""))
		patches = append(patches, Patch{Path: "f", Time: at(i * 10), Source: "s", Hunks: h})
	}
	for k := range states {
		out, left := Replay(context.Background(), []Version{{Path: "f", Time: at(k*10 + 5), Content: []byte(states[k])}}, patches)
		if left != 0 {
			t.Fatalf("from state %d: %d patches left", k, left)
		}
		found := map[string]bool{states[k]: true}
		for _, v := range out {
			found[string(v.Content)] = true
			if v.Confidence != Rebuilt {
				t.Fatal("rebuilt content must be marked")
			}
		}
		for i, s := range states {
			if !found[s] {
				t.Errorf("from state %d: state %d was not rebuilt", k, i)
			}
		}
	}
}

func scopeIn(t *testing.T) (Scope, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := NewScope(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func TestBuildMergesSameContent(t *testing.T) {
	s, dir := scopeIn(t)
	c := NewCollector(s)
	p := filepath.Join(dir, "f.txt")
	c.AddVersion(Version{Path: p, Time: at(1), Source: "log", Confidence: Rebuilt, Content: []byte("x\ny")})
	c.AddVersion(Version{Path: p, Time: at(0), Source: "editor", Content: []byte("x\r\ny\r\n")})
	h := c.Build(context.Background(), time.Time{}).Histories
	if len(h) != 1 || len(h[0].Entries) != 1 {
		t.Fatalf("got %+v", h)
	}
	e := h[0].Entries[0]
	if e.Confidence != Exact || string(e.Content) != "x\r\ny\r\n" || !e.Time.Equal(at(1)) || len(e.Sightings) != 2 {
		t.Fatalf("got %+v", e)
	}
}

func TestBuildBefore(t *testing.T) {
	s, dir := scopeIn(t)
	c := NewCollector(s)
	p := filepath.Join(dir, "f")
	c.AddVersion(Version{Path: p, Time: at(1), Content: []byte("old")})
	c.AddVersion(Version{Path: p, Time: at(9), Content: []byte("new")})
	c.AddVersion(Version{Path: p, Content: []byte("undated")})
	h := c.Build(context.Background(), at(5)).Histories
	if len(h) != 1 || len(h[0].Entries) != 1 || string(h[0].Entries[0].Content) != "old" {
		t.Fatalf("got %+v", h)
	}
}

func TestBestSkipsGuessesAndEmptyFiles(t *testing.T) {
	s, dir := scopeIn(t)
	c := NewCollector(s)
	p := filepath.Join(dir, "f")
	c.AddVersion(Version{Path: p, Time: at(1), Content: []byte("good")})
	c.AddVersion(Version{Path: p, Time: at(2), Content: []byte("\n")})
	c.AddVersion(Version{Path: p, Time: at(3), Confidence: Guess, Content: []byte("guess")})
	if b := c.Build(context.Background(), time.Time{}).Histories[0].Best(); b == nil || string(b.Content) != "good" {
		t.Fatalf("got %+v", b)
	}
}

func TestNamelessBlobs(t *testing.T) {
	s, dir := scopeIn(t)
	c := NewCollector(s)
	text := "func total() int {\n  sum := 0\n  for _, x := range items {\n    sum += x.price\n  }\n  return sum\n}\n"
	c.AddVersion(Version{Path: filepath.Join(dir, "cart.go"), Time: at(1), Content: []byte(text)})
	c.AddVersion(Version{Path: filepath.Join(dir, "other.go"), Time: at(1), Content: []byte("package other\nvar unrelated = true\nvar more = 1\n")})
	c.AddBlob(Blob{ID: "aaaaaaaaaa", Time: at(2), Content: []byte(strings.Replace(text, "return sum", "return sum * 2", 1))})
	c.AddBlob(Blob{ID: "bbbbbbbbbb", Content: []byte("something else\nentirely different\nthan the others\n")})
	r := c.Build(context.Background(), time.Time{})
	if len(r.Unnamed) != 1 || r.Unnamed[0].ID != "bbbbbbbbbb" {
		t.Fatalf("unnamed: %+v", r.Unnamed)
	}
	for _, h := range r.Histories {
		if strings.HasSuffix(h.Path, "cart.go") {
			if len(h.Entries) != 2 || h.Entries[0].Confidence != Guess {
				t.Fatalf("got %+v", h.Entries)
			}
			return
		}
	}
	t.Fatal("cart.go is missing")
}

func TestScope(t *testing.T) {
	s, dir := scopeIn(t)
	if _, ok := s.Match(dir + "-other" + string(filepath.Separator) + "f"); ok {
		t.Error("matched a sibling with the same prefix")
	}
	if _, ok := s.Match(filepath.Join(dir, "..", "f")); ok {
		t.Error("matched a parent")
	}
	if p, ok := s.Match(filepath.Join(dir, "x", "..", "f")); !ok || p != filepath.Join(dir, "f") {
		t.Errorf("got %q %v", p, ok)
	}
	if runtime.GOOS == "windows" {
		if _, ok := s.Match("/" + strings.ToLower(filepath.ToSlash(dir)) + "/f"); !ok {
			t.Error("did not match the way VS Code writes a Windows path")
		}
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skip("cannot create links here")
	}
	ls, _ := NewScope(filepath.Join(link, "gone"))
	real, _ := filepath.EvalSymlinks(dir)
	if p, ok := ls.Match(filepath.Join(real, "gone", "f")); !ok || p != filepath.Join(link, "gone", "f") {
		t.Errorf("through a link: got %q %v", p, ok)
	}
}

func FuzzApply(f *testing.F) {
	f.Add("a\nb\n", "@@ -1,2 +1,2 @@\n a\n-b\n+c\n")
	f.Fuzz(func(t *testing.T, content, diff string) {
		if h, ok := ParseUnified(diff); ok {
			p := Patch{Hunks: h}
			p.Apply([]byte(content), true)
			p.Apply([]byte(content), false)
		}
	})
}

// Whatever survives, replay must only ever produce states that existed.
func TestReplayNeverInventsStates(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for round := range 3000 {
		states := []string{randomFile(r, 3)}
		var patches []Patch
		for i := 1; i < 6; i++ {
			lines := Lines([]byte(states[i-1]))
			at0 := r.Intn(len(lines) + 1)
			next := append(append(append([]string{}, lines[:at0]...), strings.Repeat("n", i)), lines[at0:]...)
			if len(lines) > 1 && r.Intn(2) == 0 {
				next = append(lines[:0:0], lines[1:]...)
			}
			s := strings.Join(next, "\n") + "\n"
			states = append(states, s)
			h, ok := ParseUnified(Unified([]byte(states[i-1]), []byte(s), "", ""))
			if ok {
				patches = append(patches, Patch{Time: at(i * 10), Hunks: h})
			}
		}
		existed := map[string]bool{}
		for _, s := range states {
			existed[s] = true
		}
		k := r.Intn(len(states))
		if len(patches) > 2 {
			drop := r.Intn(len(patches)) // one edit is unreadable: keep it, but make it useless
			patches[drop].Hunks = []Hunk{{OldStart: 1, NewStart: 1, Lines: []string{"-never there", "+x"}}}
		}
		out, _ := Replay(context.Background(), []Version{{Time: at(k*10 + 5), Content: []byte(states[k])}}, patches)
		for _, v := range out {
			if !existed[string(v.Content)] {
				t.Fatalf("round %d: invented %q\nstates %q", round, v.Content, states)
			}
		}
	}
}
