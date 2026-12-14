# UndoAnything (experimental)

**Undo one feature. Keep the work you did in between.**

Start on `search`, switch to `theme`, then finish `search`. If you decide to drop `search`, UndoAnything previews what it would remove. For independent edits, it can undo both `search` windows and keep `theme` without moving `HEAD` or staging changes. You can redo that undo later.

If the feature lives in one isolated commit, use `git revert`. UndoAnything is for work that spans commits or is still uncommitted. It’s a local CLI that records named editing windows in your Git worktree, so you need to start recording before the edits you want to undo. Overlapping edits can block a rollback rather than being silently overwritten.

## Try it: drop search, keep the theme

Build from source on Linux or macOS with Git **2.38+** and Go **1.27+**. The core CLI runs locally; no account, server, or AI is needed.

```sh
git clone https://github.com/lynicis/undo-anything.git
cd undo-anything
CGO_ENABLED=0 go install ./cmd/undoanything
```

With `undoanything` on your `PATH`, try the workflow in a disposable repo:

> **For real projects, exclude secrets before `init`.** Tracked regular files and non-ignored untracked regular files can enter the local Git object store, even during inspection that captures a snapshot. Use `.gitignore` for untracked files and Git-style patterns in `.undoanythingignore` at the repo root to exclude tracked or untracked paths. `.undoanything/config.toml` is not attributed. Files over 5 MiB are skipped and reported by default. Snapshots aren’t encrypted; don’t mirror `refs/undoanything/*` to a remote.

```sh
cd "$(mktemp -d)"
git init -q
printf 'theme=light\n' > settings.ini
git add settings.ini
git -c user.name=Demo -c user.email=demo@example.com commit -qm baseline

undoanything init
undoanything begin search
printf 'search=on\n' > search.ini
undoanything switch theme
printf 'theme=dark\n' > settings.ini
undoanything switch search
printf 'sort=relevance\n' >> search.ini
undoanything end

undoanything undo search --dry-run
```

The preview leaves both files intact. If it looks right, replace `PLAN_ID` with the ID from the preview:

```sh
undoanything apply PLAN_ID
git status --short  # Only settings.ini is modified; search.ini is gone.
cat settings.ini   # theme=dark
```

Run `undoanything redo search` to bring back both recorded search edits. If anything changes between preview and apply, preview again rather than applying a stale plan.

## Record by feature, commit with Git

- **Name the active work.** `begin NAME` opens a recording window; `switch NAME` closes it and opens the next at the same boundary. Reusing a name appends a segment. There’s one open window per worktree; use separate Git worktrees for parallel windows.
- **Commit after `end`.** That doesn’t change attribution. Moving `HEAD` during a window taints it: inspect it before deciding whether to use `undo NAME --confirm-tainted`.
- **Account for gaps.** Edits outside a window after initialization are `unowned`. `status` shows the pending gap; `show unowned` shows recorded gaps. `reattribute --to NAME [-p]` moves ownership, not file contents. The source defaults to the latest gap; use `--from SEGMENT_NUMBER` or `--from NAME` to choose another. Select with `--path FILE --hunk N` (one-based) or `--all`. Binary and mode changes move as whole files; move a rename as a complete segment. Segment numbers can change after splitting. `unowned` can also be the destination.
- **Inspect what was recorded.** Use `list`, `show NAME`, `diff NAME`, `history`, and `impact NAME`. Inspection and rollback commands accept `--json`.
- **Optional agent hooks.** `hook begin NAME`, `hook switch NAME`, and `hook end` run one normal boundary synchronously but exit zero even on failure. Check their output and `status` for missed events. Full snapshots can take seconds; don’t run the hooks asynchronously or put a deadline on them. Use normal commands when the caller must stop on failure.

## Know what an undo would take with it

Undo processes the selected segments newest first. Record a known dependency with `depend client --on api`. If you want to remove the dependents too, review the proposed `--cascade` and any cycles first. A cascade can’t include intersecting `unowned` changes: resolve or reattribute them explicitly.

