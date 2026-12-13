# UndoAnything — Unified Project Specification v1.0

**A Git-native, model-agnostic, local-first selective rollback engine for software repositories.**

*Undo features, not progress.*

---

## Key Architectural Resolutions

To establish a single coherent design without redundant infrastructure or premature coupling, the following core architectural trade-offs are fixed:

| Design Axis | Adopted Decision | Rationale |
| --- | --- | --- |
| **Storage Layer** | **Git-native objects & private refs** (`refs/undoanything/*`) + pure-Go SQLite metadata in `.git/undoanything/metadata.db` | Eliminates building and maintaining a parallel content-addressable blob store, avoids repo bloat, and keeps Git as the sole object authority. |
| **Attribution Model** | **Boundary snapshots** via shadow Git index (`GIT_INDEX_FILE` + `git write-tree`), multi-segment features, gap-free `unowned` tracking, and `reattribute` | Avoids dropped events from OS file watchers (`fsnotify`), handles interleaved edits cleanly, and defers brittle vendor-specific agent hooks until post-MVP. |
| **Verification Timing** | **Pre-mutation sandbox verification** in an ephemeral detached worktree, compared against a cached baseline | Guarantees the live working tree is never mutated until verification passes, while separating preexisting test failures from rollback-induced regressions. |
| **Redo Semantics** | **Inverse of the actual undo transaction** ($U_{\text{before}}, U_{\text{after}}$), not re-application of the original feature patch | Guarantees exact round-trip identity ($C = U_{\text{after}} \implies R = U_{\text{before}}$) even when intervening edits existed, and generalizes cleanly to historical redo. |
| **Merge Strategy** | **Line-based `git merge-tree` in MVP**, empirically gated for Tree-sitter/Mergiraf structural escalation after Phase 0 | Avoids premature complexity; Phase 0 benchmarks measure whether import/formatting hotspots justify syntax-aware merging. |
| **Lockfiles & Toolchains** | **Detect and report only** (never auto-run `go mod tidy` or package managers) | Preserves strict offline determinism and avoids silent dependency-graph mutations; trusted regeneration runs only via explicit user-configured hooks. |
| **Crash Safety** | **Durable write-ahead journal + per-file hash preconditions + atomic rename** | Ordinary POSIX filesystems lack atomic multi-file writes; Git refs alone cannot guarantee crash-safe working-tree application. |

---

## 1. Problem Statement & Positioning

Modern development frequently interleaves multiple logical features—authored manually or across different coding agents—within the same uncommitted working tree and shared files. Git's native unit of reversal is the **commit**, which breaks down when work is uncommitted or spread across interleaved edits.

**UndoAnything's contract:** Reverse a developer-defined logical feature across committed and uncommitted history while preserving independent modifications, verifying candidate states before touching the live working tree, and reporting an explicit safety tier on every outcome. When changes map cleanly to isolated Git commits, UndoAnything does not claim superiority over `git revert`.

### Core Non-Goals (v1)

* Not a VCS replacement, coding agent, conversation viewer, or web dashboard.
* No mandatory LLM, API key, telemetry, or network access.
* No OS filesystem watcher daemon (`fsnotify`) in the core attribution path.
* No automatic cross-repository or external state rollback (e.g., applied SQL migrations, Terraform state).
* No claim of general semantic equivalence or proof of runtime independence.

---

## 2. Core Guarantees & Safety Tiers

Every operation enforces five invariants:

1. **G1 — Footprint Containment:** After `undo F`, paths outside $F$'s affected path set remain byte-identical ($T(p) = C(p)$), and modifications within affected paths stay confined to regions aligned with $F$'s recorded segments. Any spillover aborts with zero writes.
2. **G2 — Full Recoverability:** Before any working-tree mutation, the exact pre-operation tree is pinned under `refs/undoanything/recovery/<tx-id>`. `recover` restores it unless unexpected external writes occurred.
3. **G3 — Crash Atomicity:** A crash at any point leaves the repository fully pre-operation, fully post-operation, or in a journaled state resolvable by `recover`.
4. **G4 — Honest Result Tiers:** Every plan and execution outputs one explicit tier:

* `CLEAN_VERIFIED` — Textually clean, footprint check passed, and trusted verification checks passed in the sandbox relative to baseline. Still discloses unverified runtime blind spots.
* `CLEAN_UNVERIFIED` — Textually clean and footprint passed, but no verification command is configured or results were inconclusive. Never presented as "safe."
* `BLOCKED` — Unresolved textual conflicts, footprint violation, staged Git index conflict, or blocking dependents. Zero files written; emits a structured plan and optional machine-readable conflict bundle.
* `FAILED_VERIFY` — Textually clean, but the candidate introduced a build or test regression relative to baseline. Zero files written unless explicitly overridden with `--force` (flagged in the op log).

