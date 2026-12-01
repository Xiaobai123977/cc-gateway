---
name: cc-orchestrator
description: 生成、更新或校验供 cc-gateway 使用的项目拓扑（.cc-topology.json / .cc-topology.yaml），通过 MCP 编排 Claude Code 多智能体或子代理协作、审查和合入隔离改动，或解析 cc-node / cc-edge 批注坐标。
---

# 通过 cc-gateway 编排 Claude Code

先梳理数据从何而来（`inputs`）、如何处理（`transform`）、往何而去（`outputs`）。拓扑各层应表达同一套运行期数据流。

把可独立验证、能用简短提示划清边界的工作交给子代理。适合并行的只读审查、独立模块的实现，以及可并行执行的验证。依赖彼此产物的任务按顺序安排。多个子代理同时修改时，优先使用各自的工作目录或工作树。收到 `concurrent_workdir_warning` 时检查文件范围，避免交叉修改。

1. 用 `task_start` 提交工作。填写现有的 `workdir`、简短的 `title`、预期产物和验收命令，记录返回的 `task_id`。通常省略 `permission_mode`，由 Claude Code 的 `auto` 模式自动审批。只有用户明确要求特定模式时才设置。
2. 调用 `task_wait` 等待当前轮次。使用默认的 25 秒或按客户端超时设置较长的等待。不要高频短轮询。超时后根据 `phase`、`current_tool` 和 `recent_actions` 判断进度，通常继续等待。
3. 遇到持续无进展、越界工具调用或不明错误时，用 `task_inspect` 读取最近 10 到 20 条事件。确认需要纠偏时调用 `task_interrupt` 并传入 `redirect_prompt`，明确指出应停止的工作和下一步验收要求。若 `redirected` 为 true，用同一个 `task_id` 等待新轮次。没有会话 ID 时，按需用受限范围启动新任务。
4. 在 `idle` 时检查最终摘要和实际产物。有验收遗漏时，在同一个任务上用 `task_continue` 补充收尾要求。对于可恢复且已有会话 ID 的 `aborted` 或 `failed` 任务，也可根据诊断继续。每次续跑后重新等待该轮结束。

派发和续跑通常省略 `max_turns`，由子代理按任务完成情况结束。只有用户明确要求轮数预算时才设置。用 `system_prompt` 写贯穿整个会话的边界，例如「只修改 `internal/runner/` 和对应测试，保留公共 API，不提交或推送。完成后报告修改文件、测试命令和未验证项」。用每轮 `prompt` 写具体目标、必要背景和验收条件。

## 按拓扑派发并审查本地改动

1. 接手带拓扑文件的仓库，先用 `topology_view(workdir, depth=1)` 浏览业务数据流，再按 `node_id` 下钻。用契约中的上下游和锚点定位工作，禁止盲目扫描全库。
2. 为独立写节点并行调用 `task_start(node_id=...)`。网关会创建隔离 Worktree、占用节点并注入最小契约。先比较相邻节点的锚点范围，再并行安排写任务。没有拓扑时用 `isolate: true` 单独启用 Git 隔离。
3. `task_wait` 返回 `idle` 后，可用 `task_verify(scope="local")` 跑节点快检。没有局部步骤时会返回提示。需要查看改动时，用 `task_diff` 检查文件范围和 `gate_stale`，按需读取补丁。合入前可先用 `task_verify(scope="full")` 跑完整计划，随后调用 `task_merge`。网关会重查静态契约，并按代码树、验收计划和范围匹配全量回执。
4. 遇到 `gate_failed`，按 `stage` 提取静态错误或失败步骤的 `failure_digest`，用 `task_continue` 发回原子代理修复。修复后重新等待与验收，全部通过再合入。旧版的 `drift_violation` 按静态错误处理。禁止未经用户同意传入 `skip_verify: true`。仅在已核对签名变化并确认契约未变时传入 `confirm_contract_unchanged: true`。
5. 遇到 `conflict`，基准分支已回滚。用 `task_continue` 提供冲突路径、摘要和基准分支，引导子代理在自己的 Worktree 里协调变更。重新运行验收，再审查并合入。
6. 合入默认清理工作区。放弃未合入任务前先保留仍需使用的结果，有权丢弃时才调用 `task_cleanup(force=true)`。

