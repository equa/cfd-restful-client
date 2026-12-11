# AGENTS.md

Rules for AI agents and contributors working in `cfd-restful-client`. What the
tool does, its commands, config and output are in [README.md](README.md);
this file only holds what the README doesn't say.

## What it is

`cfd-client` is a static Go binary that ships inside IDA ICE, on customer
machines, and is called as a subprocess (from Lisp). Windows is the main
target; Linux builds exist too.

## Rules

- **Stdout is JSON only.** Every command prints exactly one JSON object
  (`--progress` adds `{"progress": n}` lines before it) and exits 0 or 1.
  Everything else (diagnostics, podman's output) goes to stderr. A stray print
  to stdout breaks the callers. Report a well-behaved negative outcome (a
  missing file, a stopped container) as `ok: false` with exit 0, and keep exit
  1 for real failures.
- **Go standard library only.** `go.mod` declares no dependencies; keep it that
  way. The binary is built with `CGO_ENABLED=0`. The weekly security scan
  (`govulncheck`) relies on the only third-party code being the standard library.
- **Keep `stack.go` in step with cfd-backend's `compose.yml`.** `defaultStack()`
  copies its defaults (images, the viewer tag, env, ports, volumes), minus the
  standalone file server. When `compose.yml` changes, update `defaultStack()`,
  its tests and the README's stack table.
- **`stack` never uses compose.** Compose would add a dependency to the
  customer's machine. It calls the podman CLI directly.
- **`cfd_client_config.json` is the developer's own config.** It is git-ignored
  and holds real server addresses: don't commit it or copy values from it.
  Document config changes in `cfd_client_config.json.example` and the README.

## Checking a change

```sh
go vet ./...
go test ./...
GOOS=windows CGO_ENABLED=0 go build -o /dev/null .   # the main target must build
```

`make dist` builds both release binaries into `dist/`. On Windows,
`build.ps1` builds `cfd-client.exe` and smoke-tests it (help, `config`, and
the error contract).

## Commits

Work on `main`. Subjects name the area changed, for example
`stack: add ...`, `config: ...`, `save: ...`, `docs: ...`, `ci: ...`. There is
no release tooling driven by commit types.
