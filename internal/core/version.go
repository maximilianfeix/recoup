package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"sort"
	"sync"
	"time"
	"unicode/utf8"
)

// MaxFile is the largest file recoup looks at. Bigger ones are counted and skipped.
const MaxFile = 20 << 20

// Confidence says how a version's content was obtained.
type Confidence int

const (
	// Exact content was stored whole by some tool.
	Exact Confidence = iota
	// Rebuilt content was assembled, usually by applying logged edits.
	Rebuilt
	// Guess content is whole, but its file name was inferred from similarity.
	Guess
)

func (c Confidence) String() string { return [...]string{"exact", "rebuilt", "guess"}[c] }

// Sighting is one place where a version was found.
type Sighting struct {
	Source string    `json:"source"`
	Detail string    `json:"detail,omitempty"`
	Time   time.Time `json:"time"`
}

// Version is the full content of one file at one moment.
type Version struct {
	Path       string
	Time       time.Time // zero if unknown
	Source     string
	Detail     string
	Confidence Confidence
	Content    []byte
	// Planted is set for content that comes from the project folder itself.
	// Whoever made the project controls it, so it never wins over other finds.
	Planted bool
	Exec    bool // the file was executable
}

// Blob is content whose file name is unknown.
type Blob struct {
	ID      string
	Time    time.Time
	Content []byte
}

// Report tells the user what one source did, including when it found nothing.
type Report struct {
	Source   string    `json:"source"`
	Found    bool      `json:"present"`          // the source exists on this machine
	Looked   string    `json:"looked,omitempty"` // for example "214 logs"
	Oldest   time.Time `json:"oldest,omitzero"`
	Warnings []string  `json:"warnings,omitempty"`
}

// Collector receives everything the sources find. It is safe for concurrent use.
type Collector struct {
	Scope Scope

	mu       sync.Mutex
	versions []Version
	patches  []Patch
	blobs    []Blob
	tracked  []string
	inHead   map[string]bool
	headTime time.Time
	ignored  func([]string) map[string]bool
	tooBig   int
	bytes    int
	full     bool
	contents map[[32]byte][]byte
}

// maxBytes bounds how much content one scan keeps in memory.
const maxBytes = 1 << 30

// intern stores equal content once. The caller holds the lock.
func (c *Collector) intern(b []byte) ([]byte, bool) {
	k := sha256.Sum256(b)
	if have, ok := c.contents[k]; ok {
		return have, true
	}
	if c.bytes+len(b) > maxBytes {
		c.full = true
		return nil, false
	}
	c.bytes += len(b)
	c.contents[k] = b
	return b, true
}

// NewCollector returns an empty collector for scope.
func NewCollector(scope Scope) *Collector {
	return &Collector{Scope: scope, inHead: map[string]bool{}, contents: map[[32]byte][]byte{}}
}

// AddVersion records v if its path is in scope.
func (c *Collector) AddVersion(v Version) {
	p, ok := c.Scope.Match(v.Path)
	if !ok || Forbidden(p) {
		return
	}
	v.Path = p
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(v.Content) > MaxFile {
		c.tooBig++
		return
	}
	if v.Content, ok = c.intern(v.Content); !ok {
		return
	}
	c.versions = append(c.versions, v)
}

// AddPatch records an edit that has no full content of its own.
func (c *Collector) AddPatch(p Patch) {
	path, ok := c.Scope.Match(p.Path)
	if ok {
		p.Path = path
	}
	if p.MoveTo != "" {
		if to, in := c.Scope.Match(p.MoveTo); in {
			p.MoveTo, ok = to, true
		}
	}
	if !ok || Forbidden(p.Path) || Forbidden(p.MoveTo) {
		return
	}
	c.mu.Lock()
	c.patches = append(c.patches, p)
	c.mu.Unlock()
}

// AddBlob records nameless content.
func (c *Collector) AddBlob(b Blob) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var ok bool
	if b.Content, ok = c.intern(b.Content); ok {
		c.blobs = append(c.blobs, b)
	}
}

// TooBig counts a version that was left out because of its size.
func (c *Collector) TooBig() {
	c.mu.Lock()
	c.tooBig++
	c.mu.Unlock()
}

// SetRepo records what the last commit contains. tracked may name files
// outside the scope: they compete for nameless blobs. ignored returns which of
// some paths git ignores, or nil if it cannot tell.
func (c *Collector) SetRepo(tracked []string, inHead map[string]bool, headTime time.Time, ignored func([]string) map[string]bool) {
	c.mu.Lock()
	c.tracked, c.inHead, c.headTime, c.ignored = tracked, inHead, headTime, ignored
	c.mu.Unlock()
}

