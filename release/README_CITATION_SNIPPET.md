## Architecture Highlights & Citation

[Latest Zenodo archive (Concept DOI)](https://doi.org/10.5281/zenodo.24718046) · [v2.0.3 release](https://github.com/Xiaobai123977/cc-gateway/releases/tag/v2.0.3) · [v2.0.0 archive](https://doi.org/10.5281/zenodo.24887629) · [Architecture whitepaper](https://doi.org/10.5281/zenodo.24719357)

- **Free worktree isolation.** Each topology-bound task edits freely across modules inside a dedicated Git worktree, with recursive gateway MCP calls disabled.
- **Bounded topology navigation.** A fresh worker starts with a budgeted view of its bound nodes, edges, neighbors, code anchors, shard paths, and inherited dependencies instead of a parent chat transcript.
- **Monotonic anti-rot debt gate & CAS merge.** `worker submit` catches new debt, broken anchors, failing verification, and base conflicts inline; `merge` enforces `Debt(T_final) ⊆ Debt(T_base)` and validates the final candidate tree outside the repository lock before advancing the base branch.
- **Embedded 3-panel dashboard.** Inspect the two-level architecture overview (with rolled-up subtree probes), paginated four-quadrant debt ledger, and live SSE task verification logs in one self-contained binary.

If you use cc-gateway in research, cite the release you ran. GitHub's **Cite this repository** menu uses [CITATION.cff](../CITATION.cff) (`v2.0.3`, Concept DOI `10.5281/zenodo.24718046`).
