---
name: cc-orchestrator
description: 通过 cc-gateway v2.3.0 的 4 工具 MCP（topology / worker / wait / merge）与统一 `cc-gateway topology` CLI 编排 ACP 子代理，维护分片拓扑与 probe.json 测试规范台账。
---

# 通过 cc-gateway 编排 ACP 子代理（v2.3.0）

新开或重开会话时，如果四项工具尚未展开，先用 `tool_search` 搜索 `cc-gateway topology worker wait merge`。

主控保持**薄上下文、少输出**：把源码排查、分片维护、测试与实现交给子代理；能靠网关和 CLI 展开的确定性信息，绝不由主控手动复制粘贴。

## 1. 统一拓扑查询（主控与子代理共用一套内核）

唯一权威入口是 `cc-gateway topology`（子代理内为 `worker topology`，MCP `topology` 只是薄壳转发，供无 Shell / 远程 / 沙盒客户端复用）：

- **冷启动建图**：无需任何参数或仓库，直接让子代理自己运行 `worker topology --mode schema`（本地直出）。**主控严禁把完整 `schema` 复制粘贴进每个任务的 `prompt`。**
- **查架构骨架**：`--mode shallow [--depth N]`（主控只按浅层划分任务，不手把手指定每一行怎么改）。
- **查节点全貌**（锚点、实时行号、连线 `edges`、依赖 `deps`、`probe` 实测）：`--mode node --node-id ID [--node-ids A,B] [--limit N]`。
- **找代码归属（替代盲目 Grep）**：`--mode lookup --query Q | --symbol S | --path P [--line N]`。
- **查外部依赖/环境变量/CLI**：`--mode deps [--kind K] [--query Q]`。
- **查文件归属覆盖率与放行项**：`--mode coverage [--limit N] [--offset N]`。

## 2. 并行派发（隔离可选、合理拆分）

- **避免过细乱拆**：小仓库/单一小改动直接交给一个子代理；跨多模块大改动先落契约，再按职责并发拆分。
- **只读摸底 / 初始化拓扑**：不传 `isolate`（默认 `false`，原地执行）。
- **并行改代码**：显式开启 `isolate: true`，传入 `nodes: [...]` 作为模块占用标签。网关只会注入极简无截断路标（负责节点、约束、资产计数与 `worker topology --mode node` 命令），绝不塞入半截截断的大段展开；不限制子代理在工作区内自由读写。
- **模型与续跑**：需要调模型/思考强度先用 `worker(list_capabilities: true)` 探测。对已有 `task_id` 发新 `prompt`：空闲自动续跑，运行中自动打断重定向；传 `stop: true` 纯停止。

## 3. 批量等待与活体脉冲（防卡死）

- 对同批任务始终用 `wait(task_ids=[...])` 一次监控（最多 256 个）。
- 默认 170s 触发 `keepalive`（可按客户端缓存窗口用 `/mcp?keepalive=<sec>` 覆盖）。**30 分钟内按 ~3 分钟保活比掉缓存重写划算得多**——重点是别往主控历史里塞无用胖文本，而不是砍保活。
- 收到 `keepalive` 时**留意 `tasks[]` 里的 `turns`、`idle_sec` 与 `current_tool` 脉冲**：正常推进就立即原样重调 `wait`；若某任务长时间停在同一工具/高 `idle_sec`（疑似测试 IO 卡死），及时用 `worker(task_id, prompt=...)` 打断纠偏或 `stop: true`。
- 完成态结果（无论单任务还是多任务）统一从 `completed[]` 读取（含 `summary`、`submission.checks`、`checks_total`、`passed_findings`、`diff_stat`、`touched_modules`、`files_read`）。

## 4. 测试规范与 `probe.json` 台账

`.cc-topology/probe.json` 是**测试规范本身**，目的在于让测试**高效、增量、有质量**（既不盲目空跑虚假全量，也不潦草静默跳过）：

- **只测增量、不重复测**：已通过且未受本次改动影响的包不重跑；先跑受影响包的定向测试，收尾按需回归。
- **测试落后/卡死先修测试**：遇到过时断言或容易卡死的测试 IO，先修测试本身再跑，不要硬等或凑补丁。
- **如实落账**：测试流水写入 `probe.json` 的 `checks`（`name`、`status: passed|failed|untested`、`note`）；面对缺口**责任二选一**：修掉，或在 `passes`（**对象 map，不是字符串数组**）写明非空理由：`{"passes":{"<target_or_path>":{"note":"..."}}}`。
- 子代理完成后运行 `worker submit`（只验本分支 Diff 与 `probe.json`，不受主分支推进影响）；`wait` 与 `merge` 默认只返本分支新增/变更的 `checks` 及 `checks_total`。

## 实战避坑纪律

- **并发重构建护栏**：多路并行跑 Gradle/大型构建时，在 Prompt 里直接约定资源上限（如 `--max-workers=2` 及合理 test `maxHeapSize`），避免互相争抢卡死。
- **长只读审计落盘**：只读审计/调研类报告预期超过几十行时，直接让子代理写入文件（如 `scratch/`）并只返回路径与精简结论，不要指望 `wait` 的 `4,096 B` `summary` 硬装。

## 5. 极速排队合入与全局文档纪律

- 主控审阅 `completed[]` 后，直接对通过的任务调用 `merge(task_id)`（每仓库自动排队免检出 `git merge-tree --write-tree` 合入并锁外清理）；放弃任务用 `merge(task_id, abandon: true)`。
- **全局任务/决策文档**：若跨多轮或多会话需要路线图或记录“为何否决某方案”，**只由主控单写者维护**，绝不让并发子代理共写同一文件，也不往 `.cc-topology/` 塞高频变动的 WIP 进度。

## `.cc-topology/` 四类文件分工

- `topology.json`：1–2 级骨架与 `auxiliary_paths`（骨架 `edges` 为空数组，关键否决/反直觉约束写进 `constraints`）。
- `leaves/*.json`：`parent` 指向骨架模块，含 `code_anchors`（文件路径与可选符号）和全部真实叶间 `edges`。
- `dependencies.json`：直接运行时、系统库、第三方库、CLI、服务与环境变量。
- `probe.json`：`nodes`（实测 `probed`/`unprobeable` 证据）、`checks`（测试流水账）、`passes`（责任放行说明）。
