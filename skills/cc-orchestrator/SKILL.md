---
name: cc-orchestrator
description: 生成、更新或校验供 cc-gateway 使用的项目拓扑（.cc-topology.json / .cc-topology.yaml），通过 MCP 编排 Claude Code 多智能体或子代理协作、审查和合入隔离改动，或解析 cc-node / cc-edge 批注坐标。
---

# 通过 cc-gateway 编排 Claude Code

把可独立验证、能用简短提示划清边界的工作交给子代理。并行的只读审查、独立模块的实现、可以同时跑的验证都适合派出去；有前后依赖的任务按顺序排。几个子代理同时改同一个仓库时，尽量让它们各用各的工作目录或工作树；收到 `concurrent_workdir_warning` 就先核对文件范围，避免改到同一块。

1. 用 `task_start` 提交工作。填 `workdir`、简短 `title`、预期产物和验收命令，记下返回的 `task_id`。`permission_mode` 一般不用填，Claude Code 的 `auto` 模式会自己审批；只有用户点名要某个模式时才设。
2. 批量异步派发后，对待处理的任务 ID 调用 `task_wait(task_ids)`。先处理最早就绪的结果，再从等待列表移除该任务。单任务继续用 `task_id`。默认等待 25 秒，超时后结合 `other_tasks`、`phase` 和 `recent_actions` 判断进度。
3. 一直没进展、工具调用越界或报错看不懂时，用 `task_inspect` 读最近 10 到 20 条事件。确实要纠偏就调 `task_interrupt`，在 `redirect_prompt` 里写清楚该停什么、下一步验收什么。返回 `redirected: true` 的话，用同一个 `task_id` 等新一轮。没有会话 ID，就按需开一个范围更小的新任务。
4. 状态到 `idle` 后检查最终摘要和实际产物。小修可用 `task_continue`。大幅返工优先保全仍需要的产物，关闭旧任务，再按修订后的范围开一个干净、无状态的隔离任务。

派发和续跑一般不用填 `max_turns`，让子代理做到任务完成自然结束；只有用户明确给了轮数预算才设。`system_prompt` 用来写贯穿整个会话的边界，比如「只改 `internal/runner/` 和对应测试，保留公共 API，不提交也不推送。完成后报告改了哪些文件、跑了什么测试、还有什么没验证」。每一轮的 `prompt` 写具体目标、必要背景和验收条件。

## 按拓扑派发并审查本地改动

1. 接手带拓扑文件的仓库，先用 `topology_view(workdir, depth=1)` 看一遍业务数据流，再按 `node_id` 往下钻。用契约里的上下游和锚点定位要动的地方，不要直接扫全库。
2. 用 `task_start(node_id=...)` 并行派发。每个任务获得独立 Worktree 和最小契约。同一节点的并行任务通过 `concurrent_node_warning` 和 `concurrent_node_task_ids` 提示。仓库没有拓扑时可以传 `isolate: true`。子代理发现拓扑或范围不合理时，直接在结果中说明疑问、改动需要和建议，并把能确认的拓扑修订放进同一任务。
3. `task_wait` 返回 `idle` 后，检查实际改动和拓扑说明，用 `task_verify` 执行验收，用 `task_diff` 查看文件和 Git 冲突预检。需要补丁时显式传 `include_patch: true`。测试照常运行，失败摘要和日志 ID 随告警返回。
4. 网关报告风险，主 Agent 决定如何处置。每条 `open` 告警应通过修复消除，或用 `task_handle_warnings` 记录 `{warning_id, action: "ignore", reason}`。理由须真实、具体。也可以随 `task_merge.dispositions` 一次提交。处置绑定当前 `tree_hash`，修改后重新审查。合入使用本地 PR 工作流，把代码和对应拓扑放在同一合并中。收到 `warnings_open` 时检查 `hard_errors` 和 `open_warnings`。
5. Git 冲突交给主 Agent 裁决。根据冲突文件和区块决定如何协调，可以让子代理在自己的 Worktree 里处理。实际合并遇到冲突时网关会回滚基准工作区。修复后重新审查、验收和合入。
6. 合入默认会清理工作区。放弃未合入的任务前，先确认还需要的结果有没有留下；真能丢的时候才调 `task_cleanup(force=true)`。

## 动态模块验证纪律（可测必实测，不可测必声明）