Redo reverses the **undo that actually ran**, including its cascade. Disjoint later edits can merge; intersecting edits make redo stale (`UNDONE_STALE` in `show` and `list`). By default, neither command overwrites conflicting edits.

- `redo NAME --destructive` prefers the recorded result in supported conflicts. Unrelated edits, including independent lines in the same file, stay in place. A conflicting file creation, deletion, or binary replacement can affect the **entire file**. Ambiguous boundaries and safety blocks are refused.
- `undo NAME --destructive` means **no redo** for the undo or its cascade. It does not authorize overwriting conflicts. The journal still protects interrupted writes, but a completed operation has no redo link or recovery checkpoint. This is not secure deletion: the audit log and existing Git snapshots remain.

Both flags work with `--dry-run`; `apply PLAN_ID` retains the previewed choice. Outside an interactive terminal, an explicit `redo --destructive` or applying its saved plan authorizes the overwrite without another prompt.

`apply PLAN_ID` recomputes the plan and reruns candidate verification. Changes to the snapshot, `HEAD`, staged-path set, configuration, trust, or metadata invalidate a saved plan. On conflict or regression, `--export-conflict-bundle` can save diagnostic JSON under Git metadata. Review it before sharing: changed lines and diagnostic output may contain secrets.

- `CLEAN_UNVERIFIED` means there’s no verification guarantee. `CLEAN_VERIFIED` means configured checks passed, not that the features are semantically independent.
- `BLOCKED` can’t be forced. `FAILED_VERIFY` leaves files alone unless you explicitly pass `--force`; history records the failure and override. AI proposals cannot override failed verification. `impact` identifies the plan that produced each demonstrated regression.
- Exit `0` means completed, `1` means an output error, and `2` means blocked or failed verification. **Exit `3` / `execution: "INTERRUPTED"` means files may already have changed.** Stop and run `undoanything recover --status`. After an interruption, `tier` describes the plan, not whether it completed.

## Resolve a conflict

In a terminal, `undo NAME` and `redo NAME` list conflicting files and offer these choices for resolvable overlaps:

1. **Manual** — inspect `undoanything diff NAME`, reconcile the listed files, and retry with `--dry-run`.
2. **AI-assisted** — confirm the detected coding harness and files to share, then review the actual diff. Nothing is applied without a second approval.
3. **Destructive** — review the proposed diff and explicitly confirm overwriting conflicting edits. This choice alone does **not** disable redo for an undo.
4. **Cancel** (default, including EOF) — leave the working files alone.

Manual resolution, cancellation and declined proposals leave the command blocked (exit `2`). Staged targets, missing prerequisites and unsupported paths are not interactive overrides. `--json`, `--dry-run`, `apply`, and redirected input or output never open the menu or launch AI.

Choosing **AI-assisted** looks for Claude Code (`claude`), Codex (`codex`), Gemini CLI (`gemini`), Oh My Pi (`omp`), OpenCode (`opencode`), and Pi (`pi`) on `PATH`. UndoAnything prefers the active session if it can identify one, otherwise it offers the only installed harness or asks you to choose. Detection never runs a command or checks API keys. Check the executable path before approving; if a run fails, UndoAnything won’t send the conflict to another provider.

To override detection or use a different harness, set this **optional user environment variable**, not repository configuration. Replace the example with your own headless command or wrapper:

```sh
export UNDOANYTHING_AI_COMMAND='[\"/absolute/path/to/my-assistant\",\"--headless\"]'
```

The command receives the prompt, feature context, conflict slices and authorized line ranges as standard input. It must edit the temporary files in place and can write an explanation to standard output. UndoAnything provides an isolated checkout of **only the conflicting text files**, with clean edits already applied, no shared Git metadata and no original index. It rejects extra files, deletions, mode changes, and edits outside the authorized lines. It computes the review diff itself and runs the normal verification and journaled write path only after approval. Use manual resolution if a conflict cannot be isolated.

