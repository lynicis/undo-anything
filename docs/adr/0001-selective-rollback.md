# Selective rollback: evidence and design boundary

The unit of selection is a local, named series of tree transitions. This is not a claim of novelty or semantic independence.

| Prior work | What carries over | Boundary here |
| --- | --- | --- |
| [Git revert](https://git-scm.com/docs/git-revert), [merge-tree](https://git-scm.com/docs/git-merge-tree) | Reverse a patch with three-way conflict detection. `merge-tree --write-tree` produces objects without checking out conflict markers. | Prefer `revert` for isolated commits. For dirty paths we model the current tree as one side, not the index. Synthetic sibling objects give Git 2.38 an explicit base. |
| [Jujutsu backout](https://jj-vcs.github.io/jj/v0.13.0/git-comparison/) (now [revert](https://docs.jj-vcs.dev/latest/cli-reference/#jj-revert)) | Reverse revisions in reverse topological order; working-copy changes have revision identity. | No switch to a different working-copy or revision model. Interleaved segments still need explicit attribution. |
| [GitButler](https://docs.gitbutler.com/features/branch-management/commits) | Commit editing, hunk assignment and stacked work solve much of the same organization problem. | Undo here must not rebase the stack, move the user’s HEAD or update the index. |
| [Darcs](https://darcs.net/Theory/PekkaPatchTheory), [Pijul](https://pijul.org/posts/2020-12-19-partials/) | Commutation and inversion distinguish independent patches from dependent ones. Pijul changes operate on graphs. | Snapshots lack that patch identity. Impose conservative region checks; a successful text merge is not a commutation proof. |
| [Mergiraf](https://mergiraf.org/conflicts.html) | Syntax-aware merging can resolve adjacent edits to unordered constructs and detect some duplicate keys. | Do not invoke an installed merge driver implicitly. Consider escalation only if the corpus exposes material import/formatting false blocks; keep containment and verification mandatory. |
| [Azurite, Yoon et al., ICSE 2015](https://www.cs.cmu.edu/~natprog/papers/ICSE15-Azurite-v12-CameraReady.pdf) | Selective undo over editor history, including fine-grained changes and conflict resolution. | Repository boundaries trade fine-grained editor events for tool independence. Unsaved changes are invisible. |

Gate the line-merge prototype on at least 20 percentage points of clean-apply lift over plain revert with retained edits unstaged in 20–25 distinct passing Go projects. Use a committed control and an independent forward application of the retained patch. Require a retention oracle for every verified result and zero observed false cleans (stricter than the 5% target). Count resolvable blocks separately. This is a stress test of a specific workflow, not a population estimate.