## 编写拓扑与处理批注

用户要求生成项目拓扑时，结合入口、模块、数据存储和实际调用链梳理节点及数据流。沿用仓库已有的 `.cc-topology.json` 或 `.cc-topology.yaml`，首次生成则在 Git 根目录写入 `.cc-topology.json`。保持原有节点 ID，给关键节点添加可核对的 `code_anchors`。用户指定其他交付格式时按其要求执行。

节点的 `name`、`description`、`transform.summary` 和数据流描述默认使用简洁、易懂的中文，保留技术专有名词。仅在用户明确要求时使用英文。写入后用 `topology_view(workdir, validate=true)` 校验并核对关键节点。MCP 不可用时，对照实际源码与[拓扑 Schema](https://github.com/Xiaobai123977/cc-gateway/blob/main/schemas/topology.schema.json)核对文件，并说明网关校验未运行。

收到 `[cc-node: <workdir> #<node_id> | <node_name>]`、`[cc-edge: <workdir> | <from> -> <to> | <flow_label>]` 或批注篮导出的编号清单时，第一步调用 `topology_view(workdir, node_id)` 读取节点契约和 `code_anchors`。连线分别查询两端的仓库内节点。遇到 `external` 时，通过另一端的输入或输出契约溯源。使用锚点直接检查源码，禁止反问用户对应的文件路径。若坐标与当前拓扑对不上，说明失效的 ID 并根据当前拓扑核对相关节点。有多项独立修改时，优先按 `node_id` 并发调用 `task_start` 派发隔离任务。

## 拓扑编写纪律（稳态真相与红线原则）

- **只写当前稳态事实（As-Is）**。描述眼下生效的职责、转换和数据流。版本代号、架构演进过程和计划留在提交记录、ADR 或计划文档中。
- **只记录架构红线与协议契约**。在 `constraints` 与连线 `schema` 中说明安全边界、隔离、并发、幂等、状态机和调用方依赖的协议字段与哨兵值。把缓冲大小、节流周期、重试次数、依赖小版本和工具计数留在实现中。
- **保持上下层的数据流一致**。在跨分支数据流的各层补齐同方向的汇总边，由细化边支撑汇总边；普通边在源节点的 `outputs` 和目标节点的 `inputs` 都要声明。父节点与自身后代的直接通信留在所属分支。
- **区分运行数据与启动装配**。运行期数据使用 `kind: "data"` 或省略字段。依赖注入、路由注册等启动装配使用 `kind: "wiring"`，两端类型一致。存储分组可包含子节点，所有后代都必须是 `store`。
- **把代码范围和快检对齐**。依赖锁文件等仓库级辅助路径放入根级 `auxiliary_paths`。给锚点中含测试的叶子模块配置自己的 `verify.steps`，迭代时用 `scope: "local"` 执行相关测试。根级 `verify` 承载全量检查。

| 正确示例 | 错误示例 |
| --- | --- |
| 通过 Streamable HTTP 与 SSE 暴露任务编排、验收与本地审查工具 | 通过 Streamable HTTP 和旧版 SSE 提供十一项任务工具 |
| 按批次节流推送增量事件，并对单条事件摘要做有界截断 | 文本或推理批次最多 720 字节，从首片段起 1 秒计时触发发送 |

主 Agent 发现 `topology_view` 或 `task_verify` 返回 `lint_warnings` 时，先按其中的 `node_id`、`field` 和 `excerpt` 核对源码。在委派任务中，优先让原子代理改写真实命中的历史措辞和内部参数，再复查告警。告警用于提示，验收与合入继续按原有门禁决定。