- 对本机可安全运行的外部 CLI、子进程、本地 HTTP/SSE/WebSocket/MCP，以及临时目录内的 Git、文件和数据库，在写契约或交付代码前做最小真实探测。用临时目录隔离，设明确超时（如 15–30 秒），核对真实输入、输出与错误或退出码，随后清理进程和文件。
- 对跨平台不可达、会修改宿主机状态或生产数据、成本高或不可逆的依赖，使用静态审查或隔离的 Mock 测试。交付时列出未实测路径、原因和实际完成的验证范围。
- 派发动态任务时，要求子代理交付探测命令和关键结果，或逐项列出未实测路径及原因。若本机可安全实测的部分只交付了静态分析或 Mock，用 `task_continue` 补做最小实测，再审查合入。

## 制图语法指南

按当前源码和实际调用链绘制 As-Is 拓扑。沿用仓库已有的 `.cc-topology.json` 或 `.cc-topology.yaml`，首次绘制时在 Git 根目录创建 `.cc-topology.json`。保留已有节点 ID，名称、说明和连线标签默认使用简洁中文，保留技术专有名词。

- 在 `nodes` 里声明卡片。每张卡片有全局唯一的 `id` 和显示用的 `name`。按需填写 `kind`、`summary`、`description`、`children` 和 `meta`。给主 Agent、浏览器、外部服务等角色各自建具名卡片。
- 在 `legend.node_kinds` 为项目自定分类填写 `label`、`color` 和 `shape`。形状可用 `rect`、`cylinder`、`dashed` 和 `pill`。在 `legend.edge_layers` 为图层填写 `label`、`color` 和 `style`，线型可用 `solid`、`dashed` 和 `dotted`。日志、装配等图层可用 `default_visible: false` 默认隐藏。未声明的分类和图层使用稳定的默认样式。
- 只在顶层 `edges` 写最底层真实连线，每条至少有 `from`、`to`。可用 `layer` 分类。同步调用用同一条 `direction: "roundtrip"` 边，`label` 写请求，`response` 写返回。上层汇总由网关自动上卷，省去手写汇总边。需要跨版本追踪的一条边可显式填写 `id`。
- 用 `constraints` 记录可核对的硬边界，把内部调参留在代码中。按需为待审查或可派发的卡片设置 `code_anchors` 和 `verify`。锚点是相对仓库根目录的路径，可附 `symbols` 和 `note`。同一卡片可以组合目录通配范围与精确符号。将不归属运行时卡片的文件登记在 `auxiliary_paths`。
- `verify.steps` 可挂在卡片或文档顶层。选中卡片时，验收从该卡片向祖先和根级继承。同名步骤采用离目标最近的定义，`inherit_root: false` 停止继承。
- `legend`、`probe`、`verify` 均可选。填写 `probe` 时，`status: probed` 的 `note` 写实际命令或请求及关键结果，`status: unprobeable` 的 `note` 写明无法实测的具体路径和原因。

写入后调用 `topology_view(workdir, validate=true)`，在任务验收时用 `task_verify` 检查工作树。合并前查看 `diagnostics`。遇到 `flow_dead_end`，补齐遗漏的下游或返回连线，或标明确实是终点的节点。遇到 `unclaimed_sibling_file`，补上精确锚点或用前缀通配符覆盖漏管文件。

用 `node_id` 核对关键层级的投影和边界。MCP 不可用时，对照源码与仓库内的 `schemas/topology.schema.json` 检查文件，说明网关校验的运行状态。仓库内的 `examples/topology.example.json` 提供完整写法。

## 通过批注坐标定位

收到 `[cc-node: <workdir> #<node_id> | <node_name>]` 时，用 `topology_view(workdir, node_id)` 读取卡片和代码锚点。按锚点检查源码。遇到过期 ID 时核对当前拓扑并说明哪项坐标已失效。

收到 `[cc-edge: <workdir> | <from> -> <to> | <label>]` 或带 `id=` 的扩展坐标时，查询两端节点，用 `related_edges` 核对边和可选的百分号编码 ID。旧拓扑的 `external` 通过另一端的 `related_edges` 溯源。坐标含 `rollup=` 时，解码其 JSON 数组 `[parentID, from, to, layer, direction]`，查询父层（`parentID` 为空时查询根层），从 `edges[].underlying_edges` 找到实际端点。处理批注篮清单时逐条定位，再按代码锚点确定可独立派发的工作。
