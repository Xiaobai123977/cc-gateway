# cc-gateway · v0.8.1

**首个学术归档版 / First scholarly archive release** · 2026-12-01

本版新增学术引用和归档元数据。软件源码与可执行文件沿用 v0.8.0。
This release adds citation and archival metadata. The software source and binaries are identical to v0.8.0.

## 中文

cc-gateway 让多个编码 Agent 在一个仓库里同时开发，并让每次进入基准分支的变更都可追溯到一次本地审查。MCP 提供标准工具调用接口。

1. **并行编辑，串行合入。** 绑定拓扑节点的任务在独立 Git Worktree 和分支中编辑文件。网关对同一仓库的合入加锁，以任务基准提交中声明的路径核对完整改动，并按默认流程在任务树上运行必需的验收步骤。只有代码树和验收计划均匹配时才复用通过回执。网关在冲突时中止合并，返回冲突文件，基准分支保留原提交。
2. **从拓扑派发给无状态 Agent。** `BuildNodeContext` 从基准提交提取所选节点及其子树、关联边、邻居摘要和允许修改的路径。新 Agent 从文件与符号锚点找到实现，从边上读出请求和返回约定，接手时无需重放主 Agent 的对话历史。
3. **硬门禁拦错，软警告指出缺口。** 越界、无效拓扑、失效锚点或必需测试失败会阻止合入。审查报告另列出三个非阻断提示。`flow_dead_end` 提醒核对只有流入的非终点叶节点；`unclaimed_sibling_file` 指出锚点旁尚未覆盖的同名配套文件；`missing_dynamic_probe` 提醒补充动态模块的实测记录或无法实测的原因。
4. **一条连线维护一次。** 维护者在顶层 `edges` 声明实际端点，`ProjectLevel` 将端点映射到可见祖先，按图层和方向汇总，并保留底层连线供追查。例如，重命名锚定符号会使旧锚点校验失败，需在同一变更中恢复代码与契约的一致性。合并暂存后，门禁再检查组合后的拓扑，随后才生成合并提交。

**单文件分发。** Windows x64 的 `cc-gateway.exe` 内置托盘和浏览器仪表盘。Linux amd64、arm64 各提供一个内嵌仪表盘的静态二进制。派发任务使用本机已登录的 Claude Code CLI，隔离与本地合入使用 Git。

## English

cc-gateway lets coding agents edit one repository concurrently. Each change that reaches the base branch through a local pull request has a reviewable history. MCP provides the standard tool interface.

1. **Parallel edits, serialized merges.** Each topology-bound task edits its own Git worktree and branch. Under a per-repository lock, the gateway checks the full diff against paths declared at the task's base commit. By default, it runs the required acceptance steps on the task tree. A passing result is reusable only for the same tree and verification plan. On conflict, the gateway aborts the merge, reports the affected files and leaves the base branch at its previous commit.
2. **Dispatch from the topology.** `BuildNodeContext` extracts the selected subtree, incident edges, neighbor summaries and allowed paths from the base commit. A fresh agent uses file and symbol anchors to locate the implementation and edge labels to understand request and return contracts, without replaying the parent conversation.
3. **Blocking checks and actionable warnings.** Out-of-scope edits, invalid topology, broken anchors and failed required tests block the merge. Three advisory codes guide review. `flow_dead_end` marks a nonterminal leaf with incoming flow only. `unclaimed_sibling_file` identifies an uncovered companion file beside an anchor. `missing_dynamic_probe` asks for a probe result or a reason the behavior could not be tested.
4. **Declare each connection once.** Maintainers record concrete endpoints in the top-level `edges` list. `ProjectLevel` maps endpoints to visible ancestors, groups connections by layer and direction, and preserves the underlying edges for inspection. Renaming an anchored symbol, for example, breaks the old anchor until code and contract agree again. The gate validates the combined topology before writing the merge commit.

**Single-file distribution.** The Windows x64 executable includes the system tray and browser dashboard. Linux amd64 and arm64 each have a static binary with the dashboard embedded. Task execution uses a locally authenticated Claude Code CLI. Isolation and local merges use Git.

## 仓库拓扑快照 / Repository topology

| 计数对象 / Measure | 数量 / Count |
| --- | ---: |
| 运行模块 / Runtime nodes (`service`) | 24 |
| 状态存储 / Storage nodes (`store`) | 5 |
| 外部角色 / External actors (`external`) | 4 |
| 全部节点 / All nodes | 33 |
| 顶层声明的连线 / Declared edges | 42 |

递归统计发布标签中 `.cc-topology.json` 的 `nodes` 与 `children`，包括父节点。连线仅计顶层 `edges` 的条目，往返边计一次。 / Counts include parent and child nodes in the tagged topology. Each top-level edge entry counts once, including round trips. Generated rollups are excluded.

## 软件与白皮书引用 / Software and whitepaper citations

研究中请引用实际使用版本的 Zenodo DOI。 / Cite the Zenodo DOI for the release you used. [v0.8.1 · 10.5281/zenodo.24718047](https://doi.org/10.5281/zenodo.24718047)

引用本版的架构设计与案例分析时，请引用技术架构白皮书。 / For the architecture and case studies, cite the [whitepaper · 10.5281/zenodo.24719357](https://doi.org/10.5281/zenodo.24719357).

```bibtex
@misc{ccgateway,
  author       = {从, 宸},
  title        = {{cc-gateway}: Topology-Driven Dispatch and Gated Local Merges for Stateless Coding Agents},
  year         = {2026},
  howpublished = {Zenodo, software release v0.8.1},
  doi          = {10.5281/zenodo.24718047},
  url          = {https://doi.org/10.5281/zenodo.24718047}
}
```
