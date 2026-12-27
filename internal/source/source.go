// Package source knows the places where tools keep copies of files.
//
// Adding a place means writing one type with a Scan method and listing it in
// All. Scan must only read, and must say in its Report when it meets a format
// it does not understand, so that a gap is never mistaken for "nothing found".
package source

import (
	"bufio"
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/maximilianfeix/recoup/internal/core"
)

// Source is one kind of place that keeps copies of files.
type Source interface {
	Scan(ctx context.Context, c *core.Collector) core.Report
}

// Env is where to look. Tests point it at fixtures.
type Env struct {
	Home   string
	Getenv func(string) string
	GOOS   string
}

// DefaultEnv describes the current user's machine.
func DefaultEnv() (Env, error) {
	home, err := os.UserHomeDir()
	return Env{Home: home, Getenv: os.Getenv, GOOS: runtime.GOOS}, err
}

// All returns every source recoup knows.
func All(env Env) []Source {
	return []Source{VSCode{env}, Claude{env}, Codex{env}, Git{}, Trash{env}, Nearby{env}}
}

// Scan runs all sources at once and returns their reports in a fixed order.
func Scan(ctx context.Context, sources []Source, c *core.Collector) []core.Report {
	reports := make([]core.Report, len(sources))
	var wg sync.WaitGroup
	for i, s := range sources {
		wg.Go(func() { reports[i] = s.Scan(ctx, c) })
	}
	wg.Wait()
	return reports
}

// oldest keeps the earliest time it is given.
type oldest struct {
	mu sync.Mutex
	t  time.Time
}

func (o *oldest) see(t time.Time) {
	if t.IsZero() {
		return
	}
	o.mu.Lock()
	if o.t.IsZero() || t.Before(o.t) {
		o.t = t
	}
	o.mu.Unlock()
}

// logFiles lists the files below root whose name ends in one of the suffixes.
func logFiles(root string, suffixes ...string) []string {
	var out []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil // an unreadable folder must not hide the others
		}
		for _, s := range suffixes {
			if strings.HasSuffix(p, s) {
				out = append(out, p)
				break
			}
		}
		return nil
	})
	return out
}

// each calls fn for every item from a few goroutines.
func each[T any](ctx context.Context, items []T, fn func(T)) {
	ch := make(chan T)
	var wg sync.WaitGroup
	for range min(len(items), runtime.NumCPU(), 8) {
		wg.Go(func() {
			for it := range ch {
				fn(it)
			}
		})
	}
	for _, it := range items {
		if ctx.Err() != nil {
			break
		}
		ch <- it
	}
	close(ch)
	wg.Wait()
}

// maxLine bounds one log line. Lines with pasted images can be very long.
const maxLine = 64 << 20

// eachLine calls fn for every line. The slice is only valid during the call.
func eachLine(ctx context.Context, r io.Reader, fn func([]byte)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1<<20), maxLine)
	for sc.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fn(sc.Bytes())
	}
	return sc.Err()
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
