# Contributing

Issues and pull requests are welcome. For a larger change, open an issue
first so we can agree on the API before you write the code.

## Requirements

- A Mac with a logged-in session: the tests need a window server (`NSApp`,
  `[NSApp run]`, menus, the Dock).
- The Go version named in [go.mod](go.mod).

## Before you open a pull request

CI runs the same checks on `macos-26-intel`, and on `macos-latest` as an optional job:

```sh
gofmt -l .                     # prints nothing
go mod tidy -diff              # prints nothing
go generate ./... && git diff --exit-code
go vet ./...
CGO_ENABLED=1 go test -race -count=1 ./...
golangci-lint run              # v2
```

The library must keep building with `CGO_ENABLED=0` and for non-darwin
targets (where every library package is empty):

```sh
for t in darwin/arm64 darwin/amd64 linux/amd64 windows/amd64; do
  CGO_ENABLED=0 GOOS=${t%/*} GOARCH=${t#*/} go build ./... || break
done
```

## Conventions

- Every library package is `//go:build darwin`; everything goes through purego, no cgo.
  The commands in `cmd/` are host tools that run on any OS, stdlib only.
- No `init()` that locks threads or touches AppKit.
- New Objective-C messages go into the package's `symbols.txt`; run
  `go generate ./...` and commit the generated file.
- Callbacks run on a goroutine of the library's, never on the main thread.
- Design decisions are recorded in [docs/design.md](docs/design.md).