// Entry is one distinct content in a file's history.
type Entry struct {
	N          int
	Time       time.Time
	Content    []byte
	Confidence Confidence
	Sightings  []Sighting
	OnDisk     bool // identical to the file as it is now
	Planted    bool // only found inside the project folder, see Version.Planted
	Exec       bool
}

// SHA returns the content's SHA-256 in hex.
func (e Entry) SHA() string {
	h := sha256.Sum256(e.Content)
	return hex.EncodeToString(h[:])
}

// History is everything known about one file, newest entry first.
type History struct {
	Path    string
	Exists  bool
	Entries []Entry
	// Settled is set for a missing file that was probably removed on purpose:
	// it was last seen before the last commit, which does not contain it, or an
	// agent renamed it.
	Settled bool
}

// Other reports whether any version differs from the file on disk.
func (h History) Other() bool {
	for _, e := range h.Entries {
		if !e.OnDisk {
			return true
		}
	}
	return false
}

// Best returns the entry that a plain restore should use. Guesses are never
// chosen, an empty file or a copy from the project folder only if nothing
// else survived.
func (h History) Best() *Entry {
	var planted, empty *Entry
	for i := range h.Entries {
		e := &h.Entries[i]
		if e.Confidence == Guess || e.OnDisk {
			continue
		}
		switch {
		case len(bytes.TrimSpace(e.Content)) == 0:
			if empty == nil {
				empty = e
			}
		case !e.Planted:
			return e
		case planted == nil:
			planted = e
		}
	}
	if planted != nil {
		return planted
	}
	return empty
}

// Result is the outcome of a scan.
type Result struct {
	Histories []History
	Unnamed   []Blob // blobs that resembled no known file
	TooBig    int
	Unapplied int  // logged edits with no version to apply them to
	Full      bool // the memory limit was reached and some versions are missing
}

// Build merges everything collected. Versions after before are ignored
// unless before is zero.
func (c *Collector) Build(ctx context.Context, before time.Time) Result {
	c.mu.Lock()
	defer c.mu.Unlock()
	res := Result{TooBig: c.tooBig, Full: c.full}

	byPath := map[string][]Version{}
	name := map[string]string{}
	for _, v := range c.versions {
		k := Key(v.Path)
		if name[k] == "" {
			name[k] = v.Path
		}
		byPath[k] = append(byPath[k], v)
	}
	// A rename joins the history of two files, so their edits belong together.
	group := map[string]string{}
	var find func(string) string
	find = func(k string) string {
		if up, ok := group[k]; ok && up != k {
			return find(up)
		}
		return k
	}
	see := func(p string) string {
		k := Key(p)
		if name[k] == "" {
			name[k] = p
		}
		return k
	}
	moved := map[string]time.Time{}
	for _, p := range c.patches {
		k := see(p.Path)
		if p.MoveTo != "" {
			if a, b := find(k), find(see(p.MoveTo)); a != b {
				group[a] = b
			}
			if p.Time.After(moved[k]) {
				moved[k] = p.Time
			}
		}
	}
	disk := map[string][]byte{}
	exists := map[string]bool{}
	for k, p := range name {
		disk[k], exists[k] = readDisk(p)
	}
	patches := map[string][]Patch{}
	for _, p := range c.patches {
		g := find(Key(p.Path))
		patches[g] = append(patches[g], p)
	}
	known := map[string][]Version{}
	for k := range name {
		g := find(k)
		if patches[g] == nil {
			continue
		}
		known[g] = append(known[g], byPath[k]...)
		if exists[k] && disk[k] != nil {
			if st, err := os.Stat(name[k]); err == nil {
				known[g] = append(known[g], Version{Time: st.ModTime(), Content: disk[k]})
			}
		}
	}
	for g, ps := range patches {
		rebuilt, left := Replay(ctx, known[g], ps)
		for _, v := range rebuilt {
			byPath[Key(v.Path)] = append(byPath[Key(v.Path)], v)
		}
		res.Unapplied += left
	}
	named, unnamed := c.nameBlobs(ctx, byPath, name, disk)
	for k, vs := range named {
		byPath[k] = append(byPath[k], vs...)
	}
	res.Unnamed = unnamed

	var doubtful []string
	for k, vs := range byPath {
		if _, ok := c.Scope.Match(name[k]); !ok {
			continue // only seen because something was renamed or compared
		}
		h := History{Path: name[k], Exists: exists[k]}
		h.Entries = merge(vs, disk[k], exists[k], before)
		if len(h.Entries) == 0 {
			continue
		}
		if !h.Exists {
			last := h.Entries[0].Time
			if t, ok := moved[k]; ok && !last.After(t) {
				h.Settled = true
			} else if !c.headTime.IsZero() && !c.inHead[k] && last.Before(c.headTime) {
				doubtful = append(doubtful, h.Path)
			}
		}
		res.Histories = append(res.Histories, h)
	}
	if len(doubtful) > 0 && c.ignored != nil {
		// An ignored file is in no commit, so its absence there means nothing.
		if ignored := c.ignored(doubtful); ignored != nil {
			settled := map[string]bool{}
			for _, p := range doubtful {
				settled[p] = !ignored[p]
			}
			for i := range res.Histories {
				h := &res.Histories[i]
				h.Settled = h.Settled || settled[h.Path]
			}
		}
	}
	sort.Slice(res.Histories, func(i, j int) bool {
		a, b := res.Histories[i], res.Histories[j]
		if !a.Entries[0].Time.Equal(b.Entries[0].Time) {
			return a.Entries[0].Time.After(b.Entries[0].Time)
		}
		return a.Path < b.Path
	})
	return res
}

