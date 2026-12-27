<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/branding/banner-dark.svg">
    <img src="assets/branding/banner-light.svg" alt="recoup: every version your machine still remembers" width="760">
  </picture>
</p>

Lost a file? `rm -rf`, `git checkout .`, or a coding agent that rewrote it: your
editor, your agent's logs and git probably still have a copy. recoup finds every
version that survives on your machine and puts back the one you want. You can
install it after the accident.

![recoup lists three deleted files, shows four versions of one of them and restores the folder](assets/demo.gif)

## Quick start

```sh
go install github.com/maximilianfeix/recoup@latest
```

or download a binary for Linux, macOS or Windows from the
[releases page](https://github.com/maximilianfeix/recoup/releases). Then, in the
folder where something is missing:

```sh
recoup                        # what is lost here, and what can come back
recoup src/cart.js            # every version of one file
recoup diff src/cart.js 2     # compare version 2 with the file as it is now
recoup restore src            # bring back what is missing in src
```

Nothing is written until you run `restore`, and `restore` does not replace a file
that exists unless you add `--overwrite`. Even then it keeps the old one.

## Where it looks

| Place | What survives there |
|---|---|
| VS Code, Cursor, Windsurf, VSCodium, Antigravity, Kiro, Trae, Positron | the copy saved at each save, and text you never saved |
| Claude Code | files it wrote or read in full, its backups, and its edits |
| Codex | files it added or deleted, and its edits |
| git | staged content, stashes (dropped ones too), commits lost to `reset --hard` or a deleted branch, objects without a name |
| Trash | Windows recycle bin, Linux desktop trash |
| The project | source maps that contain their sources, `*.orig`, `*.bak`, `file~` |

`recoup sources` shows which of these exist on your machine and how far back they go.

**Agent logs often hold only the changed lines, not the file.** recoup takes any
full version it has, from any of the places above, and applies the logged edits to
it forwards and backwards. So a file your agent overwrote can come back even though
nobody saved a copy of it.

## How sure it is

Every version says where it came from. Two get an extra label:

- **rebuilt**: put together from logged edits. If something changed the file without
  logging it, that change can be missing. Read it once.
- **a guess**: git still has the content but not its name, and recoup matched it by
  its lines. A plain `restore` never picks a guess.

If nothing is found, recoup lists what it searched, so you know what is ruled out.

## Useful options

```sh
recoup --before 14:30                  # ignore everything after half past two
recoup restore . --before 2h --to old  # write what differed 2 hours ago into another folder
recoup restore . --dry-run             # only show what would be written
recoup find "calculateTax"             # search all versions for a text you remember
recoup src/cart.js --json              # for scripts
```

All commands are in [docs/USAGE.md](docs/USAGE.md).

## What it cannot do

- It is not a backup and does not undelete from the disk. If no tool kept a copy,
  recoup finds nothing.
- Copies expire. VS Code keeps 50 per file by default, Claude Code deletes old
  logs after about 30 days, git removes unreferenced objects after some weeks.
- JetBrains Local History, Vim undo files, the macOS trash and other agents are not
  read yet. In a JetBrains IDE, use *Local History* in the project's context menu.
- Agent logs may have normalised line endings.

## Your data

recoup works offline and has no telemetry. It reads logs that can contain secrets,
so lists show file names and times but not content, unless you ask with `show`,
`diff` or `find`. It is built to be safe in a repository you do not trust: programs
configured in that repository are not started. Details are in
[SECURITY.md](SECURITY.md).

## Other tools

recoup is not the first tool in this area. From reading their documentation and code
in December 2026 (they have not been tested against each other):

| Tool | Good at |
|---|---|
| [Solarljos](https://github.com/amophi/Solarljos) | the widest range of places, including JetBrains, Eclipse, shadow copies and memory cards; has a GUI |
| [deja-vu](https://github.com/vshulcz/deja-vu) | searching the sessions of many agents, and restoring text an agent replaced |
| [claude-file-recovery](https://github.com/hjtenklooster/claude-file-recovery) | files from Claude Code sessions |
| [agent-undelete](https://github.com/whotakeaurumk/agent-undelete) | folders from Claude Code and Codex logs |
| [GhostSave](https://github.com/bhnsadhu/ghost-save) | comparing git and VS Code versions in the browser |
| [git-recover](https://github.com/ethomson/git-recover) | staged files, with nothing but a shell |

What recoup aims for is the combination: one timeline per file from all places, edits
applied across sources, and whole folders in one command, as a single binary.

## Speed

`recoup .` took about half a second in a repository of 20,000 files with 500 MB of
agent logs on a desktop PC. See [docs/BENCHMARKS.md](docs/BENCHMARKS.md).

## Contributing

The most useful contribution is another place to look: one type with one method.
[CONTRIBUTING.md](CONTRIBUTING.md) shows how, and [ROADMAP.md](ROADMAP.md) lists what
is wanted. If recoup missed something you know was there, please open an issue.

Most of recoup's code and documentation was written by an AI coding agent (Claude
Code), working for the maintainer. The tests, including regression tests for defects
found in review, are in the repository.

MIT licensed, see [LICENSE](LICENSE).
