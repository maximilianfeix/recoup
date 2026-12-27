# Contributing

You need Go (the version in `go.mod`) and git.

```sh
go test ./...
go vet ./...
gofmt -l .
go run . sources
```

## Adding a place to look

A source is a type with one method, in `internal/source`:

```go
func (s Vim) Scan(ctx context.Context, c *core.Collector) core.Report
```

1. Read the tool's files and call `c.AddVersion` for whole files or `c.AddPatch`
   for edits. The collector drops paths outside the folder the user asked about.
2. Return a `core.Report` that says what you looked at. If you meet a format you do
   not know, add a warning. Silence would look like "nothing was found".
3. Add the type to `All` in `internal/source/source.go`.
4. Add a test in `internal/cli` that writes the tool's real file format into the
   made-up home folder and checks the bytes that `recoup show` returns.

Rules for sources: only read; start no programs other than git; use
`core.ReadFile`, which refuses devices and huge files; set `Planted` for anything
that comes from the project folder, because whoever made the project controls it.

Please never attach real logs to an issue or a test. They contain your code and
sometimes your keys. Rebuild the format with invented content.

## Pull requests

Keep them small, and add a test that fails without your change. For a new command or
option, open an issue first. AI-assisted changes are fine if you have read, run and
understood them.
