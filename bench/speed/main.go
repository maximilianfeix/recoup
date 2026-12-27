// Command speed measures recoup on made-up data of a known size: a repository
// with many files and a pile of agent logs. It writes only to a temporary
// folder.
//
//	go run ./bench/speed [-files 20000] [-logs 500] [-runs 5]
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func main() {
	files := flag.Int("files", 20000, "files in the repository")
	megabytes := flag.Int("logs", 500, "megabytes of agent logs")
	runs := flag.Int("runs", 5, "runs per measurement, the median counts")
	flag.Parse()

	home, err := os.MkdirTemp("", "recoup-speed-")
	check(err)
	defer os.RemoveAll(home)
	project := filepath.Join(home, "project")
	line := strings.Repeat("some source code on a line\n", 40)
	for i := range *files {
		p := filepath.Join(project, fmt.Sprintf("d%d", i/200), fmt.Sprintf("f%d.go", i))
		if i%200 == 0 {
			check(os.MkdirAll(filepath.Dir(p), 0o755))
		}
		check(os.WriteFile(p, fmt.Appendf(nil, "// file %d\n%s", i, line), 0o644))
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "x"}} {
		out, err := exec.Command("git", append([]string{"-C", project, "-c", "core.autocrlf=false", "-c", "gc.auto=0"}, args...)...).CombinedOutput()
		if err != nil {
			check(fmt.Errorf("git: %s", out))
		}
	}
	logs := filepath.Join(home, ".claude", "projects", "p")
	check(os.MkdirAll(logs, 0o755))
	written := 0
	for n := 0; written < *megabytes<<20; n++ {
		f, err := os.Create(filepath.Join(logs, fmt.Sprintf("s%d.jsonl", n)))
		check(err)
		w := bufio.NewWriter(f)
		for i := 0; i < 5000 && written < *megabytes<<20; i++ {
			// One line in twenty touches a file, the rest is conversation.
			v := map[string]any{"type": "assistant", "timestamp": time.Now(), "message": map[string]any{"content": strings.Repeat("words ", 300)}}
			if i%20 == 0 {
				v = map[string]any{"type": "user", "timestamp": time.Now(), "toolUseResult": map[string]any{"type": "create", "filePath": filepath.Join(project, "d0", fmt.Sprintf("f%d.go", i%200)), "content": fmt.Sprintf("// %d %d\n%s", n, i, line), "structuredPatch": []any{}, "originalFile": nil}}
			}
			b, _ := json.Marshal(v)
			c, _ := w.Write(append(b, '\n'))
			written += c
		}
		check(w.Flush())
		check(f.Close())
	}

	bin := filepath.Join(home, "recoup.exe")
	out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput()
	if err != nil {
		check(fmt.Errorf("%s", out))
	}
	fmt.Printf("%s/%s, %d CPUs, %d files, %d MB of logs, median of %d runs\n\n", runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), *files, written>>20, *runs)
	fmt.Println("| Command | Time | Slowest |\n|---|---|---|")
	for _, args := range [][]string{{"d0/f0.go"}, {"d0"}, {"."}} {
		var took []time.Duration
		for range *runs {
			cmd := exec.Command(bin, args...)
			cmd.Dir = project
			cmd.Env = append(os.Environ(), "HOME="+home, "USERPROFILE="+home, "APPDATA="+home, "XDG_CONFIG_HOME="+home, "CLAUDE_CONFIG_DIR=", "CODEX_HOME=")
			start := time.Now()
			out, err := cmd.CombinedOutput()
			took = append(took, time.Since(start))
			if err != nil || strings.Contains(string(out), "incomplete") {
				check(fmt.Errorf("recoup %v: %v\n%s", args, err, out))
			}
		}
		sort.Slice(took, func(i, j int) bool { return took[i] < took[j] })
		fmt.Printf("| `recoup %s` | %.2f s | %.2f s |\n", strings.Join(args, " "), took[len(took)/2].Seconds(), took[len(took)-1].Seconds())
	}
}
