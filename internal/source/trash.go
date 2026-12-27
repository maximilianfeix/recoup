package source

import (
	"context"
	"encoding/binary"
	"fmt"
	"io/fs"
	"net/url"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/maximilianfeix/recoup/internal/core"
)

// Trash reads the Windows recycle bin and the freedesktop trash. The macOS
// trash does not record where a file came from, so it is not covered.
type Trash struct{ Env Env }

type trashed struct {
	from string // original path
	item string // where the file or folder is now
	time time.Time
}

// Scan implements Source.
func (s Trash) Scan(_ context.Context, c *core.Collector) core.Report {
	rep := core.Report{Source: "Trash"}
	var items []trashed
	switch s.Env.GOOS {
	case "windows":
		vol := filepath.VolumeName(c.Scope.Root)
		bins, _ := filepath.Glob(filepath.Join(vol+`\`, "$Recycle.Bin", "S-*"))
		for _, bin := range bins {
			infos, err := filepath.Glob(filepath.Join(bin, "$I*"))
			if err != nil {
				continue
			}
			rep.Found = true
			for _, p := range infos {
				if b, ok := readFile(p); ok {
					if t, ok := recycleInfo(b); ok {
						t.item = filepath.Join(bin, "$R"+strings.TrimPrefix(filepath.Base(p), "$I"))
						items = append(items, t)
					}
				}
			}
		}
	case "darwin":
		return rep
	default:
		data := s.Env.Getenv("XDG_DATA_HOME")
		if data == "" {
			data = filepath.Join(s.Env.Home, ".local", "share")
		}
		dir := filepath.Join(data, "Trash")
		rep.Found = exists(dir)
		infos, _ := filepath.Glob(filepath.Join(globQuote(dir), "info", "*.trashinfo"))
		for _, p := range infos {
			if b, ok := readFile(p); ok {
				if t, ok := trashInfo(string(b)); ok {
					t.item = filepath.Join(dir, "files", strings.TrimSuffix(filepath.Base(p), ".trashinfo"))
					items = append(items, t)
				}
			}
		}
	}
	rep.Looked = fmt.Sprintf("%d items", len(items))
	for _, t := range items {
		addTrashed(c, t)
	}
	return rep
}

func addTrashed(c *core.Collector, t trashed) {
	_ = filepath.WalkDir(t.item, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(t.item, p)
		if err != nil {
			return nil
		}
		from := filepath.Join(t.from, rel)
		if _, ok := c.Scope.Match(from); !ok {
			return nil
		}
		if b, ok := readFile(p); ok {
			c.AddVersion(core.Version{Path: from, Time: t.time, Source: "Trash", Detail: "deleted", Content: b})
		}
		return nil
	})
}

// recycleInfo parses a $I file: a version, the size, the time of deletion and
// the original path in UTF-16.
func recycleInfo(b []byte) (trashed, bool) {
	if len(b) < 28 {
		return trashed{}, false
	}
	var name []byte
	switch binary.LittleEndian.Uint64(b) {
	case 1:
		name = b[24:]
	case 2:
		name = b[28:]
	default:
		return trashed{}, false
	}
	var u []uint16
	for i := 0; i+1 < len(name); i += 2 {
		ch := binary.LittleEndian.Uint16(name[i:])
		if ch == 0 {
			break
		}
		u = append(u, ch)
	}
	// FILETIME counts 100 ns steps since 1601.
	ft := int64(binary.LittleEndian.Uint64(b[16:]))
	return trashed{from: string(utf16.Decode(u)), time: time.Unix(0, (ft-116444736000000000)*100)}, len(u) > 0
}

func trashInfo(s string) (trashed, bool) {
	var t trashed
	for _, l := range strings.Split(s, "\n") {
		if v, ok := strings.CutPrefix(l, "Path="); ok {
			p, err := url.PathUnescape(strings.TrimSpace(v))
			if err != nil {
				return t, false
			}
			t.from = p
		}
		if v, ok := strings.CutPrefix(l, "DeletionDate="); ok {
			t.time, _ = time.ParseInLocation("2006-01-02T15:04:05", strings.TrimSpace(v), time.Local)
		}
	}
	return t, filepath.IsAbs(t.from)
}

// RecycleInfo parses a $I record of the Windows recycle bin.
func RecycleInfo(b []byte) (path string, deleted time.Time, ok bool) {
	t, ok := recycleInfo(b)
	return t.from, t.time, ok
}
