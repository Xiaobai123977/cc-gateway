# cc-gateway v2.0.1

## 中文

> `v2.0.1` 是 v2.0 架构的完整源码与文档对齐归档版，同步纳入了更新后的双语 README、Schema、示例、`CITATION.cff`、`.zenodo.json` 元数据以及源码内置版本号（`2.0.1`）。

### 核心变更

- **工作树自由 + `worker submit` 自检防火墙**：移除事前文件范围 Hook、`worker explain`、`dispositions` 与 `skip_verify`。子代理可在自己的 Git Worktree 内自由跨模块编辑，并通过 `--disallowedTools mcp__cc-gateway__*` 禁止递归调用网关 MCP；交差前由 `worker submit` 原地拦截新增债务、断锚点、测试失败与最新基准冲突。
- **统一四象限债务账本与单调防腐门禁**：统一磁盘工作树与不可变 Git 提交的债务扫描规则，跟踪 `unowned_file`、`unreachable_file`、`overlapping_owner`、`missing_anchor_file`、`missing_anchor_symbol`、`missing_dep_manifest` 六类客观债务；合入强制满足 `Debt(T_final) ⊆ Debt(T_base)` 且本次改动生产文件零残留债，让存量老仓库也能平滑接入逐步减债。
- **无锁 CAS 最终候选树合入**：基准未前进时自动复用同树、同基准、同计划与同工具链环境的通过回执；基准前进时在最终合并候选树（`T_final`）上于仓库锁外重查债务并执行声明测试，推进分支前同时核对基准引用与任务树哈希。
- **纯 JSON 分片拓扑与实时源码坐标**：统一为 `.cc-topology/` 纯 JSON 目录布局（`topology.json`、`leaves/*.json`、`dependencies.json`、`probe.json`），移除 YAML、旧单文件格式和落盘行号；`topology` 节点详情与反查直接从当前源码实时计算符号行区间。
- **极简三面板仪表盘**：收敛为「架构全景（两级模块 + 子树实测聚合）」、「四象限债务账本」与「SSE 任务与验收日志」三个面板，零外部依赖随单二进制内嵌分发。
- **固定五项 MCP 工具**：`tools/list` 固定返回 `topology`、`worker`、`wait`、`verify`、`merge`；`wait` 上报本轮 `Read` 去重数 `files_read`、`touched_modules`、`resolved_debt_count` 与 `probe_updated`。

### 从 v0.9.x 升级的破坏性变更

- 不再加载 `.cc-topology.json` / `.cc-topology.yaml` 旧单文件格式，也不再接受锚点中的 `lines` 字段；请迁移至 `.cc-topology/` 纯 JSON 分片布局。
- 移除 `worker explain`、`dispositions`、`skip_verify` 以及 `Contract.AllowedPaths` / `OtherShards`；验收策略变更统一通过 `approve_verify_change` 绑定目标 `tree_hash` 审批。
- 移除内嵌前端旧画布图例（`Legend`）与 `WebProjection` 接口，改由两层 `Overview` 与四象限 `coverage` 接口驱动。

### 下载与校验

发行包包含 Windows x64（`cc-gateway.exe`）、Linux x64（`cc-gateway-linux-amd64`）与 Linux ARM64（`cc-gateway-linux-arm64`）单文件产物，请使用 `SHA256SUMS` 校验完整性。[v2.0.1 下载](https://github.com/Xiaobai123977/cc-gateway/releases/tag/v2.0.1) · [Zenodo 软件归档（Concept DOI）](https://doi.org/10.5281/zenodo.24718046)

---

## English

> `v2.0.1` archives the complete v2.0 codebase together with the synchronized bilingual READMEs, cleaned JSON schemas and example, updated `CITATION.cff` / `.zenodo.json` metadata, and source `Version = "2.0.1"`.

### Highlights

- **Free worktree edits + `worker submit` firewall:** Removed pre-edit file-scope hooks, `worker explain`, `dispositions`, and `skip_verify`. Workers refactor freely across modules inside their Git worktree while recursive gateway MCP calls are disabled (`--disallowedTools mcp__cc-gateway__*`). Before handoff, `worker submit` catches new debt, broken anchors, failing verification steps, and conflicts with the latest base inline.
- **Unified four-quadrant debt ledger & monotonic anti-rot gate:** Disk worktrees and immutable Git commits share one scanner tracking six objective debt kinds (`unowned_file`, `unreachable_file`, `overlapping_owner`, `missing_anchor_file`, `missing_anchor_symbol`, `missing_dep_manifest`). Merges enforce `Debt(T_final) ⊆ Debt(T_base)` plus zero residual debt on touched production files, allowing incremental adoption on legacy repositories.
- **Lock-free CAS final-tree merge:** Passing verification receipts are reused when tree, base, effective plan, and toolchain match. When the base branch advances, `merge` scans debt and runs declared tests on the final combined candidate (`T_final`) outside the repository lock and verifies both refs before publishing.
- **Pure JSON sharded topology & live line spans:** Standardized on `.cc-topology/` (`topology.json`, `leaves/*.json`, `dependencies.json`, `probe.json`), removing YAML, legacy single-file layouts, and persisted line numbers. Node and lookup queries project live symbol line spans directly from source.
- **Minimal 3-panel embedded dashboard:** Converged into Architecture Overview (two-level modules with rolled-up subtree probes), Four-Quadrant Debt Ledger, and live SSE Tasks & Verification Logs with zero external dependencies.
- **Fixed five MCP tools:** `topology`, `worker`, `wait`, `verify`, and `merge`, with `files_read`, `touched_modules`, `resolved_debt_count`, and `probe_updated` surfaced in submission summaries.

### Breaking Changes from v0.9.x

- Legacy single-file `.cc-topology.json` / `.cc-topology.yaml` formats and persisted anchor `lines` are removed; migrate to the `.cc-topology/` JSON shard layout.
- Removed `worker explain`, `dispositions`, `skip_verify`, and `Contract.AllowedPaths` / `OtherShards`; verification policy changes now require explicit `approve_verify_change` bound to the exact `tree_hash`.
- Removed legacy dashboard canvas `Legend` and `WebProjection` in favor of two-level `Overview` and paginated four-quadrant `coverage`.

### Downloads & Verification

The release ships single-file binaries for Windows x64 (`cc-gateway.exe`), Linux x64 (`cc-gateway-linux-amd64`), and Linux ARM64 (`cc-gateway-linux-arm64`). Verify downloads against `SHA256SUMS`. [v2.0.1 downloads](https://github.com/Xiaobai123977/cc-gateway/releases/tag/v2.0.1) · [Zenodo archive (Concept DOI)](https://doi.org/10.5281/zenodo.24718046)
