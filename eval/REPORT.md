# undo-bench: alpha decision report

**Decision: proceed with line-based inverse merging.** This measures the Phase 0 `git merge-tree` spike, not the stricter production dependency and containment policy. It is a stress sample of shared paths, not a claim that selective undo beats Git on isolated commits.

## Corpus and results

[26 trajectories](corpus.txt) from **22 Go repositories** passed baseline `go test ./...`. [Per-case results](results.jsonl) include every scored revision, accepted or blocked. The manifest gives GitHub `owner/repository` and the full final commit. The run used Git 2.54, Go 1.27.5, macOS/arm64, CGO disabled, a prepopulated module cache, and a local verification wrapper with network disabled. The verification command was `go test -buildvcs=false -count=1 -mod=readonly ./...`.

| Metric | Result |
| --- | ---: |
| Textually clean (no manual edits) | 14/26 (53.85%) |
| Plain `git revert --no-commit`, retained patch unstaged | 0/26 (0%) |
| Same revert, both patches committed | 14/26 (53.85%) |
| Clean and verified by the prototype | 13/26 (50%) |
| Verified but different from retention oracle | 0/13 (0% observed) |
| Demonstrably unnecessary blocks | 2/26 (7.69%; 2/12 blocks) |

The dirty-tree lift was **53.85 percentage points**, above the required 20. Revert had no dirty successes, so its conditional false-clean fraction is undefined; neither method produced a known false clean. The gate requires zero observed false cleans, no unscored verified results, and a passing baseline in 20–25 distinct projects. Thirteen verified cases cannot establish a population rate below 5%.

The clean `cespare/xxhash` manifest rollback failed the candidate check because Go requested module-file updates; no regeneration was run. The other xxhash pair screened out before scoring required a cgo plugin. The two demonstrated unnecessary blocks (`tidwall/gjson`, `pelletier/go-toml`) involved adjacent test additions, not imports or formatting. Ten other blocks did not have a passing independent oracle, including edits of the same error text, lines introduced by the target, and interacting `go.mod`/`go.sum` changes. They are **not proven necessary**. No measured formatting/import false-block cluster justifies a structural merge driver in this sample. Language dependency evidence is a separate feature.

## Method and replay

We inspected first-parent histories of small public Go projects, selecting adjacent non-merge changes sharing a Go source, test or module path, plus manifest pairs. Module availability at the boundaries and passing baseline suites were eligibility requirements. These are real patches replayed as ownership windows, not real-time observations of developers or a random sample. For each pinned `B`, take `A=B~1` and `P=B~2`:

1. Run the suite at `B`. In a disposable checkout at `A`, apply the binary patch `A..B` without staging and attempt to revert `A`. Repeat at committed `B` as a control.
2. Independently apply the retained `A..B` patch to `P` with `git apply --cached -C1`. If it is already present, require a clean reverse check. The resulting tree is the retention oracle; no candidate output participates in its construction.
3. Compute `Merge(base=A, ours=B, theirs=P)` with deterministic synthetic sibling objects. Run the same checks on a clean candidate; compare all Git paths, modes and blobs to the oracle. If blocked, test any available oracle to identify avoidable blocks.

Use **disposable** local clones containing each pinned revision and two ancestors. Clone each `https://github.com/OWNER/REPO.git` to `DIR/REPO`, including both `toml` and `go-toml`. The harness does not fetch dependencies or repositories. Audit the upstream code and provide a trusted absolute executable which runs the check in its current directory. Use an isolated runner with no credentials, network disabled and the required toolchain and modules already cached. A Git worktree alone is **not** a security sandbox.

```sh
go run ./eval/undo-bench -repos DIR -check /absolute/path/to/check eval/corpus.txt > replay.jsonl
go test -run '^$' -bench '^BenchmarkRepository$' -benchtime=3x ./eval
```

The benchmark exits nonzero on a missed gate. `Baseline:false` identifies unavailable suites rather than candidate failures. Inspect the per-row results, not just the aggregate, across toolchains.

## Engineering measurements

On the same macOS/arm64 host, three iterations using 10,000 files of 10,000 bytes and 100 modified files averaged **5.10 ms** process startup (`--version`), **0.927 s** warmed snapshot, **75.2 ms** for the three-way inverse and **1.072 s** for a full immediate dry-run including startup and capture. The separate three-way measurement adds an unrelated file to force a real merge and checks the expected tree and 100 affected paths. Repeating identical operations left the loose object count unchanged. These are provisional local measurements, not guaranteed latency: an earlier run took 1.869 s for capture and 2.094 s end-to-end.

The hook calls the same boundary in process. Across five paired cycles on two tiny repositories, hooked begin/switch/end averaged 80/94/80 ms versus 82/92/82 ms directly. Each recorded all five feature segments. The observed extra cost was under 50 ms, **not** a 50 ms end-to-end bound. Short-circuiting a real snapshot to meet that deadline lost events in testing.

## Static evidence

`go test -count=1 -run 'TestStructuralRecall|TestConfirmOnlyStructuralBranch' ./cmd/undoanything` exercises three labeled, disjoint-file dependencies: a Go type and method use, a TypeScript aliased named import and a Python aliased import. With no text overlap or declared edges, detection went from **0/3** without analysis to **3/3** with trusted analyzers. The fixtures require repeatable output, a default block, confirmation and cascade behavior. `go test ./internal/lang` checks shadowed names, private declarations, unrelated modules and function calls. This is fixture recall, not a population estimate or an evaluation of semantic equivalence.