func readDisk(p string) ([]byte, bool) {
	if _, err := os.Stat(p); err != nil {
		return nil, false
	}
	b, _ := ReadFile(p)
	return b, true
}

// ReadFile reads a regular file of at most MaxFile bytes. Devices and pipes
// are refused, because a project can contain a link to one that never ends.
func ReadFile(p string) ([]byte, bool) {
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() > MaxFile {
		return nil, false
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxFile+1))
	if err != nil || len(b) > MaxFile {
		return nil, false
	}
	return b, true
}

// textKey identifies content while ignoring differences that logs introduce:
// line endings and a missing newline at the end.
func textKey(b []byte) [32]byte {
	if IsText(b) {
		b = bytes.TrimSuffix(bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")), []byte("\n"))
	}
	return sha256.Sum256(b)
}

func merge(vs []Version, disk []byte, exists bool, before time.Time) []Entry {
	type group struct {
		Entry
		bestTime time.Time
	}
	groups := map[[32]byte]*group{}
	for _, v := range vs {
		if !before.IsZero() && (v.Time.IsZero() || v.Time.After(before)) {
			continue
		}
		k := textKey(v.Content)
		g := groups[k]
		if g == nil {
			g = &group{Entry: Entry{Confidence: v.Confidence, Content: v.Content, Planted: true}, bestTime: v.Time}
			groups[k] = g
		} else if v.Confidence < g.Confidence || v.Confidence == g.Confidence && bytes.Contains(v.Content, []byte("\r\n")) {
			// Prefer the copy closest to the original bytes.
			g.Confidence, g.Content = v.Confidence, v.Content
		}
		if v.Time.After(g.Time) {
			g.Time = v.Time
		}
		g.Planted = g.Planted && v.Planted
		g.Exec = g.Exec || v.Exec
		g.Sightings = append(g.Sightings, Sighting{v.Source, v.Detail, v.Time})
	}
	var out []Entry
	dk := textKey(disk)
	for k, g := range groups {
		g.OnDisk = exists && disk != nil && k == dk
		sort.SliceStable(g.Sightings, func(i, j int) bool {
			a, b := g.Sightings[i], g.Sightings[j]
			if !a.Time.Equal(b.Time) {
				return a.Time.After(b.Time)
			}
			return a.Source < b.Source
		})
		out = append(out, g.Entry)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Time.Equal(out[j].Time) {
			return out[i].Time.After(out[j].Time)
		}
		return out[i].SHA() < out[j].SHA()
	})
	for i := range out {
		out[i].N = i + 1
	}
	return out
}

// IsText reports whether b looks like text.
func IsText(b []byte) bool {
	head := b
	if len(head) > 8000 {
		head = head[:8000]
		for len(head) > 0 && !utf8.RuneStart(head[len(head)-1]) {
			head = head[:len(head)-1]
		}
		if len(head) > 0 {
			head = head[:len(head)-1]
		}
	}
	return !bytes.ContainsRune(head, 0)
}

// Lines splits text into lines without their endings.
func Lines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	parts := bytes.Split(bytes.TrimSuffix(b, []byte("\n")), []byte("\n"))
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = string(bytes.TrimSuffix(p, []byte("\r")))
	}
	return out
}
