# UndoAnything

Undo a named feature without moving HEAD or staging a change. Use ordinary `git revert` for isolated committed changes. UndoAnything is for interleaved edits recorded in one Git worktree, including uncommitted work. It cannot reconstruct ownership before you start recording.

## Quick start

Linux or macOS, Git **2.38+**, Go **1.25+** to build. No cgo, server, API key or network access is required at runtime. Building from source needs the modules in `go.sum`.

```sh
CGO_ENABLED=0 go install ./cmd/undoanything
cd /path/to/your/repo
undoanything init
undoanything begin search --label 'editor session'
# edit and save files
undoanything switch theme
# make independent edits
undoanything end
undoanything status --json
undoanything impact search
undoanything undo search --dry-run --json
undoanything apply PLAN_ID    # or: undoanything undo search
undoanything redo search
```

**Before `init`**, exclude secrets. Regular tracked files and non-ignored untracked files enter local Git objects, even on inspection that captures a snapshot. Git ignore rules protect untracked files; add Git-style patterns to `.undoanythingignore` at the root to exclude tracked or untracked paths. `.undoanything/config.toml` is not attributed. Files over 5 MiB are skipped by default and reported. Snapshots are not private encryption: anyone with access to the Git object store, a mirror or backups may see them. Do not mirror `refs/undoanything/*` to a remote.

One window is open per worktree. Reopen a name to append another segment. `switch` ends and starts at the same boundary. A change of HEAD inside a window taints it; inspect it and explicitly use `undo NAME --confirm-tainted` if appropriate. Committing **after** `end` does not change attribution. Use `git worktree` for parallel windows. A gap after initialization, between windows or after `end` is `unowned`. Inspect the pending gap with `status` and recorded gaps with `show unowned`.

`hook begin NAME`, `hook switch NAME` and `hook end` are optional agent lifecycle shims. They run exactly one normal boundary **synchronously**, print its result and exit zero even if it failed. Check the tier and `status` for missed events. A full snapshot can take seconds; don't put a deadline on it or run it asynchronously. Use the normal commands if the caller must stop on failure.

- `list`, `show NAME`, `diff NAME`, `history` and `impact NAME` inspect local history. `depend client --on api` records `client → api`.
- `reattribute --to NAME [-p]` prompts for hunks from the latest gap. Use `--from SEGMENT_NUMBER` or `--from NAME` to select a different source, `--path FILE --hunk N` for a one-based selection, or `--all` for the whole selection. The destination may be `unowned`. Binary and mode changes move as whole files; move a rename as a complete segment. This changes ownership, not live bytes. Segment numbers follow chronological order and may change after splitting.
- `undo NAME [--cascade]` processes selected segments newest first. Review the proposed cascade and cycles before allowing it. Intersecting unowned changes cannot be cascaded; resolve or reattribute them explicitly. `redo NAME` reverses the **actual undo**, including its cascade, not the original patch. Disjoint later edits can merge; intersecting later edits are reported as `UNDONE_STALE` by `show` and `list` and block redo.
- `--dry-run` plans without working-tree writes. `apply PLAN_ID` recomputes the plan, checks the saved inputs and reruns candidate verification. A changed snapshot, HEAD, staged-path set, configuration, trust or metadata invalidates it. `--export-conflict-bundle` writes private JSON under the Git metadata directory on conflict or regression. Review it before sharing: changed lines and diagnostic output can contain secrets.
- Inspection and rollback commands accept `--json`. Exit 0 means completed, 1 means output error, 2 means blocked or failed verification. **Exit 3 / `execution: "INTERRUPTED"` means files may already have changed.** Stop and inspect `recover --status` before continuing. In this case `tier` describes the plan, not completion. Check the exit status before relying on any result.
- `CLEAN_UNVERIFIED` is **not** a safety guarantee. `CLEAN_VERIFIED` means configured checks passed, not that code is semantically independent. `BLOCKED` cannot be forced. `FAILED_VERIFY` leaves files alone unless `--force` is explicitly given; the failure and override stay visible in history. `impact` identifies the plan that produced each demonstrated regression.

