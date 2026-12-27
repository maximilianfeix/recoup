package source

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/maximilianfeix/recoup/internal/core"
)

// Codex reads the session logs of the Codex CLI and app.
type Codex struct{ Env Env }

type codexLine struct {
	Timestamp time.Time `json:"timestamp"`
	Payload   struct {
		Type    string                 `json:"type"`
		Cwd     string                 `json:"cwd"`
		Success *bool                  `json:"success"`
		Changes map[string]codexChange `json:"changes"`
		Item    struct {
			Type    string                 `json:"type"`
			Status  string                 `json:"status"`
			Changes map[string]codexChange `json:"changes"`
		} `json:"item"`
	} `json:"payload"`
}

type codexChange struct {
	Type     string  `json:"type"`
	Content  *string `json:"content"`
	Diff     string  `json:"unified_diff"`
	MovePath *string `json:"move_path"`
}

// Scan implements Source.
func (s Codex) Scan(ctx context.Context, c *core.Collector) core.Report {
	rep := core.Report{Source: "Codex"}
	dir := s.Env.Getenv("CODEX_HOME")
	if dir == "" {
		dir = filepath.Join(s.Env.Home, ".codex")
	}
	var logs []string
	for _, d := range []string{"sessions", "archived_sessions"} {
		if p := filepath.Join(dir, d); exists(p) {
			rep.Found = true
			logs = append(logs, logFiles(p, ".jsonl", ".jsonl.zst")...)
		}
	}
	if !rep.Found {
		return rep
	}
	rep.Looked = fmt.Sprintf("%d session logs", len(logs))
	var odd, broken atomic.Int64
	var old oldest
	each(ctx, logs, func(p string) {
		n, err := codexLog(ctx, c, p, &old)
		odd.Add(int64(n))
		if err != nil {
			broken.Add(1)
		}
	})
	rep.Oldest = old.t
	if n := odd.Load(); n > 0 {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("%d file changes are in a format recoup does not know", n))
	}
	if n := broken.Load(); n > 0 {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("%d logs could not be read to the end", n))
	}
	return rep
}

func codexLog(ctx context.Context, c *core.Collector, p string, old *oldest) (odd int, err error) {
	f, err := os.Open(p)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(p, ".zst") {
		z, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(256<<20))
		if err != nil {
			return 0, err
		}
		defer z.Close()
		r = z
	}
	cwd := ""
	first := true
	err = eachLine(ctx, r, func(line []byte) {
		changes := bytes.Contains(line, []byte(`"changes"`)) &&
			(bytes.Contains(line, []byte(`"FileChange"`)) || bytes.Contains(line, []byte(`"patch_apply_end"`)))
		if !first && !changes && !bytes.Contains(line, []byte(`"cwd"`)) {
			return
		}
		var l codexLine
		if json.Unmarshal(line, &l) != nil {
			if changes {
				odd++
			}
			return
		}
		if first && !l.Timestamp.IsZero() {
			old.see(l.Timestamp)
			first = false
		}
		if l.Payload.Cwd != "" {
			cwd = l.Payload.Cwd
		}
		set := l.Payload.Changes
		switch l.Payload.Type {
		case "patch_apply_end":
			// Codex logs refused patches too. They never reached the disk.
			if l.Payload.Success == nil || !*l.Payload.Success {
				return
			}
		case "item_completed":
			if l.Payload.Item.Type != "FileChange" || l.Payload.Item.Status != "completed" {
				return
			}
			set = l.Payload.Item.Changes
		default:
			return
		}
		for path, ch := range set {
			abs := func(p string) string {
				if !filepath.IsAbs(core.CleanPath(p)) && cwd != "" {
					return filepath.Join(cwd, p)
				}
				return p
			}
			path = abs(path)
			if ch.MovePath != nil && *ch.MovePath != "" {
				*ch.MovePath = abs(*ch.MovePath)
			}
			if !codexFile(c, path, ch, l.Timestamp) {
				odd++
			}
		}
	})
	return odd, err
}

func codexFile(c *core.Collector, path string, ch codexChange, t time.Time) bool {
	v := core.Version{Path: path, Time: t, Source: "Codex"}
	switch ch.Type {
	case "add":
		if ch.Content == nil {
			return false
		}
		v.Detail, v.Content = "written by the agent", []byte(*ch.Content)
		c.AddVersion(v)
	case "delete":
		if ch.Content == nil {
			return false
		}
		v.Time, v.Detail, v.Content = t.Add(-time.Millisecond), "deleted by the agent", []byte(*ch.Content)
		c.AddVersion(v)
	case "update":
		p := core.Patch{Path: path, Time: t, Source: "Codex"}
		if ch.MovePath != nil {
			p.MoveTo = *ch.MovePath
		}
		var ok bool
		if p.Hunks, ok = core.ParseUnified(ch.Diff); !ok && (ch.Diff != "" || p.MoveTo == "") {
			return false
		}
		c.AddPatch(p)
	default:
		return false
	}
	return true
}
