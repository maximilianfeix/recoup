package cli

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

type options struct {
	command   string
	args      []string
	before    time.Time
	beforeArg string // as typed, to repeat it in suggestions
	to        string
	wait      time.Duration
	overwrite bool
	dryRun    bool
	yes       bool
	json      bool
	all       bool
	help      bool
	version   bool
}

var commands = map[string]bool{"show": true, "diff": true, "restore": true, "find": true, "sources": true, "help": true}

// parse accepts flags before and after the arguments.
func parse(argv []string, now time.Time) (options, error) {
	o := options{wait: 20 * time.Second}
	plain := false
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if plain || a == "-" || !strings.HasPrefix(a, "-") {
			if o.command == "" && len(o.args) == 0 && !plain && commands[a] {
				o.command = a
			} else {
				o.args = append(o.args, a)
			}
			continue
		}
		if a == "--" {
			plain = true
			continue
		}
		name, val, hasVal := strings.Cut(a, "=")
		value := func() (string, error) {
			if hasVal {
				return val, nil
			}
			if i+1 >= len(argv) {
				return "", fmt.Errorf("%s needs a value", name)
			}
			i++
			return argv[i], nil
		}
		var err error
		switch name {
		case "--before", "--to", "--wait":
			var v string
			if v, err = value(); err != nil {
				return o, err
			}
			switch name {
			case "--before":
				o.beforeArg = v
				o.before, err = parseTime(v, now)
			case "--to":
				if o.to = v; v == "" {
					err = fmt.Errorf("--to needs a folder")
				}
			case "--wait":
				if o.wait, err = time.ParseDuration(v); err != nil || o.wait <= 0 {
					err = fmt.Errorf("--wait needs a duration such as 5m, not %q", v)
				}
			}
			if err != nil {
				return o, err
			}
			continue
		}
		if hasVal {
			return o, fmt.Errorf("%s does not take a value", name)
		}
		switch name {
		case "--overwrite":
			o.overwrite = true
		case "--dry-run", "-n":
			o.dryRun = true
		case "--yes", "-y":
			o.yes = true
		case "--json":
			o.json = true
		case "--all", "-a":
			o.all = true
		case "--help", "-h":
			o.help = true
		case "--version", "-V":
			o.version = true
		default:
			return o, fmt.Errorf("unknown option %s", name)
		}
	}
	return o, nil
}

// parseTime reads a clock time, a date or an age such as 45m, 3h or 2d.
func parseTime(s string, now time.Time) (time.Time, error) {
	if n, ok := strings.CutSuffix(s, "d"); ok {
		if days, err := strconv.Atoi(n); err == nil && days >= 0 {
			return now.AddDate(0, 0, -days), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return now.Add(-d), nil
	}
	for _, f := range []string{"15:04", "15:04:05"} {
		if t, err := time.ParseInLocation(f, s, now.Location()); err == nil {
			t = time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), t.Second(), 0, now.Location())
			if t.After(now) {
				t = t.AddDate(0, 0, -1)
			}
			return t, nil
		}
	}
	for _, f := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(f, s, now.Location()); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("cannot read the time %q; use 14:30, 2h, 3d or 2026-12-24 18:00", s)
}
