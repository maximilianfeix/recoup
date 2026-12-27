# Architecture

```
main.go            starts internal/cli
internal/cli       arguments, output, writing files
internal/source    one file per place that keeps copies
internal/core      paths, versions, patches; knows nothing about tools
```

1. `core.NewScope` turns the argument into a scope: a file or folder that may no
   longer exist.
2. All sources run at once and give the collector three kinds of finds: a **version**
   (whole content with path and time), a **patch** (an edit without the file), or a
   **blob** (content without a name).
3. `Collector.Build` turns that into one history per file: it replays the patches,
   names the blobs, and merges equal contents.
4. `internal/cli` prints the result or writes files through `os.Root`.

## Replaying edits

Newer Claude Code logs contain only the changed lines. `core.Replay` looks for the
version nearest in time to which a patch applies: an earlier one to run it forwards,
or a later one to undo it. The result can be the base for the next patch.

Two rules keep it from inventing files. A patch applies only if every context and
removed line is at the logged position; for an edit logged without positions, the
replaced text must occur exactly once. And it never looks past another edit of the
file that is not resolved yet, or past a rename. `TestReplayNeverInventsStates` checks this on random histories.

One gap remains: a change nobody logged, on lines no patch touches. That is why these
versions are labelled *rebuilt* and never *exact*.

## Naming blobs

Content that was staged and replaced stays in git without a name. A blob belongs to
the file that shares at least 60% of its distinct lines, if no other file shares as
many. The label is *a guess*, and `restore` does not choose it.

## Trust

Sources read untrusted input. Limits: 20 MB per file, 64 MB per log line, 1 GB of
content in total, and the time set by `--wait`. [SECURITY.md](../SECURITY.md) lists
what this protects against.
