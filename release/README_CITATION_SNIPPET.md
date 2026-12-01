## Architecture Highlights & Citation

[![Zenodo release DOI](https://zenodo.org/badge/DOI/10.5281/zenodo.24718047.svg)](https://doi.org/10.5281/zenodo.24718047)

- **Isolated edits, serialized merges.** Each topology-bound task edits a dedicated Git worktree. The local pull request checks the original write scope, code anchors and required tests by default. The gateway serializes merges and rolls back conflicts before they reach the base branch.
- **Stateless dispatch.** `BuildNodeContext` gives a fresh agent the selected subtree, incident edges, neighbor summaries and allowed paths. The agent can locate the implementation and check its interfaces without the parent conversation.
- **Reviewable gaps.** Broken anchors and failed required tests block integration. Three non-blocking warnings identify a possible missing flow (`flow_dead_end`), an uncovered companion file (`unclaimed_sibling_file`) or a missing probe declaration (`missing_dynamic_probe`).
- **A topology that evolves with the code.** Maintainers declare each connection once. The engine derives higher-level views from the top-level edge list, and the local merge gate checks the combined topology before commit.

If you use cc-gateway or its orchestration method in research, cite the version you ran. The DOI badge opens the archived release, where you can export a BibTeX citation. GitHub's **Cite this repository** menu reads the same authors and title from [CITATION.cff](./CITATION.cff).
