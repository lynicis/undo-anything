# Repository Guidelines

## Project Overview

UndoAnything is a local Go CLI that records named edit windows in a Git worktree and selectively undoes or redoes interleaved changes, including uncommitted edits, without moving `HEAD` or staging changes. It cannot infer ownership before recording starts; use `git revert` for isolated commits.

## Architecture & Data Flow

1. `cmd/undoanything` opens the worktree, loads config/trust and metadata, and captures a Git tree through `internal/gitx`. One feature window can be active per worktree; edits between windows become `unowned` segments.
2. `internal/engine` plans over immutable tree IDs via its `Objects` interface. Undo inverts selected segments newest-first and checks that the result stays within the authorized edit footprint. Redo reverses the recorded undo (including any cascade), not the original feature patch.
3. `internal/sandbox` compares baseline and candidate checks in separate detached worktrees when the config is trusted. A dry run can save a plan and pin objects without changing checkout files. `apply` recomputes the plan and rejects stale inputs before writing.
4. `internal/tx` journals and applies file changes, then records the operation through `internal/store`. State and journals are worktree-local under the absolute Git directory’s `undoanything/`; snapshots live in Git objects pinned under `refs/undoanything/*`.

## Key Directories

- `cmd/undoanything/`: CLI flags, dispatch, JSON/text output, orchestration, and integration tests.
- `internal/domain/`, `internal/engine/`: shared records, edit footprints, dependency graph, and undo/redo planning.
- `internal/gitx/`, `internal/store/`, `internal/tx/`: Git subprocess adapter, SQLite metadata and locking, journaled writes and recovery.
- `internal/lang/`, `internal/sandbox/`: optional Go/TypeScript/Python dependency evidence, config/trust and verification. Detached worktrees isolate checkouts, **not** host or network access.
- `eval/`: performance benchmark and replay harness; use disposable clones and follow `eval/REPORT.md`.

## Development Commands

```sh
CGO_ENABLED=0 go build ./cmd/undoanything
CGO_ENABLED=0 go run ./cmd/undoanything --help
CGO_ENABLED=0 go test -count=1 ./...
go vet ./...
make lint
make fmt
make vuln
```

Use `CGO_ENABLED=0 go install ./cmd/undoanything` to install the CLI. Try worktree-changing commands only in a disposable Git checkout.

## Code Conventions & Common Patterns

- Use Go naming and the configured `goimports` formatter. Keep CLI parsing and response formatting in `cmd/undoanything`, Git subprocesses in `gitx`, and filesystem or database I/O out of the planner. Pass dependencies explicitly (e.g. `engine.Objects`, CLI readers/writers, `tx.Writer.Observe` for crash tests); keep state scoped to the worktree.
- Return errors and preserve sentinel classification with `errors.Is`. Keep structured plan conflicts separate from execution errors. Exit `2` means blocked or failed verification; exit `3`/`INTERRUPTED` means files may already have changed. Use `recover --status`; never delete the journal to clear it.
- Keep capture, verification, and writes synchronous. Preserve preflight checks, staged-path guards, containment, and recovery when changing rollback. Snapshot objects can retain secrets even after refs are removed; use synthetic fixtures and never push private refs.

## Important Files

- `cmd/undoanything/main.go`: entry point, flag validation, JSON/text responses and exit codes; `rollback.go` in the same directory wires plan, verify and apply.
- `internal/engine/inverse.go`: inverse planning and containment; `internal/tx/transaction.go`: journal lifecycle and recovery.
- `go.mod`, `go.sum`, `Makefile`, `.golangci.yml`, `.github/workflows/alpha.yml`: toolchain, dependencies, local checks and CI.
- `README.md`: user-facing safety contract and `.undoanything/config.toml` example. `docs/adr/0001-selective-rollback.md`: design rationale. Verify roadmap claims in `docs/plans/PLAN.md` against current code.

## Runtime/Tooling Preferences

Use Go **1.27+** per `go.mod` (the README’s 1.25+ is stale), Git **2.38+**, and Linux or macOS. Use Go Modules and the tools pinned in `go.mod` via `make`; no Node/Bun runtime is needed. CI uses `CGO_ENABLED=0` and `GOTOOLCHAIN=local`, downloads modules up front, then checks with `GOPROXY=off`.

## Testing & QA

- Use standard `testing` and colocated `*_test.go`. CLI tests use `newCheckout(t)` from `cmd/undoanything/main_test.go` for temporary Git repos and exercise the in-process CLI and JSON output.
- Add focused tests in the owning package and CLI regression tests for changes to command behavior. For rollback changes, check preserved unrelated edits and blocked paths; for write-path changes, check interruption and recovery. No numeric coverage threshold is configured.
- CI builds, vets and runs uncached tests on Ubuntu and macOS, then fuzzes the engine. Reproduce the fuzz step with `CGO_ENABLED=0 go test -run '^$' -fuzz=FuzzFootprint -fuzztime=10s -parallel=2 ./internal/engine`.
