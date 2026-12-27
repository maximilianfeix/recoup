package core

import (
	"context"
	"fmt"
	"hash/maphash"
	"strings"
)

// minShare is how much of a nameless blob must be known from one file before
// recoup says it probably was that file.
const minShare = 0.6

// maxShared is how many files may contain a line before it stops being a clue.
const maxShared = 50

var seed = maphash.MakeSeed()

func lineSet(b []byte) map[uint64]bool {
	set := map[uint64]bool{}
	for _, l := range Lines(b) {
		// Brackets and blank lines occur everywhere and say nothing.
		if l = strings.TrimSpace(l); len(l) > 3 {
			set[maphash.String(seed, l)] = true
		}
	}
	return set
}

// nameBlobs assigns nameless blobs to the file whose versions share most of
// their lines. The caller holds the lock.
func (c *Collector) nameBlobs(ctx context.Context, byPath map[string][]Version, name map[string]string, disk map[string][]byte) (map[string][]Version, []Blob) {
	if len(c.blobs) == 0 {
		return nil, nil
	}
	// Files that are unchanged on disk are candidates too.
	for _, p := range c.tracked {
		if ctx.Err() != nil {
			break
		}
		k := Key(p)
		if _, seen := name[k]; !seen {
			if b, ok := readDisk(p); ok && b != nil && len(b) <= 1<<20 && IsText(b) {
				name[k], disk[k] = p, b
			}
		}
	}
	files := map[uint64][]string{}
	exact := map[[32]byte]string{}
	for k := range name {
		union := map[uint64]bool{}
		contents := [][]byte{}
		if disk[k] != nil {
			contents = append(contents, disk[k])
		}
		for _, v := range byPath[k] {
			contents = append(contents, v.Content)
		}
		for _, b := range contents {
			exact[textKey(b)] = k
			if IsText(b) {
				for h := range lineSet(b) {
					union[h] = true
				}
			}
		}
		for h := range union {
			files[h] = append(files[h], k)
		}
	}
	out := map[string][]Version{}
	var rest []Blob
	for _, b := range c.blobs {
		if ctx.Err() != nil {
			rest = append(rest, b)
			continue
		}
		if _, known := exact[textKey(b.Content)]; known {
			continue // the same content is already listed under its real name
		}
		if len(b.Content) == 0 {
			continue
		}
		var set map[uint64]bool
		if IsText(b.Content) {
			set = lineSet(b.Content)
		}
		hits := map[string]int{}
		for h := range set {
			if len(files[h]) <= maxShared {
				for _, k := range files[h] {
					hits[k]++
				}
			}
		}
		best, second, bestKey := 0, 0, ""
		for k, n := range hits {
			switch {
			case n > best:
				best, second, bestKey = n, best, k
			case n > second:
				second = n
			}
		}
		share := 0.0
		if len(set) > 0 {
			share = float64(best) / float64(len(set))
		}
		if len(set) < 3 || share < minShare || best == second {
			rest = append(rest, b)
			continue
		}
		if _, ok := c.Scope.Match(name[bestKey]); !ok {
			continue // it was another file, which nobody asked about
		}
		out[bestKey] = append(out[bestKey], Version{
			Path: name[bestKey], Time: b.Time, Source: "git", Confidence: Guess, Content: b.Content,
			Detail: fmt.Sprintf("nameless object %.8s, %d%% of its lines match", b.ID, int(share*100)),
		})
	}
	return out, rest
}