1. **G5 — Determinism:** Identical repository trees, metadata, configuration, and algorithm version produce byte-identical plans and outputs (sorted paths, no map-order dependence, no wall-clock branching).

---

## 3. Data Model & Storage Architecture

### 3.1 Git-Native Storage

* **Requirement:** Git version 2.38 or newer (for `git merge-tree --write-tree`), invoked through a thin, version-checked `gitx` adapter (no `libgit2`, no `cgo`).
* **Snapshots:** Captured via a temporary index (`GIT_INDEX_FILE`) and `git write-tree` over tracked files plus non-ignored untracked files. Pinned under `refs/undoanything/snap/<id>` so Git garbage collection never prunes active history.
* **Recovery Checkpoints:** Pinned under `refs/undoanything/recovery/<tx-id>`.
* **Metadata Store:** Pure-Go SQLite database at `.git/undoanything/metadata.db` (outside the tracked working tree), storing features, segments, footprints, declared dependencies, verification results, and an append-only operation log.
* **Configuration:** `.undoanything/config.toml` (explicitly excluded from snapshot attribution where appropriate; executable verification commands require local trust approval outside untrusted repo contents).

### 3.2 Domain Entities

A repository snapshot maps normalized repository-relative paths to immutable Git entries:

$$S: P \to E \cup \{\bot\}, \qquad E = (h, m, t)$$

where $h$ is the Git blob OID, $m$ is file mode, $t$ is entry type (regular file or absent $\bot$), and unsupported filesystem objects are excluded or rejected.

* **Segment:** $\Delta = (\text{feature\_id}, \text{seq}, S_{\text{pre}}, S_{\text{post}}, \text{head\_start}, \text{head\_end}, \text{flags})$. Reopening a feature appends a new segment. If `HEAD` changes inside a segment, the segment is marked `TAINTED` and requires explicit confirmation to undo.
* **Gap-Free Ownership (`unowned`):** Any diff between one segment's $S_{\text{post}}$ and the next segment's $S_{\text{pre}}$ is automatically recorded as an `unowned` segment. No working-tree byte goes untracked; `unowned` segments cannot be undone directly but act as blocking dependents if they intersect a target feature's footprint.
* **Feature:** Ordered list of segments $F = (\Delta_1, \dots, \Delta_n)$, state (`OPEN`, `CLOSED`, `UNDONE`, `UNDONE_STALE`, `TAINTED`), declared dependencies, and optional free-text provenance label.
* **Footprint:** Per segment, the set of affected paths, pre/post line ranges, and structural flags (create, delete, rename, mode change, binary).
* **Operation Log:** Append-only tree of `begin`, `end`, `undo`, `redo`, `reattribute`, and `recover` transactions with pre/post tree OIDs.

---

## 4. Rollback, Redo & Verification Algorithms

### 4.1 Selective Undo Pipeline

Executing `undoanything undo <feature>` (`--dry-run`, `--cascade`, `--export-conflict-bundle`, `--json`) runs an 8-stage pipeline:

1. **Preflight & Lock:** Acquire exclusive repository lock; abort if an incomplete recovery journal exists or Git is in an active merge, rebase, or cherry-pick. Capture current snapshot $C$ and inspect the Git index. Block (`INDEX_CONFLICT`) if any path in $F$'s footprint has staged changes.
2. **Dependent & Conflict Discovery:** Collect $F$'s segments and footprints. Find all subsequent segments (from other features or `unowned`) that overlap $F$'s post-image regions expanded by $k$ context lines (default $k=3$), modify a file $F$ created/renamed, or match declared/static dependencies.

* Without `--cascade`: emit `BLOCKED` with the dependency graph and proposed cascade plan.
* With `--cascade`: compute transitive closure (identifying strongly connected cycles) and order dependent features newest-first. Intersecting `unowned` segments always block.

1. **In-Memory Inverse Merge:** Starting with $T_n = C$, iterate through target segments newest-first:

$$T_{i-1} = \operatorname{Merge}_3(\text{base}=S_{i,\text{post}},\, \text{ours}=T_i,\, \text{theirs}=S_{i,\text{pre}})$$

executed in memory via `git merge-tree --write-tree` with strict per-file rules:

* $C = S_{\text{post}}$: restore $S_{\text{pre}}$ directly.
* $C = S_{\text{pre}}$: preserve $C$ and emit `ALREADY_REVERSED` notice.
* Target-created file modified later, target-deleted file recreated incompatibly, binary divergence, type mismatch, or lockfile/migration conflicts: emit structured conflict code and halt.

1. **Footprint Check (G1):** Validate $\operatorname{Diff}(C, T_0)$ against $F$'s allowed path set and aligned edit regions. Abort on unexpected spillover.
2. **Baseline & Sandbox Verification:** Materialize $T_0$ into an ephemeral detached worktree (`.git/undoanything/sandbox/<tx-id>`). Run developer-trusted verification commands (`argv` arrays, timeout-bounded) against $T_0$ and compare against cached baseline results for $C$.

* Baseline passes + Candidate fails $\implies$ `FAILED_VERIFY` (records a `DEMONSTRATED` dependency edge; live tree untouched).
* Baseline fails on the same check $\implies$ clearly report preexisting failure vs. new regression.

1. **Dry-Run / Conflict Handoff Exit:** On `--dry-run`, `BLOCKED`, or `FAILED_VERIFY`, leave the live working tree completely untouched. Output human-readable or `--json` plan; if `--export-conflict-bundle` is set on a blocked/failed run, emit a minimal JSON payload containing only the conflicting hunks/symbols, original feature slice, and compiler/test diagnostics for manual resolution or external-tool handoff.
2. **Journaled Atomic Apply:**

* Pin $C$ under `refs/undoanything/recovery/<tx-id>`.
* Write durable transaction journal listing $C$, $T_0$, and expected old/new blob OIDs for every affected path.
* For each affected path, verify the live on-disk hash still equals the expected pre-image OID immediately before writing (detects concurrent external edits).
* Write to temp file, `fsync`, and atomic `rename` (or validated removal).
* Verify resulting working-tree hash equals $T_0$, mark journal committed, record $(U_{\text{before}}=C,\, U_{\text{after}}=T_0)$ in the op log, and release lock.

1. **Cleanup & Report:** Remove ephemeral sandbox worktree and print result tier, affected files, verification summary, and checkpoint ID.

### 4.2 Undo & Redo Semantics

Redo reverses the **actual recorded undo transaction** $(U_{\text{before}}, U_{\text{after}})$ rather than naively reapplying $F$'s original patch:

* **MVP Immediate Redo ($C = U_{\text{after}}$):** Restores $U_{\text{before}}$ verbatim through the journaled transaction engine, guaranteeing exact round-trip identity.
* **Historical Redo ($C \neq U_{\text{after}}$, post-MVP):**

$$R_{\text{redo}} = \operatorname{Merge}_3(\text{base}=U_{\text{after}},\, \text{ours}=C,\, \text{theirs}=U_{\text{before}})$$

subject to the exact same conflict, footprint, and sandbox verification gates. If post-undo edits intersect $F$'s footprint, $F$ transitions to `UNDONE_STALE`.

### 4.3 Structured Conflict Taxonomy

All blocking conditions return typed domain codes rather than unstructured strings:

| Code | Condition |
| --- | --- |
| `TEXT_OVERLAP` | Incompatible overlapping textual edits |
| `AMBIGUOUS_CONTEXT` | Duplicate context lines prevent unambiguous alignment |
| `MODIFIED_CREATED_FILE` | File created by target feature was modified later |
| `RECREATED_DELETED_FILE` | File deleted by target feature was recreated later |
| `BINARY_DIVERGENCE` | Subsequent modification to a binary file (atomic whole-file rule) |
| `ARTIFACT_NON_COMMUTATIVE` | Lockfile, manifest, or ordered migration interaction |
| `PATH_COLLISION` / `TYPE_MISMATCH` | Filesystem path collision, symlink, or mode/type incompatibility |
| `INDEX_CONFLICT` | Staged Git changes exist in affected paths |
| `STALE_PLAN` / `CONCURRENT_WRITE` | Working tree changed between planning and apply |
| `DEPENDENCY_BLOCK` | Declared, demonstrated, structural, or `unowned` blocker |
| `UNSUPPORTED_STATE` | Active merge/rebase/cherry-pick, or unsupported repo condition |

---

## 5. Dependency Evidence Model

Dependencies are directed, evidence-bearing edges (`C -> B` means changes in `C` interact with `B`). Confidence is classified by evidence source—never fabricated as calibrated probabilities:

| Evidence Tier | Source | Default Rollback Behavior |
| --- | --- | --- |
| `DECLARED` | Explicit developer link (`undoanything depend`) | Hard block (eligible for `--cascade`) |
| `DEMONSTRATED` | Sandbox build/test failed on candidate while passing baseline | Hard block (`FAILED_VERIFY`) |
| `STRUCTURAL` | Post-MVP language adapter (`go/packages`, `go/types` symbol/type reference) | Blocking warning (confirmable or `--cascade`) |
| `OVERLAP` | Textual region intersection ($\pm k$ context lines) or file create/rename | Hard block unless cleanly merged or cascaded |
| `RUNTIME_RISK` | Heuristics (`init()`, reflection, env vars, untyped context keys, SQL migrations) | Advisory warning; explicitly flagged as unverified |

Absence of detected edges is always reported as **"no dependency evidence found,"** never **"proven independent."**

---

## 6. Developer CLI Experience

Core command surface (all inspection/planning commands support `--json`):

```text
undoanything init                               # Initialize .git/undoanything/ & verify Git >= 2.38
undoanything begin <feature>                    # Snapshot pre-state & open segment (one per worktree)
undoanything switch <feature>                   # Close active segment & open another atomically
undoanything end                                # Snapshot post-state, compute footprint, close segment
undoanything status                             # Show active feature, unowned diff, and pending journals
undoanything list | show <feature> | diff <f>   # Inspect recorded features and segments
undoanything reattribute                        # Move hunks between segments / unowned (add -p style)
undoanything depend <f1> --on <f2>              # Declare explicit dependency edge
undoanything impact <feature>                   # Report evidence-tiered dependency blast radius
undoanything undo <feature> [--dry-run] [--cascade] [--export-conflict-bundle]
undoanything apply <plan-id>                    # Apply a previously validated non-stale plan
undoanything redo <feature>                     # Reintroduce changes removed by an undo transaction
undoanything history | recover [--status|--restore] | gc

```

* **Parallel Work Rule:** One active feature window per working tree; developers running parallel coding agents use standard `git worktree` checkouts.
* **Agent Hook Shims (Post-MVP):** Once the core engine passes alpha gates, a thin `< 50ms` fail-open shim (`undoanything hook`) can wrap `begin`/`end`/`switch` for external coding agent lifecycles without coupling the core domain to any vendor API.

---

## 7. Security, Git Compatibility & Platform Scope

| Threat / Condition | Mitigation / MVP Policy |
| --- | --- |
| **Untrusted repo config / Command injection** | Verification commands execute via `argv` arrays (no shell interpolation) and require explicit local developer trust approval before first run. |
| **Path traversal & symlink escape** | Validate normalized repo-relative paths; reject symlink mutation and traversal outside working-tree root. |
| **Secret retention** | Honor `.gitignore` + `.undoanythingignore`; skip files above configurable size cap (default 5 MB); document clearly that untracked non-ignored secrets enter local `.git` objects until `gc` expiry (default 30 days). |
| **Concurrent external writes** | Exclusive tool lock + quiescence requirement + per-file pre-write OID check + post-apply tree hash check. Unsaved editor buffers are documented as outside tool visibility. |
| **Git history safety** | Never execute `git reset --hard`, `git clean -fd`, or `git checkout -- .`. Never stage, commit, stash, or rewrite Git history. |
| **Git compatibility** | Supports clean trees, unstaged edits, non-ignored untracked files, and committed features. Blocks on staged changes in affected paths, unresolved merges, active rebases, and cherry-picks. Defers sparse checkout, submodules, and Git LFS. |
| **Platforms** | Linux and macOS for v0.x; Windows deferred pending atomic rename, file-locking, permissions, and case-insensitive collision validation. |

---

## 8. Architecture & Technology Stack

Modular monolith in Go with strict domain isolation (core engine has zero dependencies on CLI, SQLite, filesystem I/O, or network):

```text
undoanything/
├── cmd/undoanything/        # CLI entrypoint (Cobra / lightweight CLI)
├── internal/
│   ├── domain/              # Pure snapshots, segments, footprints, conflict types
│   ├── engine/              # Pure deterministic planner, footprint check, dependency graph
│   ├── gitx/                # Version-checked Git CLI plumbing wrapper (no cgo/libgit2)
│   ├── store/               # Pure-Go SQLite metadata & migrations
│   ├── sandbox/             # Ephemeral detached worktree & trusted command verifier
│   ├── tx/                  # Locking, write-ahead journal, atomic file apply, crash recovery
│   └── lang/                # LanguageAnalyzer interface (Go go/packages + go/types in Phase 3)
├── eval/                    # undo-bench corpus harness & adversarial fixtures
└── docs/adr/                # Architecture Decision Records

```