**Only approve a harness and files you trust.** Full conflicting files and snippets may contain secrets and the harness may send them to a remote service. It gets `HOME` and `PATH`, not arbitrary environment credentials. A temporary checkout is not OS or network isolation; the command still runs as you. Like other previews, even rejected proposals can leave unreferenced objects in the local Git object store.

## Verify with your own checks

Optional `.undoanything/config.toml`:

```toml
verify = [["go", "test", "-mod=readonly", "./..."]]
analyzers = ["go", "typescript", "python"] # optional; default []
timeout_seconds = 120
context_lines = 3
max_file_bytes = 5242880
retention_days = 30
```

Review both the configuration and the code being tested before running `undoanything trust`. Approval is stored locally, tied to the parsed configuration; changed settings need fresh approval. Use `undoanything trust --revoke` to withdraw it. Without approval, checks don’t run. Commands are literal argument arrays, not shell strings.

Checks run against raw snapshot bytes in fresh detached worktrees. Only fully passing baselines are cached, keyed by tree and configuration. A passing baseline followed by a failing or crashing candidate demonstrates a regression. Matching failures are preexisting, not a pass; changed failure diagnostics (`CHANGED_FAILURE`) need review or an explicit override. Missing executables and timeouts are inconclusive.

**Separate checkouts are not a sandbox.** Trusted checks can access the host, Git metadata, and network. Use OS or container isolation if needed. Go module downloads are disabled during checks. Nothing automatically installs dependencies, regenerates lockfiles, or runs migrations. Review those changes separately. Unsaved buffers, external state, and runtime behavior aren’t rolled back.

Trusted analyzers add `STRUCTURAL` dependency evidence to `impact` and `undo`. The Go analyzer uses the local toolchain and module cache with cgo disabled; review missing-package notices. TypeScript and Python use heuristics for single-line named imports of local declarations, including aliases. They don’t handle arbitrary re-exports, dynamic imports, or multiline syntax. `--confirm-structural` accepts the risk of leaving a named dependent in place; `--cascade` includes it instead. Neither bypasses text conflicts or intersecting `unowned` edits. Runtime hints are advisory, and no evidence isn’t proof of independence.

## Working-tree limits, recovery, and retention

Save files, pause other writers, and finish merges, rebases, or cherry-picks before applying a rollback. Affected paths must not be staged. Sparse checkouts, submodules, Git LFS, custom merge drivers, and symlink mutations are unsupported. Snapshots record file contents and the Git executable bit, not ACLs, extended attributes, timestamps, or empty directories. Recreated files have owner-only permissions (`0600` or `0700`). The metadata and checkout must support same-filesystem atomic replacement.

Automatic changes to `.gitignore`, `.undoanythingignore`, and `.gitattributes` are blocked, as are transitions from omitted file images and results that would be ignored or oversized. Only digests of omitted paths are kept; restore those files manually. `HEAD` movement is detected via boundary IDs and, where available, changes in the file-based `HEAD` reflog size. Without a reflog, moving away and back between snapshots can go undetected.

`undoanything recover --status` reports an interrupted transaction or the immediately preceding rollback checkpoint, if retained. `undoanything recover --restore` validates expected file images and restores the pre-operation tree and ownership state. If it refuses because of external edits, preserve and reconcile those edits before retrying. Don’t delete the journal by hand. UndoAnything’s lock cannot stop an unrelated editor from writing between a hash check and a rename.

Worktree-local metadata lives at `$(git rev-parse --absolute-git-dir)/undoanything/metadata.db`. `undoanything gc --dry-run` previews expired private pins, bundles, and caches; `undoanything gc` removes them after the retention interval (30 days by default). Active segments, the current boundary, required redo objects, and the append-only operation log remain. Unpinning does not securely erase Git objects.

## Development

```sh
CGO_ENABLED=0 go test -count=1 ./...
go vet ./...
go test -run '^$' -fuzz=FuzzFootprint -fuzztime=10s ./internal/engine
```

[Benchmarks and reproduction](eval/REPORT.md) · [Prior art and design decision](docs/adr/0001-selective-rollback.md)
