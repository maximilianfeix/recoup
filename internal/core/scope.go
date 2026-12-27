// Package core holds the parts of recoup that do not depend on where a
// version was found: paths, versions, patches and how they fit together.
package core

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Scope is the file or directory the user asked about. It may no longer exist.
type Scope struct {
	Root    string   // absolute path as the user would write it
	aliases []string // the same place under other names, for example behind a symlink
}

// NewScope resolves path against the working directory.
func NewScope(path string) (Scope, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return Scope{}, err
	}
	s := Scope{Root: abs, aliases: []string{abs}}
	// The path itself may be gone, so resolve the part that still exists.
	base := s.Existing()
	if real, err := filepath.EvalSymlinks(base); err == nil && real != base {
		rest, _ := filepath.Rel(base, abs)
		s.aliases = append(s.aliases, filepath.Join(real, rest))
	}
	return s, nil
}

// Existing returns the closest directory at or above Root that exists.
func (s Scope) Existing() string {
	dir := s.Root
	for {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			return dir
		}
		up := filepath.Dir(dir)
		if up == dir {
			return dir
		}
		dir = up
	}
}

// Match reports whether p is inside the scope and returns it relative to
// Root's own spelling, so that every source agrees on one name per file.
func (s Scope) Match(p string) (string, bool) {
	p = CleanPath(p)
	if !filepath.IsAbs(p) {
		return "", false
	}
	for _, a := range s.aliases {
		if Key(p) == Key(a) {
			return s.Root, true
		}
		prefix := a
		if !os.IsPathSeparator(prefix[len(prefix)-1]) {
			prefix += string(filepath.Separator)
		}
		if len(p) > len(prefix) && Key(p[:len(prefix)]) == Key(prefix) {
			return filepath.Join(s.Root, p[len(prefix):]), true
		}
	}
	return "", false
}

// CleanPath turns the spellings found in logs into a native path.
func CleanPath(p string) string {
	if runtime.GOOS == "windows" {
		p = strings.TrimPrefix(p, `\\?\`)
		p = filepath.FromSlash(p)
		// VS Code writes /c:/dir for file:///c%3A/dir.
		if len(p) > 3 && p[0] == '\\' && p[2] == ':' {
			p = p[1:]
		}
	}
	return filepath.Clean(p)
}

// Key is the form of a path used for comparison.
func Key(p string) string {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(p)
	}
	return p
}
