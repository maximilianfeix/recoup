package source

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/maximilianfeix/recoup/internal/core"
)

// Nearby looks inside the project itself: source maps, which contain the
// source they were built from, and copies such as "app.py~" or "app.py.orig".
type Nearby struct{ Env Env }

const (
	maxWalk = 200_000
	maxMap  = 64 << 20
)

// Scan implements Source.
func (s Nearby) Scan(ctx context.Context, c *core.Collector) core.Report {
	rep := core.Report{Source: "Project files"}
	root, ok := s.project(c.Scope.Existing())
	if !ok {
		return rep
	}
	rep.Found = true
	seen, maps := 0, 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", ".git", ".venv", "venv", "target":
				return filepath.SkipDir
			}
			return nil
		}
		if seen++; seen > maxWalk {
			return filepath.SkipAll
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if strings.HasSuffix(p, ".map") {
			maps++
			sourceMap(c, root, p)
			return nil
		}
		if from, ok := copyOf(p); ok {
			if _, in := c.Scope.Match(from); in {
				if b, ok := readFile(p); ok {
					c.AddVersion(core.Version{Path: from, Time: modTime(p), Source: "Project files", Detail: filepath.Base(p), Content: b, Planted: true})
				}
			}
		}
		return nil
	})
	if err != nil || seen > maxWalk {
		rep.Warnings = append(rep.Warnings, "the project is large, not every folder was searched")
	}
	rep.Looked = fmt.Sprintf("%d files, %d source maps", min(seen, maxWalk), maps)
	return rep
}

// project finds the folder to search: the closest one with a sign of being a
// project root. The home folder and a drive are never searched as a whole.
func (s Nearby) project(dir string) (string, bool) {
	for d := dir; !tooWide(s.Env.Home, d); d = filepath.Dir(d) {
		if marked(d) {
			return d, true
		}
	}
	return dir, !tooWide(s.Env.Home, dir)
}

// Outermost returns the highest folder at or above dir that looks like a
// project, or dir. A project can contain links to other projects, so the
// closest one is not enough to tell where a project ends.
func Outermost(home, dir string) string {
	top := dir
	for d := dir; !tooWide(home, d); d = filepath.Dir(d) {
		if marked(d) {
			top = d
		}
	}
	return top
}

func tooWide(home, d string) bool {
	return filepath.Dir(d) == d || core.Key(d) == core.Key(filepath.Clean(home))
}

func marked(d string) bool {
	for _, mark := range []string{".git", "package.json", "go.mod", "Cargo.toml", "pyproject.toml", "composer.json"} {
		if exists(filepath.Join(d, mark)) {
			return true
		}
	}
	return false
}

func modTime(p string) time.Time {
	st, err := os.Stat(p)
	if err != nil {
		return time.Time{}
	}
	return st.ModTime()
}

// ownBackup matches what restore --overwrite leaves behind.
var ownBackup = regexp.MustCompile(`^(.+)\.before-recoup(-\d+)?$`)

// copyOf returns the file that p is a backup of, judging by its name.
func copyOf(p string) (string, bool) {
	dir, base := filepath.Split(p)
	if m := ownBackup.FindStringSubmatch(base); m != nil {
		return dir + m[1], true
	}
	for _, suffix := range []string{"~", ".orig", ".bak"} {
		if name, ok := strings.CutSuffix(base, suffix); ok && name != "" {
			return dir + name, true
		}
	}
	if len(base) > 2 && base[0] == '#' && base[len(base)-1] == '#' {
		return dir + base[1:len(base)-1], true
	}
	return "", false
}

func sourceMap(c *core.Collector, root, p string) {
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxMap {
		return
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return
	}
	type plain struct {
		SourceRoot string    `json:"sourceRoot"`
		Sources    []string  `json:"sources"`
		Contents   []*string `json:"sourcesContent"`
	}
	var m struct {
		plain
		Sections []struct {
			Map plain `json:"map"`
		} `json:"sections"`
	}
	if json.Unmarshal(b, &m) != nil {
		return
	}
	all := []plain{m.plain}
	for _, s := range m.Sections {
		all = append(all, s.Map)
	}
	rel, err := filepath.Rel(root, p)
	if err != nil {
		rel = filepath.Base(p)
	}
	for _, m := range all {
		for i, src := range m.Sources {
			if i >= len(m.Contents) || m.Contents[i] == nil || strings.Contains(src, "node_modules") {
				continue
			}
			from, ok := mapSource(root, filepath.Dir(p), m.SourceRoot, src)
			if !ok {
				continue
			}
			// A loader may have changed the text before the bundler saw it, so
			// this is not called exact.
			c.AddVersion(core.Version{
				Path: from, Time: st.ModTime(), Source: "Source map", Detail: filepath.ToSlash(rel),
				Confidence: core.Rebuilt, Content: []byte(*m.Contents[i]), Planted: true,
			})
		}
	}
}

// mapSource turns a "sources" entry into an absolute path. Bundlers write
// either a path relative to the map or an address such as
// webpack://name/./src/app.ts, which is relative to the project.
func mapSource(root, dir, sourceRoot, src string) (string, bool) {
	if i := strings.Index(src, "://"); i > 0 {
		if strings.HasPrefix(src, "file://") {
			p, _, ok := uriPath(src)
			return p, ok
		}
		_, rest, ok := strings.Cut(src[i+3:], "/")
		if !ok {
			return "", false
		}
		rest, _, _ = strings.Cut(rest, "?")
		rest = strings.TrimPrefix(rest, "[project]/") // Turbopack
		rel := filepath.FromSlash(strings.TrimPrefix(rest, "./"))
		return filepath.Join(root, rel), filepath.IsLocal(rel)
	}
	if u, err := url.PathUnescape(src); err == nil {
		src = u
	}
	src = filepath.FromSlash(src)
	if filepath.IsAbs(src) {
		return src, true
	}
	return filepath.Join(dir, filepath.FromSlash(sourceRoot), src), true
}