## Local checks

Optional `.undoanything/config.toml`:

```toml
verify = [["go", "test", "-mod=readonly", "./..."]]
analyzers = ["go", "typescript", "python"] # optional; default []
timeout_seconds = 120
context_lines = 3
max_file_bytes = 5242880
retention_days = 30
```

Review the configuration **and code being tested**, then run `undoanything trust`. Approval is bound to the parsed configuration and kept in the local SQLite database, not in the project. Changed settings need fresh approval. `trust --revoke` withdraws it. Without approval the commands do not run and the plan stays unverified. Commands are literal argv arrays, not shell strings.

Each check gets its own fresh detached worktree with raw snapshot bytes. Only fully passing baselines are cached, keyed by tree and configuration. A passing baseline followed by a failing or crashing candidate is a demonstrated regression. Matching failure diagnostics on both sides are reported as preexisting, not a pass. Different diagnostics (`CHANGED_FAILURE`) require review or an explicit override, even when both runs failed. Missing executables and timeouts are inconclusive.

**This isolates checkouts, not processes.** Trusted checks can still access the host, Git metadata and network. Use an external OS/container boundary if needed. Go module downloads are disabled for these checks. No package manager, dependency regeneration or migration runs automatically. Lockfiles and migrations require review. External state, unsaved editor buffers and runtime behavior are not rolled back.

Trusted analyzers add `STRUCTURAL` edges to `impact` and `undo`. Go resolves references using `go/packages` and `go/types` with the local toolchain, module cache and cgo disabled. TypeScript and Python use syntax heuristics for single-line named imports of local declarations, including aliases. They do not run interpreters or handle arbitrary re-exports, dynamic imports or multiline syntax. Review missing-package notices. `--confirm-structural` accepts the risk of leaving a named dependent in place; `--cascade` includes it instead. Neither bypasses intersecting `unowned` edits or text conflicts. Runtime hints such as environment lookups and migrations are advisory only. No evidence is not proof of independence.

## Recovery and retention

Save files, pause other writers and finish merges/rebases/cherry-picks first. Affected paths cannot be staged. Symlink mutations, sparse checkout, submodules, Git LFS and custom merge drivers are unsupported. File content and the Git executable bit are recorded, not ACLs, extended attributes, timestamps or empty directories. The metadata and checkout must support same-filesystem atomic replacement.

Automatic changes to `.gitignore`, `.undoanythingignore` and `.gitattributes`, transitions from an excluded file image, and results that would be ignored or oversized are blocked. The tool remembers digests of omitted paths, not their contents. Restore those manually. Recreated files are owner-only (`0600` or `0700`); Git does not record read permissions. HEAD movement is detected by boundary IDs and, when available, changes in the file-based HEAD reflog size. With no reflog, a trip away and back to the same ID between snapshots is invisible.

`recover --status` reports an interrupted journal or the immediately preceding rollback checkpoint. `recover --restore` validates all expected file images, restores the exact pre-operation tree and restores ownership state. Use it after a crash or to reverse the last applied transaction. It refuses unexplained external edits; preserve them separately and reconcile before retrying. Do not remove a journal by hand. A tool lock cannot prevent an unrelated editor writing between a hash check and a rename.

Metadata is worktree-local at `$(git rev-parse --absolute-git-dir)/undoanything/metadata.db`. `gc --dry-run` previews expired private pins, bundles and caches; `gc` removes them after the retention interval (default 30 days). Active segments, the current boundary, required redo objects and the append-only operation log remain. Unpinning does **not** securely erase objects; Git decides when unreachable data is pruned. No Git history is rewritten.

## Development

```sh
CGO_ENABLED=0 go test -count=1 ./...
go vet ./...
go test -run '^$' -fuzz=FuzzFootprint -fuzztime=10s ./internal/engine
```

[Benchmark results and reproduction](eval/REPORT.md) · [Prior art and decision](docs/adr/0001-selective-rollback.md)
