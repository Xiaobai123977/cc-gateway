---
name: cc-orchestrator
description: 通过 cc-gateway v2.2.1 的 4 工具 MCP（topology / worker / wait / merge）派发 ACP 子代理，维护语言无关 JSON 分片拓扑与 probe.json 仓库台账并极速排队合入。
---

# 通过 cc-gateway 编排 ACP 子代理（v2.2.1）

新开或重开会话时，如果四项工具尚未展开，第一条工具调用用 `tool_search` 搜索 `cc-gateway topology worker wait merge`。一次展开四项工具，再读取浅层拓扑。

主控保持薄上下文，优先依据 `topology`、`wait`、`merge` 的返回做决策：源码排查、分片维护、测试与探路尽量交给子代理，避免直接扫业务源码或 `.cc-topology/leaves/*.json`。

1. **查图与冷启动**：主控用 `topology(workdir, mode="shallow")` 看一二级模块，查归属和文件覆盖率用 `lookup`、`coverage`、`node`、`deps`。无拓扑冷启动时，先调用 `topology(mode="schema")`（无需 `workdir` 或 `task_id`），再派原地子代理（`isolate: false`）梳理目录并起草 `.cc-topology/`。**每个草稿任务的 `prompt` 都必须原样附上返回的完整 `schema` 对象（含 `example`）。**
2. **并行派发（隔离可选）**：
   - 派发前先评估改动体量，避免把跨多个模块或大批量文件的修改塞给单个子代理；优先拆分为职责聚焦的子任务并发执行（若存在跨模块接口变更，先落契约再并发实现）。
   - 老仓库初始化拓扑 / 只读摸底可直接不传 `isolate`（默认 `false`，原地执行）。
   - 多任务并发改代码时显式开启 `isolate: true`，并传 `nodes: [...]` 作为模块占用标签与冷启动坐标导航（网关会自动注入目标节点的轻量文件行号与约束）。
   - 需要调整模型或思考强度时，先用 `worker(list_capabilities: true)` 查询当前 ACP 代理支持的参数，再传入 `model`、`thought_level`、`mode`。
   - 对已有 `task_id` 发新 `prompt`：**空闲/已结束会自动续跑，运行中会自动打断并重定向**；传 `stop: true` 纯停止。
3. **批量等待与缓存保活**：对同批任务用 `wait(task_ids=[...])` 一次监控最多 256 个任务，默认 170 秒返回 `keepalive`（可通过 `--cache-keepalive-sec` 或 `/mcp?keepalive=<sec>` 按客户端覆盖；收到后立即原样重调 `wait`）；运行中状态附带 `turns` 与 `idle_sec` 判断进展。当有多个任务完成时，`wait` 会通过 `completed` 数组**一次打包带回全部已完成任务的完整结果**（含 `submission.checks`、`submission.passed_findings`、`diff_stat`、`touched_modules`、`files_read`）。
4. **子代理独立交差与责任台账**：子代理在工作树内自由编辑并自行跑相关测试，将测试流水账写入 `.cc-topology/probe.json` 的 `checks` 数组，最后运行 `worker submit`。
   - `worker submit` **只验本分支本次 Diff 与 `probe.json` 台账，与主分支推进完全解耦**（绝不会因兄弟任务先合入而被打回）。
   - 遇到任何未归属文件、断锚点或缺失清单，执行者**责任二选一**：要么修掉，要么在 `.cc-topology/probe.json` 的 `passes[target_or_path]` 写明非空原因放行。
5. **极速排队合入**：主控审阅 `completed` 里的 `touched_modules`、`diff_stat`、`checks` 与 `passed_findings`，直接对通过审阅的任务并发或串行调用 `merge(task_id)`。
   - 网关按仓库自动串行排队，使用原生 `git merge-tree --write-tree` 约 20ms 免检出合并，核对最终合并树 Diff 与 `probe.json` 台账，原子推进主分支，并在锁外自动清理临时 worktree 与分支。
   - 如需放弃任务，直接调用 `merge(task_id, abandon: true)` 强制丢弃并清理。

## 维护 JSON 分片拓扑与台账

- `.cc-topology/topology.json`：一二级架构骨架与 `auxiliary_paths`（骨架 `edges` 保持空数组，不再配置 `verify`）。
- `.cc-topology/leaves/*.json`：用 `parent` 指向骨架模块，`code_anchors` 记录相对路径与可选 `symbols`（允许两模块共享同一文件；查询时实时计算源码行区间）。
- `.cc-topology/dependencies.json`：记录直接运行前提、消费者与清单路径，用 `mode="deps"` 查询。
- `.cc-topology/probe.json`：随代码提交进 Git 历史的仓库台账，包含三块：
  - `nodes`：按节点 ID 记录 `probed` / `unprobeable` 实测证据；
  - `checks`：本次提交跑过的测试流水账（`name`、`status: passed|failed|untested`、`note`）；
  - `passes`：责任二选一放行说明（键为 `target` 或文件路径，`note` 非空即生效）。
