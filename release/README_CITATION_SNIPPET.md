## Architecture Highlights & Citation

[v2.0.0 release](https://github.com/Xiaobai123977/cc-gateway/releases/tag/v2.0.0) · [v0.8.2 software archive](https://doi.org/10.5281/zenodo.24788429)

- **Worktree isolation.** Each topology-bound task edits freely inside a dedicated Git worktree.
- **Topology navigation.** A fresh agent starts with a bounded view of the selected nodes, edges, neighbors and code anchors.
- **Submission and merge.** Submission checks topology debt, compatibility with the current base and declared verification. Merge validates the final candidate tree before advancing the base branch.
- **Dashboard.** The dashboard shows the architecture, the four-quadrant debt ledger, probe results and live task logs.

If you use cc-gateway in research, cite the version you ran. GitHub's **Cite this repository** menu uses [CITATION.cff](../CITATION.cff) for v2.0.0.
