package source

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/maximilianfeix/recoup/internal/core"
)

// VSCode reads the local history and the unsaved buffers of VS Code and the
// editors built on it.
type VSCode struct{ Env Env }

type editor struct{ name, dir string }

func (s VSCode) editors() []editor {
	var base string
	switch s.Env.GOOS {
	case "windows":
		if base = s.Env.Getenv("APPDATA"); base == "" {
			base = filepath.Join(s.Env.Home, "AppData", "Roaming")
		}
	case "darwin":
		base = filepath.Join(s.Env.Home, "Library", "Application Support")
	default:
		if base = s.Env.Getenv("XDG_CONFIG_HOME"); base == "" {
			base = filepath.Join(s.Env.Home, ".config")
		}
	}
	var out []editor
	for _, e := range [][2]string{
		{"VS Code", "Code"}, {"VS Code Insiders", "Code - Insiders"}, {"VSCodium", "VSCodium"}, {"Code - OSS", "Code - OSS"},
		{"Cursor", "Cursor"}, {"Windsurf", "Windsurf"}, {"Antigravity", "Antigravity"}, {"Kiro", "Kiro"}, {"Trae", "Trae"}, {"Positron", "Positron"},
	} {
		out = append(out, editor{e[0], filepath.Join(base, e[1])})
	}
	home := func(parts ...string) string { return filepath.Join(append([]string{s.Env.Home}, parts...)...) }
	return append(out,
		editor{"VS Code", home(".var", "app", "com.visualstudio.code", "config", "Code")},
		editor{"VS Code Server", home(".vscode-server", "data")},
		editor{"VS Code Server", home(".vscode-server-insiders", "data")},
		editor{"Cursor Server", home(".cursor-server", "data")},
		editor{"Windsurf Server", home(".windsurf-server", "data")},
		editor{"code-server", home(".local", "share", "code-server")},
	)
}

// Scan implements Source.
func (s VSCode) Scan(ctx context.Context, c *core.Collector) core.Report {
	rep := core.Report{Source: "VS Code family"}
	var files, odd atomic.Int64
	var old oldest
	for _, e := range s.editors() {
		if !exists(e.dir) {
			continue
		}
		rep.Found = true
		index, _ := filepath.Glob(filepath.Join(globQuote(e.dir), "User", "History", "*", "entries.json"))
		each(ctx, index, func(p string) {
			files.Add(1)
			if !historyFolder(c, e.name, p, &old) {
				odd.Add(1)
			}
		})
		buffers, _ := filepath.Glob(filepath.Join(globQuote(e.dir), "Backups", "*", "*", "*"))
		each(ctx, buffers, func(p string) { unsaved(c, e.name, p) })
	}
	rep.Looked = fmt.Sprintf("%d file histories", files.Load())
	rep.Oldest = old.t
	if n := odd.Load(); n > 0 {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("%d histories are in a format recoup does not know", n))
	}
	return rep
}

func historyFolder(c *core.Collector, name, index string, old *oldest) bool {
	b, err := os.ReadFile(index)
	if err != nil {
		return false
	}
	var h struct {
		Version  int    `json:"version"`
		Resource string `json:"resource"`
		Entries  []struct {
			ID        string `json:"id"`
			Timestamp int64  `json:"timestamp"`
		} `json:"entries"`
	}
	if json.Unmarshal(b, &h) != nil || h.Version != 1 || h.Resource == "" {
		return false
	}
	path, ok := uriPath(h.Resource)
	if ok {
		_, ok = c.Scope.Match(path)
	}
	for _, e := range h.Entries {
		t := time.UnixMilli(e.Timestamp)
		old.see(t)
		if !ok || !filepath.IsLocal(e.ID) {
			continue
		}
		p := filepath.Join(filepath.Dir(index), e.ID)
		if content, ok := readFile(p); ok {
			c.AddVersion(core.Version{Path: path, Time: t, Source: name, Detail: "local history", Content: content})
		}
	}
	return true
}

// unsaved reads a buffer that was open with changes when the editor stopped.
// The first line holds the file's address, the rest is its text.
func unsaved(c *core.Collector, name, p string) {
	b, ok := readFile(p)
	if !ok {
		return
	}
	head, content, ok := bytes.Cut(b, []byte("\n"))
	if !ok {
		return
	}
	uri, _, _ := bytes.Cut(head, []byte(" "))
	path, ok := uriPath(string(uri))
	if !ok {
		return
	}
	st, err := os.Stat(p)
	if err != nil {
		return
	}
	c.AddVersion(core.Version{Path: path, Time: st.ModTime(), Source: name, Detail: "unsaved buffer", Content: content})
}

// uriPath returns the path of a file URI, or of a file opened over a remote
// connection, which has the same path on the machine it belongs to.
func uriPath(uri string) (string, bool) {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" && u.Scheme != "vscode-remote" || u.Path == "" {
		return "", false
	}
	if u.Scheme == "file" && u.Host != "" {
		return `\\` + u.Host + filepath.FromSlash(u.Path), true
	}
	return u.Path, true
}

// readFile reads a regular file that is not too large to handle.
func readFile(p string) ([]byte, bool) {
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() > core.MaxFile {
		return nil, false
	}
	b, err := os.ReadFile(p)
	return b, err == nil
}

// globQuote escapes a directory name for filepath.Glob. Windows has no escape
// character there, but its names cannot contain * or ? either.
func globQuote(p string) string {
	if filepath.Separator == '\\' {
		return p
	}
	var out []byte
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '*', '?', '[', '\\':
			out = append(out, '\\')
		}
		out = append(out, p[i])
	}
	return string(out)
}
