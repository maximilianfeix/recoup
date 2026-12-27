# Benchmarks

Measured on 27 December 2026 on one Windows 11 desktop (x64, 20 logical CPUs) with
invented data: a repository of 20,000 files (about 1 KB each) and 500 MB of Claude
Code logs in which one line in twenty is a file the agent wrote. Median of 5 runs,
files already in the system's cache.

| Command | Time | Slowest run |
|---|---|---|
| `recoup d0/f0.go` (one file) | 0.34 s | 0.64 s |
| `recoup d0` (a folder of 200 files) | 0.28 s | 0.28 s |
| `recoup .` (everything) | 0.46 s | 0.48 s |

Repeat it with `go run ./bench/speed`; `-files`, `-logs` and `-runs` change the size.

**Limits.** The first search after a restart is slower, because the logs come from the
disk. The repository has one commit and no lost objects; `git fsck`, which finds those,
can take much longer in a repository with a long history. If the search does not finish
within `--wait` (20 s by default), recoup says so.

There is no comparison with other tools here, because none has been run.
