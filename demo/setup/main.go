// Command setup builds the made-up project shown in the demo: an online shop
// whose history is spread over an editor, a coding agent and git. Only the
// data is invented. The recording runs the real recoup on it.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const v1 = `import { db } from "./db.js";

export function price(item) {
  return item.price * item.qty;
}

export function total(cart) {
  return cart.items.map(price).reduce((a, b) => a + b, 0);
}
`

var (
	v2 = strings.Replace(v1, "export function total", `export function discount(cart) {
  return cart.coupon?.percent ?? 0;
}

export function total`, 1)
	v3 = strings.Replace(v2, "return cart.items.map(price).reduce((a, b) => a + b, 0);", `const sum = cart.items.map(price).reduce((a, b) => a + b, 0);
  return Math.round(sum * (1 - discount(cart) / 100));`, 1)
	v4 = v3 + `
export function checkout(cart, user) {
  return db.orders.insert({ user: user.id, total: total(cart) });
}
`
	db   = "export const db = connect(process.env.DATABASE_URL);\n"
	mail = "export function receipt(order) {\n  return `Thank you! Total: ${order.total}`;\n}\n"
)

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func write(p, s string) {
	check(os.MkdirAll(filepath.Dir(p), 0o755))
	check(os.WriteFile(p, []byte(s), 0o644))
}

func main() {
	if len(os.Args) != 2 {
		check(fmt.Errorf("usage: setup <empty home folder>"))
	}
	home, err := filepath.Abs(os.Args[1])
	check(err)
	shop := filepath.Join(home, "shop")
	now := time.Now()
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", shop, "-c", "user.name=dev", "-c", "user.email=dev@example.com"}, args...)...)
		day := now.Add(-26 * time.Hour).Format(time.RFC3339)
		cmd.Env = append(os.Environ(), "GIT_COMMITTER_DATE="+day, "GIT_AUTHOR_DATE="+day)
		out, err := cmd.CombinedOutput()
		if err != nil {
			check(fmt.Errorf("git %v: %s", args, out))
		}
	}
	history := func(name, content string, ago time.Duration) {
		dir := filepath.Join(home, ".config", "Code", "User", "History", strings.ReplaceAll(name, "/", "-")+fmt.Sprint(int(ago.Minutes())))
		write(filepath.Join(dir, "a.js"), content)
		b, _ := json.Marshal(map[string]any{"version": 1, "resource": "file://" + filepath.Join(shop, name),
			"entries": []any{map[string]any{"id": "a.js", "timestamp": now.Add(-ago).UnixMilli()}}})
		write(filepath.Join(dir, "entries.json"), string(b))
	}

	write(filepath.Join(shop, "src", "cart.js"), v1)
	write(filepath.Join(shop, "src", "db.js"), db)
	git("init", "-q", "-b", "main")
	git("add", ".")
	git("commit", "-qm", "Start the shop")

	history("src/cart.js", v2, 3*time.Hour)
	history("src/cart.js", v4, 6*time.Minute)
	history("src/mail.js", mail, 40*time.Minute)

	// One edit by an agent, logged the way Claude Code does now: the changed
	// lines, but not the whole file.
	b, _ := json.Marshal(map[string]any{"type": "user", "timestamp": now.Add(-55 * time.Minute).UTC().Format(time.RFC3339Nano),
		"toolUseResult": map[string]any{"filePath": filepath.Join(shop, "src", "cart.js"), "originalFile": nil, "replaceAll": false, "userModified": false,
			"oldString":       "  return cart.items.map(price).reduce((a, b) => a + b, 0);",
			"newString":       "  const sum = cart.items.map(price).reduce((a, b) => a + b, 0);\n  return Math.round(sum * (1 - discount(cart) / 100));",
			"structuredPatch": []any{}}})
	write(filepath.Join(home, ".claude", "projects", "shop", "session.jsonl"), string(b)+"\n")

	write(filepath.Join(shop, "src", "cart.js"), v4)
	write(filepath.Join(shop, "src", "mail.js"), mail)
}
