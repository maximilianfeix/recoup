package source

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/maximilianfeix/recoup/internal/core"
)

// Claude reads Claude Code's session logs and the backups it makes before it
// edits a file.
type Claude struct{ Env Env }

type claudeLine struct {
	Type      string          `json:"type"`
	Timestamp time.Time       `json:"timestamp"`
	Result    json.RawMessage `json:"toolUseResult"`
	Snapshot  struct {
		Files map[string]claudeBackup `json:"trackedFileBackups"`
	} `json:"snapshot"`
	TrackingPath string       `json:"trackingPath"`
	Backup       claudeBackup `json:"backup"`
}

type claudeBackup struct {
	Name      *string   `json:"backupFileName"`
	Time      time.Time `json:"backupTime"`
	ParentDir string    `json:"realParentDir"`
}

type claudeResult struct {
	Type         string  `json:"type"`
	FilePath     string  `json:"filePath"`
	Content      *string `json:"content"`
	Original     *string `json:"originalFile"`
	Old          string  `json:"oldString"`
	New          string  `json:"newString"`
	ReplaceAll   bool    `json:"replaceAll"`
	UserModified bool    `json:"userModified"`
	Patch        []struct {
		OldStart int      `json:"oldStart"`
		NewStart int      `json:"newStart"`
		Lines    []string `json:"lines"`
	} `json:"structuredPatch"`
	File *struct {
		FilePath string `json:"filePath"`
		Content  string `json:"content"`
		Start    int    `json:"startLine"`
		Lines    int    `json:"numLines"`
		Total    int    `json:"totalLines"`
	} `json:"file"`
}

// Scan implements Source.
func (s Claude) Scan(ctx context.Context, c *core.Collector) core.Report {
	rep := core.Report{Source: "Claude Code"}
	dir := s.Env.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		dir = filepath.Join(s.Env.Home, ".claude")
	}
	if !exists(filepath.Join(dir, "projects")) {
		return rep
	}
	rep.Found = true
	logs := logFiles(filepath.Join(dir, "projects"), ".jsonl")
	rep.Looked = fmt.Sprintf("%d session logs", len(logs))
	var odd, broken atomic.Int64
	var old oldest
	each(ctx, logs, func(p string) {
		f, err := os.Open(p)
		if err != nil {
			broken.Add(1)
			return
		}
		defer f.Close()
		first := true
		backups := filepath.Join(dir, "file-history", strings.TrimSuffix(filepath.Base(p), ".jsonl"))
		err = eachLine(ctx, f, func(line []byte) {
			result := bytes.Contains(line, []byte(`"toolUseResult"`)) && bytes.Contains(line, []byte(`"filePath"`))
			backup := bytes.Contains(line, []byte(`"backupFileName"`))
			if !first && !result && !backup {
				return
			}
			var l claudeLine
			if json.Unmarshal(line, &l) != nil {
				if result || backup {
					odd.Add(1)
				}
				return
			}
			if !l.Timestamp.IsZero() {
				old.see(l.Timestamp)
				first = false
			}
			if result && !claudeResultLine(c, l) {
				odd.Add(1)
			}
			if backup {
				for path, b := range l.Snapshot.Files {
					claudeBackupFile(c, backups, path, b)
				}
				claudeBackupFile(c, backups, l.TrackingPath, l.Backup)
			}
		})
		if err != nil {
			broken.Add(1)
		}
	})
	rep.Oldest = old.t
	if n := odd.Load(); n > 0 {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("%d log entries are in a format recoup does not know", n))
	}
	if n := broken.Load(); n > 0 {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("%d logs could not be read to the end", n))
	}
	return rep
}

func claudeBackupFile(c *core.Collector, dir, path string, b claudeBackup) {
	if b.Name == nil || path == "" || !filepath.IsLocal(*b.Name) {
		return // no name means the file did not exist yet
	}
	if !filepath.IsAbs(path) {
		if b.ParentDir == "" {
			return
		}
		path = filepath.Join(b.ParentDir, filepath.Base(path))
	}
	if _, ok := c.Scope.Match(path); !ok {
		return
	}
	if content, ok := readFile(filepath.Join(dir, *b.Name)); ok {
		c.AddVersion(core.Version{Path: path, Time: b.Time, Source: "Claude Code", Detail: "backup before an edit", Content: content})
	}
}

// claudeResultLine reads what a finished read, write or edit left in the log.
// It returns false if the entry should have held a file but does not look like
// any known form.
func claudeResultLine(c *core.Collector, l claudeLine) bool {
	raw := bytes.TrimSpace(l.Result)
	if len(raw) == 0 || raw[0] != '{' {
		return true // failed calls log a plain message
	}
	var r claudeResult
	if json.Unmarshal(raw, &r) != nil {
		return !bytes.Contains(raw, []byte(`"filePath"`))
	}
	const src = "Claude Code"
	if r.File != nil {
		// Only a complete read is a version. Images and PDFs carry no text.
		if r.Type == "text" && r.File.Start <= 1 && r.File.Total > 0 && r.File.Lines == r.File.Total {
			c.AddVersion(core.Version{Path: r.File.FilePath, Time: l.Timestamp, Source: src, Detail: "read by the agent", Content: []byte(r.File.Content)})
		}
		return true
	}
	if r.FilePath == "" {
		return true
	}
	before := l.Timestamp.Add(-time.Millisecond)
	if r.Original != nil {
		c.AddVersion(core.Version{Path: r.FilePath, Time: before, Source: src, Detail: "before an edit", Content: []byte(*r.Original)})
	}
	p := core.Patch{Path: r.FilePath, Time: l.Timestamp, Source: src, Old: r.Old, New: r.New, ReplaceAll: r.ReplaceAll}
	for _, h := range r.Patch {
		p.Hunks = append(p.Hunks, core.Hunk{OldStart: h.OldStart, NewStart: h.NewStart, Lines: h.Lines})
	}
	hasPatch := len(p.Hunks) > 0 || p.Old != "" || p.New != ""
	switch {
	case r.Content != nil: // a whole file was written
		c.AddVersion(core.Version{Path: r.FilePath, Time: l.Timestamp, Source: src, Detail: "written by the agent", Content: []byte(*r.Content)})
		if hasPatch && r.Original == nil {
			c.AddPatch(p) // applied backwards it gives the file that was replaced
		}
	case hasPatch:
		c.AddPatch(p)
	default:
		return r.Type != "create" && r.Type != "update"
	}
	return true
}
