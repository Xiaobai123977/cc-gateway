# cc-gateway v2.0.3

## 中文

> `v2.0.3` 聚合了 `v2.0.2` 与 `v2.0.3` 两轮实证驱动迭代：将硬阻断门禁严格收敛至零误报客观缺陷、补全自包含的拓扑 `schema` 协议说明与交差收口纪律，并在 `fatedier/frp` 与真实多语言仓库上验证了零跨仓偷看、零误报与稳定负治理税。

### 相对 v2.0.1 的核心改进

- **零误报硬门禁公理（Hard Gate vs Advisory Ledger）**：将 `worker submit` 与 `merge` 的硬阻断范围严格收口至数学确定的缺陷（`unowned_file`、`overlapping_owner`、`missing_anchor_file`、`missing_dep_manifest`，以及经 Go AST 确认的 `missing_anchor_symbol`）。静态 `unreachable_file` 与非 Go 语言符号缺失降级为四象限账本中的建议型发现，消除 Vue/Vite 路径别名、动态 AudioWorklet 入口等多语言项目中的假阳性阻断，并移除 200+ 行冗余启发式诊断扫描代码。
- **自包含 `topology(mode="schema")` 协议手册**：将 4 个分片文件格式、`DisallowUnknownFields` 约束、`coverage` 四象限与排除规则、以及无参 `worker submit` 用法一次性内置到 `schema` 输出中，子代理无需试错或翻阅网关源码即可一次写对合法拓扑。
- **交差收口纪律与验收稳健性**：`worker submit` 通过后明确指示子代理立即停止编辑并返回精简摘要，杜绝过关后的冗余翻改；完善 `probe.json` 校验与 `verify` / `review` 候选树复核边界。
- **实证表现（`fatedier/frp@7ec6ac82` Arm B-Stateful T1–T3）**：相对洁净单体 Codex 基线实现 **`0.705×` 主调用费用（谷时 `-29.5%`，2×峰时仍 `-16.0%`）**，主控峰值上下文 `56.8K`，全链路 0 偷看、0 压缩、0 残留。

### 下载与校验

发行包包含 Windows x64（`cc-gateway.exe`）、Linux x64（`cc-gateway-linux-amd64`）与 Linux ARM64（`cc-gateway-linux-arm64`）单文件产物，请使用 `SHA256SUMS` 校验完整性。[v2.0.3 下载](https://github.com/Xiaobai123977/cc-gateway/releases/tag/v2.0.3) · [Zenodo 软件归档（Concept DOI）](https://doi.org/10.5281/zenodo.24718046)

---

## English

> `v2.0.3` consolidates the `v2.0.2` and `v2.0.3` empirical iterations: tightening hard merge blockers to zero-false-positive objective defects, making `topology(mode="schema")` fully self-contained, enforcing crisp post-submit handoff discipline, and validating zero snooping and negative governance overhead on `fatedier/frp` and real polyglot repositories.

### Highlights since v2.0.1

- **Zero-false-positive hard gate (Hard Blockers vs Advisory Ledger):** `worker submit` and `merge` now hard-block only on mathematically certain findings (`unowned_file`, `overlapping_owner`, `missing_anchor_file`, `missing_dep_manifest`, and Go AST-confirmed `missing_anchor_symbol`). Static `unreachable_file` findings and non-Go symbol misses remain visible in the four-quadrant ledger as advisory diagnostics rather than false-blocking polyglot setups (e.g., Vue/Vite aliases or dynamic AudioWorklet entries), removing 200+ lines of redundant heuristic diagnostic code.
- **Self-contained `topology(mode="schema")` contract:** Embedded exact field schemas (`DisallowUnknownFields`), shard layouts, `coverage` quadrant/exclusion rules, and zero-argument `worker submit` usage directly in `schema` output, eliminating agent schema guesswork and external source snooping.
- **Post-submit handoff discipline & verification fixes:** Accepted `worker submit` responses instruct workers to stop editing and report immediately; refined `probe.json` validation and candidate-tree verification/review handling.
- **Empirical benchmark (`fatedier/frp@7ec6ac82`, Arm B-Stateful T1–T3):** Achieved **`0.705×` main cost vs monolithic Codex (`-29.5%` off-peak, `-16.0%` at 2× peak)** with `56.8K` peak orchestrator context, zero snooping, zero compactions, and zero worktree leaks.

### Downloads & Verification

The release ships single-file binaries for Windows x64 (`cc-gateway.exe`), Linux x64 (`cc-gateway-linux-amd64`), and Linux ARM64 (`cc-gateway-linux-arm64`). Verify downloads against `SHA256SUMS`. [v2.0.3 downloads](https://github.com/Xiaobai123977/cc-gateway/releases/tag/v2.0.3) · [Zenodo archive (Concept DOI)](https://doi.org/10.5281/zenodo.24718046)
