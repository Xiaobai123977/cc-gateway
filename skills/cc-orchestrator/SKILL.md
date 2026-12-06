---
name: cc-orchestrator
description: 生成、更新或校验 cc-gateway 项目拓扑（.cc-topology/ 或旧版单文件），通过 MCP 编排 Claude Code 子任务、审查和合入隔离改动，或解析 cc-node / cc-edge 批注坐标。
---

# 通过 cc-gateway 编排 Claude Code

新开或重开会话时，先确认已加载五项工具。若客户端按需加载且工具尚未展开，第一条工具调用必须是一次 `tool_search`，搜索 `cc-gateway topology worker wait verify merge`；五项一次展开以保留前缀缓存。已加载时直接进入第 1 步。
避免额外搜索 `update_plan` 或外部规划工具，以保留前缀缓存。

收到 `wait` 的 `status: "keepalive"` 时，直接用返回的 `task_ids` 再次调用 `wait`。跳过分析、进度播报、本地命令和其他工具。

1. 用 `topology` 查浅层骨架，按需用 `lookup` 定位节点，再用 `mode="node"` 和 `node_ids` 批量查看边界、继承验收步骤、探针和依赖，确认后立即派发。派发前禁止大段 `rg`、通读生产或测试源码、重复读取原始拓扑 JSON 或预跑测试。具体源码探查与验证交给隔离 Worktree 子代理。用 `task_id` 查候选工作树。
2. 用 `worker` 传 `workdir`、简短 `title`、写清预期产物和验收条件的 `prompt`，以及单个或多个 `node_ids`。节点绑定自动启用 Worktree，无拓扑时可传 `isolate: true`。有依赖的任务顺序派发，可独立验证的任务可以并行。收到并发提醒时先核对文件范围。通常省略 `permission_mode` 和 `max_turns`（由网关自动使用非交互默认配置，禁止传入 `"default"` 或过小轮数）。
3. 直接调用 `wait` 等待单个 `task_id` 或最多 32 个 `task_ids`，默认最长 600 秒，自动 150 秒缓存保活。仅需即时巡检时传 `peek: true`，禁止短周期轮询。处理后移出就绪任务。纠偏用 `worker(task_id, interrupt: true, redirect_prompt: ...)`，或在旧轮退出后传 `worker(task_id, prompt: ...)`。
4. 子代理用本地 `worker explain` 说明例外，并在结束前运行 `worker submit`，按内联诊断修复失败并提交终审。主 Agent 收到 `submitted: true` 后审阅理由，用 `diff_stat` 定位关键文件，直接执行 `git -C <worktree_path> diff -- <path>`。无须先跑 `git status` 或 `git diff --stat`。暂存改动用 `diff --cached`，未跟踪文件直接读。需要额外检查时调用 `verify`，未提交或仍需修正时续跑原任务。
5. 接受全部理由时调用 `merge(task_id, approve_worker_reasons: true)`。以 `dispositions` 补充或覆盖个别告警的理由。未解决的冲突和机械故障交给子代理修复后重新提交。合入默认清理工作树，放弃任务用 `merge(task_id, abandon: true)`，确认允许丢弃未合入改动时才传 `force: true`。

业务逻辑一律由子代理编辑。主 Agent 原生编辑隔离目录仅限 10 行以内的拓扑锚点或格式微修，随后要求子代理重新提交。

合入成功后，直接用 `merge_commit`、`files_changed` 和 `reused_verify` 写交付汇报。若文件列表已截断，报告 `files_changed_total`。禁止用 `git show`、`git status` 或 `rg` 复核已返回摘要。若 `reused_verify` 已通过且覆盖改动包，基准分支也无并发新提交，禁止重复测试。发生并发合入或回执缺少改动包时，只补跑对应的最小增量验证。

## 动态模块验证纪律（可测必实测，不可测必声明）

- 对本机可安全运行的外部 CLI、子进程、本地 HTTP/SSE/WebSocket/MCP，以及临时目录内的 Git、文件和数据库，在写契约或交付代码前做最小真实探测。用临时目录隔离，设明确超时（如 15–30 秒），核对真实输入、输出与错误或退出码，随后清理进程和文件。
- 对跨平台不可达、会修改宿主机状态或生产数据、成本高或不可逆的依赖，使用静态审查或隔离的 Mock 测试。交付时列出未实测路径、原因和实际完成的验证范围。
- 派发动态任务时，要求子代理交付探测命令和关键结果，或逐项列出未实测路径及原因。若本机可安全实测的部分只交付了静态分析或 Mock，用 `worker` 续跑补做最小实测，再审查合入。

## 制图语法指南

按当前源码和实际调用链制图，保留已有节点 ID。新建或迁移深度图时，在 `.cc-topology/topology.json` 写浅层骨架、`granularity: "leaf"`、验收和外围路径。在 `.cc-topology/leaves/` 按模块容器拆片，每片通常 2–8 KB，用 `parent` 指向骨架节点 ID。多个源码文件可归入同一个模块分片。已有单文件 JSON 或 YAML 仍可读取。