### Provisional Engineering Targets (To Be Benchmarked)

On a 10,000-file (100 MB) repository with a 100-file feature:

* Snapshot capture (with Git stat cache): under 1–2 seconds.
* Rollback planning (in-memory `merge-tree`): under 2 seconds.
* CLI startup: under 250 milliseconds.
* Blob duplication for identical content: zero (delegated to Git object store).

---

## 9. Empirical Evaluation & Phased Roadmap

### Phase 0: Research & Go/No-Go Harness (Weeks 1–2)

Before building production CLI or SQLite infrastructure, validate the core hypothesis empirically:

* **Prior-Art Audit:** Evaluate `git revert`/`merge-tree`, Jujutsu (`jj backout`), GitButler, Darcs/Pijul commutation, Mergiraf syntax-aware merge, and Azurite selective undo. Make no novelty claims until complete.
* **Benchmark Harness (`undo-bench`):** 20–25 open-source Go repositories with passing test suites. Replay real interleaved/uncommitted multi-feature trajectories (with shared-file edits, `go.mod`, and tests) and measure:

1. **Clean Undo Rate** (applied with zero manual edits)
2. **`CLEAN_VERIFIED` Rate**
3. **False-Clean Rate** (headline safety metric: reported `CLEAN_VERIFIED` yet breaks retained features — target **less than 5%**, trending toward 0%)
4. **Unnecessary Block Rate** (separating import/formatting hotspot false conflicts from true overlaps)

* **Go/No-Go Decision Gate:** Prototype segment-based `merge-tree` undo must beat plain `git revert` on interleaved/uncommitted trajectories by at least 20 percentage points of clean-apply rate without elevating false-clean rate. If formatting/import hotspots cause a material share of false conflicts, schedule Tree-sitter/Mergiraf structural escalation for Phase 2; otherwise keep line-based merging.

### Implementation Milestones (Acceptance-Gated)

| Phase | Timeline | Scope & Deliverables | Exit Gate |
| --- | --- | --- | --- |
| **Phase 0** | Weeks 1–2 | Prior-art audit, `undo-bench` corpus, pure `merge-tree` undo spike, conflict taxonomy | Pass Go/No-Go thresholds; data-backed decision on structural merge |
| **Phase 1** | Weeks 3–6 | `gitx` plumbing, `refs/undoanything/*`, SQLite store, `init`/`begin`/`end`/`switch`/`status`/`reattribute`, `unowned` segments, footprints, dry-run undo/redo, property tests (P1–P6) | Zero Git split-brain across rebase/stash; all property tests pass |
| **Phase 2** | Weeks 7–9 | Ephemeral worktree verification sandbox, baseline comparison, G4 tiers, write-ahead journal & `recover`, `--cascade`, `--export-conflict-bundle`, optional hotspot/structural merge (if triggered by Phase 0) | 100% recovery across fault-injection suite; zero false-clean on adversarial fixtures |
| **Phase 3** | Weeks 10–12 | Hardened CLI (`--json`), security audit (path traversal, symlinks, command trust), docs, published `undo-bench` report, **Public Alpha (v0.1)** | End-to-end 3-feature overlapping undo/verify/redo + crash-recovery CI gate passes |
| **Phase 4** | Weeks 13–18+ | Go semantic analyzer (`go/packages`, `go/types` for `STRUCTURAL` evidence), historical redo, optional fail-open agent hook shims (`undoanything hook`), TypeScript/Python analyzer plugins | Measurable recall gain on static coupling without breaking offline determinism |

### Mandatory Release Test Suite

* **Property Tests:** Immediate undo identity ($\operatorname{Undo}(B, A, A) = B$), idempotency ($\operatorname{Undo}(B, A, B) = B$), undo-then-redo identity, order independence for disjoint footprints, G1 footprint preservation under fuzzing, byte-level determinism.
* **Adversarial & Fault-Injection Tests:** Overlapping same-line edits, duplicate context lines, import/`go.mod` hotspots, rename+edit, delete+recreate, binary/mode/CRLF changes, mid-window `git rebase`, preexisting failing tests, path traversal/symlink escapes, concurrent external write during apply, and simulated process crash at every journal step.
