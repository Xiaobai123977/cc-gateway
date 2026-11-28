---
name: cc-orchestrator
description: 生成、更新或校验供 cc-gateway 使用的项目拓扑（.cc-topology.json / .cc-topology.yaml），通过 MCP 编排 Claude Code 多智能体或子代理协作、审查和合入隔离改动，或解析 cc-node / cc-edge 批注坐标。
---

# 通过 cc-gateway 编排 Claude Code

把可独立验证、能用简短提示划清边界的工作交给子代理。适合并行的只读审查、独立模块的实现，以及可并行执行的验证。依赖彼此产物的任务按顺序安排。多个子代理同时修改时，优先使用各自的工作目录或工作树。收到 `concurrent_workdir_warning` 时检查文件范围，避免交叉修改。

1. 用 `task_start` 提交工作。填写现有的 `workdir`、简短的 `title`、预期产物和验收命令，记录返回的 `task_id`。权限模式由 Claude Code 执行，常规修改使用默认的 `acceptEdits`。
2. 调用 `task_wait` 等待当前轮次。使用默认的 25 秒或按客户端超时设置较长的等待。不要高频短轮询。超时后根据 `phase`、`current_tool` 和 `recent_actions` 判断进度，通常继续等待。
3. 遇到持续无进展、越界工具调用或不明错误时，用 `task_inspect` 读取最近 10 到 20 条事件。确认需要纠偏时调用 `task_interrupt` 并传入 `redirect_prompt`，明确指出应停止的工作和下一步验收要求。若 `redirected` 为 true，用同一个 `task_id` 等待新轮次。没有会话 ID 时，按需用受限范围启动新任务。
4. 在 `idle` 时检查最终摘要和实际产物。有验收遗漏时，在同一个任务上用 `task_continue` 补充收尾要求。对于可恢复且已有会话 ID 的 `aborted` 或 `failed` 任务，也可根据诊断继续。每次续跑后重新等待该轮结束。

用 `max_turns` 限制探索成本。聚焦的检查可先给 4 到 8 轮，范围清晰的实现通常从默认的 15 轮开始。达到上限后先查看已完成的工作，再细化需求与剩余预算。用 `system_prompt` 写贯穿整个会话的边界，例如「只修改 `internal/runner/` 和对应测试，保留公共 API，不提交或推送。完成后报告修改文件、测试命令和未验证项」。用每轮 `prompt` 写具体目标、必要背景和验收条件。

## 按拓扑派发并审查本地改动

1. 接手带拓扑文件的仓库，先用 `topology_view(workdir, depth=1)` 浏览业务数据流，再按 `node_id` 下钻。用契约中的上下游和锚点定位工作，禁止盲目扫描全库。
2. 为独立写节点并行调用 `task_start(node_id=...)`。网关会创建隔离 Worktree、占用节点并注入最小契约。先比较相邻节点的锚点范围，再并行安排写任务。没有拓扑时用 `isolate: true` 单独启用 Git 隔离。
3. `task_wait` 返回 `idle` 后，先用 `task_verify` 跑验收。需要查看改动时，用 `task_diff` 检查文件范围和 `gate_stale`，按需读取补丁。验收通过后调用 `task_merge`，网关会重查静态契约，并在代码与验收计划一致时复用测试回执。旧网关缺少 `task_verify` 时，用 `task_diff` 审查并通过 `task_merge` 执行该版本支持的门禁。
4. 遇到 `gate_failed`，按 `stage` 提取静态错误或失败步骤的 `failure_digest`，用 `task_continue` 发回原子代理修复。修复后重新等待与验收，全部通过再合入。旧版的 `drift_violation` 按静态错误处理。禁止未经用户同意传入 `skip_verify: true`。仅在已核对签名变化并确认契约未变时传入 `confirm_contract_unchanged: true`。
5. 遇到 `conflict`，基准分支已回滚。用 `task_continue` 提供冲突路径、摘要和基准分支，引导子代理在自己的 Worktree 里协调变更。重新运行验收，再审查并合入。
6. 合入默认清理工作区。放弃未合入任务前先保留仍需使用的结果，有权丢弃时才调用 `task_cleanup(force=true)`。

## 编写拓扑与处理批注

用户要求生成项目拓扑时，结合入口、模块、数据存储和实际调用链梳理节点及数据流。沿用仓库已有的 `.cc-topology.json` 或 `.cc-topology.yaml`，首次生成则在 Git 根目录写入 `.cc-topology.json`。保持原有节点 ID，给关键节点添加可核对的 `code_anchors`。用户指定其他交付格式时按其要求执行。

节点的 `name`、`description`、`transform.summary` 和数据流描述默认使用简洁、易懂的中文，保留技术专有名词。仅在用户明确要求时使用英文。写入后用 `topology_view(workdir, validate=true)` 校验并核对关键节点。MCP 不可用时，对照实际源码与[拓扑 Schema](https://github.com/Xiaobai123977/cc-gateway/blob/main/schemas/topology.schema.json)核对文件，并说明网关校验未运行。

收到 `[cc-node: <workdir> #<node_id> | <node_name>]`、`[cc-edge: <workdir> | <from> -> <to> | <flow_label>]` 或批注篮导出的编号清单时，第一步调用 `topology_view(workdir, node_id)` 读取节点契约和 `code_anchors`。连线分别查询两端的仓库内节点。遇到 `external` 时，通过另一端的输入或输出契约溯源。使用锚点直接检查源码，禁止反问用户对应的文件路径。若坐标与当前拓扑对不上，说明失效的 ID 并根据当前拓扑核对相关节点。有多项独立修改时，优先按 `node_id` 并发调用 `task_start` 派发隔离任务。
