# Usage

## Commands

| Command | What it does |
|---|---|
| `recoup [path]` | versions of a file, or lost and changed files in a folder (default: here) |
| `recoup show <file> [n]` | print version `n` |
| `recoup diff <file> [n]` | compare version `n` with the file as it is now |
| `recoup restore <path> [n]` | bring back a file, or all lost files in a folder |
| `recoup find <text> [folder]` | search all versions, also git objects without a name |
| `recoup sources [folder]` | where recoup looks and how far back that goes |

Without `n`, the newest version is used that differs from the file on disk and is
not a guess. Versions from the project itself (source maps, `*.orig`) are used only if
there is no other.

## Options

| Option | Meaning |
|---|---|
| `--before <time>` | ignore newer versions, and files that are the same now as then: `14:30`, `2h`, `3d`, `"2026-12-24 18:00"` |
| `--to <folder>` | restore into another folder; never asks |
| `--overwrite` | also replace files that exist; keeps `<name>.before-recoup` |
| `-n`, `--dry-run` | show what `restore` would write |
| `-y`, `--yes` | restore a folder without asking |
| `-a`, `--all` | include files probably deleted on purpose and files known only from the project itself; no row limit |
| `--wait <time>` | how long to search, default `20s` |
| `--json` | machine-readable output for the lists, `find` and `sources` |

Exit codes: 0 found, 1 nothing found, 2 error.

`NO_COLOR` turns colours off. `CLAUDE_CONFIG_DIR`, `CODEX_HOME` and `XDG_CONFIG_HOME`
are respected. There is no configuration file.

## Recipes

**`git checkout .` threw away my changes.** The files exist, so nothing counts as
lost. Look at one with `recoup <file>`, then
`recoup restore <file> <n> --overwrite`. For many files, write the state from before
the accident next to the project and compare:

```sh
recoup restore . --before 10m --to ../rescued
```

This writes only files that some tool kept a copy of and that are different now.

**An agent rewrote my file.** `recoup <file>` shows a version "before an edit".
Compare with `recoup diff <file> <n>`.

**I staged it, then lost it.** git has the content without a name. recoup shows it as
"a guess" under the most similar file. If there is none:
`recoup find "a line you remember"`.

## Questions

**Why are some deleted files left out?** If a commit deleted the file
after it was last seen, or an agent renamed it, that was probably on purpose. `--all`
shows it. A file that was never committed is always shown.

**Why does it say "the search stopped"?** Searching took longer than `--wait`.
`restore` then writes nothing, because a better version could be in a place not
searched yet. Try `--wait 5m`.

**It found nothing.** `recoup sources` shows what exists on your machine. Did the
folder have another path when the copies were made? recoup looks for the present path.

**Is the restored file complete?** Without a label, yes: some tool stored it whole. A
"rebuilt" file can lack changes that no tool logged.