- 节点用全局唯一的 `id`。架构节点用 `name` 和一句 `summary` 说明职责，按需填写 `kind`、`children` 和 `meta`。
- 画布使用默认图例，主拓扑省略 `legend`。目录布局将真实叶子间的 `data` 和 `control` 连线写入分片，顶层 `topology.json` 的 `edges` 保持空数组。单文件布局在文档的 `edges` 中记录这些连线。同步调用用 `direction: "roundtrip"`，重要的返回契约可用短词组写在 `response`。网关自动汇总上层连线。跨版本追踪的边可以保留显式 `id`。
- 用 `constraints` 记录可核对的硬边界。`code_anchors` 使用仓库相对路径，可附 `symbols`、`lines` 和 `note`。同包 `*_test.go` 随已锚定的生产源码归属，无需逐个列出。将外围文件放入 `auxiliary_paths`。
- `verify.steps` 可挂在卡片或文档顶层。选中卡片时，验收从该卡片向祖先和根级继承。同名步骤采用离目标最近的定义，`inherit_root: false` 停止继承。
- 首次建图的 `verify` 返回 `approval_required` 时，审阅候选拓扑的验收命令，再将这次响应的 `tree_hash` 传入 `verify(approve_candidate_verify=...)`。通过回执供合入复用。已有基线拓扑的任务沿用基线计划。
- 实测记录写入 `.cc-topology/probe.json`，旧布局使用根目录 `.cc-probe.json`。在 `nodes` 下按 ID 存放状态与说明。告警批准绑定当前任务树。

子代理在工作树内通过 `worker submit` 校验拓扑，主 Agent 可按需调用 `verify` 或查看仪表盘诊断。遇到 `flow_dead_end`，补齐遗漏的下游或返回连线，或标明确实是终点的节点。遇到 `unclaimed_sibling_file`，补上精确锚点或用前缀通配符覆盖漏管文件。

用 `topology` 或仪表盘核对关键层级的投影和边界。仅在目标仓库自带 schema 或示例时使用这些资料。

## 深度拓扑生成与维护（v0.9.1）

- 建图前用 `worker topology --mode schema` 获取合法枚举与最小骨架。代码级拓扑设 `"granularity": "leaf"`，架构节点使用简洁中文 `name`、`summary` 和真实业务连线。
- 模块下无子节点、具备 `symbols` / `lines` 锚点或使用 `file`、`symbol`、`block`、`code` 类型的代码叶子，直接用文件名、符号名或行段作为 `name`（如 `TCPGroup.Listen`、`router.go:45-92`），省略 `summary` 和 `description`。只记录真实的关键调用，不为消除诊断造边；顶层、容器和普通业务叶子不适用这项豁免。
- 每个源码或工程文件都应有归属，外围文件进 `auxiliary_paths`。所有语言使用同一实质行规则。不超过 400 实质行的文件用 `path` 整文件认领，超限文件按职责用闭区间 `lines: [[start, end]]` 拆块。`symbols` 可作为检索标签。仓库可在顶层设置 `whole_file_line_limit`（80 到 2000）。
- 隔离任务跨写范围前使用 `worker explain --file`。用 `worker topology --mode coverage` 分页查缺口，结束前运行 `worker submit`。修完未归属文件、未归属代码段和粒度过粗的叶子。无法修复的告警用 `worker explain --warning ID --reason REASON` 提交主 Agent 审核。

## 外部依赖与运行环境（dependencies.json）

在 `.cc-topology/dependencies.json` 登记 6 类运行前提与外部依赖：`runtime`、`native_lib`、`library`、`cli`、`service`、`env`。

- 只记直接依赖、系统动态库（DLL/`.so`/`.dylib`）、外部 CLI/服务、关键环境变量与平台约束；不记间接传递依赖和普通标准库。
- 用 `consumers` 绑定消费它们的架构模块或代码叶子 ID，用 `platforms`、`phase` 和 `probeability` 标清生效平台、阶段与实测边界。版本写清单中的精确值，凭据只写变量名，不写具体值。
- 查询依赖、评估升级影响面或维护清单时使用 `topology(mode="deps")` / `worker topology --mode deps`。

## 通过批注坐标定位

收到 `[cc-node: <workdir> #<node_id> | <node_name>]` 时，用 `topology(mode="node", node_id=...)` 定位卡片和锚点。遇到过期 ID 时核对当前拓扑并说明哪项坐标已失效。

收到 `[cc-edge: <workdir> | <from> -> <to> | <label>]` 或带 `id=` 的扩展坐标时，从两端节点的 `related_edges` 或仪表盘按 ID、标签定位。坐标含 `rollup=` 时，解码其 JSON 数组 `[parentID, from, to, layer, direction]`，在仪表盘对应父层展开汇总边。处理批注篮清单时逐条定位，再按代码锚点确定可独立派发的工作。
