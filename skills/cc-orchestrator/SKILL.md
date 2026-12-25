---
name: cc-orchestrator
description: 通过 cc-gateway 的 MCP 派发 ACP 隔离任务（默认 MiniMax Code），支持按任务指定模型与思考强度，维护 JSON 分片拓扑并验收合入。
---

# 通过 cc-gateway 编排 ACP 子代理

新开或重开会话时，如果五项工具尚未展开，第一条工具调用用 `tool_search` 搜索 `cc-gateway topology worker wait verify merge`。一次展开五项工具，再读取浅层拓扑。

主控保持薄上下文，优先依据 `topology`、`wait`、`verify`、`merge` 的返回做决策：源码排查、分片维护、构建与探路尽量交给子代理，避免直接扫业务源码或 `.cc-topology/leaves/*.json`。

1. 主控用 `topology(workdir, mode="shallow")` 看一级和二级模块，查归属和债务用 `lookup`、`coverage`、`node`。无拓扑冷启动（Stage 0）时，先调用 `topology(mode="schema")`（无需 `workdir` 或 `task_id`），再派子代理梳理目录并起草骨架。**每个草稿任务的 `prompt` 都必须原样附上返回的完整 `schema` 对象（含 `example`）。** 并行派发时逐份附上。已经发出的草稿任务若漏贴，先用完整 Schema 续跑原任务，再审阅草稿。
2. 按受影响的一级模块并行派发。只要多个模块能独立修改或绘制，就尽早给每个模块派一个隔离子代理异步工作。共享文件指定单一负责人，有前置依赖的任务按顺序交接。传 `workdir`、`title`、`prompt` 和对应的 `node_ids`；需要按任务调整模型或思考强度时，先用 `worker(list_capabilities: true)` 查询当前 ACP 代理支持的参数，再传入 `model`、`thought_level`、`mode` 或 `config_options`。节点绑定自动隔离。通常省略 `permission_mode` 和 `max_turns`，使用网关的非交互默认配置。
3. 对同批任务用 `wait` 等待最多 32 个 `task_ids`，每次最长 600 秒，默认在 150 秒返回缓存保活。收到 `status="keepalive"` 时立即用返回的 `task_ids` 再调 `wait`。使用 `peek: true` 可即时查看状态。先处理就绪的任务，再等剩余任务。
4. 子代理可以在分配的工作树内自由编辑和测试。用本地 `worker topology` 定位源码及拓扑，用 `worker submit` 交差。按诊断处理阻断债务、测试失败和基准冲突。合并候选有问题时，在当前工作树合并或 rebase 最新基准、修复后再次交差。看到 `Submission accepted` 后立即结束本轮，简明汇报结果及值得关注的非阻塞告警。遇到全局设计阻塞时直接说明。
5. 主控用 `touched_modules`、`diff_stat`、验收状态和读取量审阅结果。按需用 `topology(task_id, mode="node")` 查候选拓扑。只有全局目标、接口或集成要求仍有缺口时，说明原因并续跑原任务。小范围格式或锚点修正可直接处理，随后由子代理重新交差。
6. 调用 `merge(task_id)` 发布。收到 `approval_required` 时审查变化的验收步骤和继承规则，把返回的确切 `tree_hash` 传给同一入口的 `approve_verify_change`。基准或候选变化后重新确认哈希。合入后使用返回的提交哈希、首父差异和验收结果交付；如需在基准分支补验，只跑本次改动相关的增量测试或联调冒烟，不重复跑全量存量测试。

## 维护 JSON 分片拓扑

- 在 `.cc-topology/topology.json` 写一二级架构骨架、根级验收和外围路径。模块节点用稳定的全局唯一 ID、清晰名称和一句职责说明。
- 在 `.cc-topology/leaves/*.json` 用 `parent` 指向骨架模块。文件或符号叶子用语义名称。`code_anchors` 使用仓库相对路径，`symbols` 选取阅读入口、核心类型和关键内部边界。节点详情和反查实时计算源码行区间。
- 真实叶子之间的调用边写在分片中，骨架的 `edges` 保持空数组。双向请求与返回使用 `direction: "roundtrip"`。
- 用 `auxiliary_paths` 登记外围文件。遇到重复归属、断锚点和不可达文件时，用 `coverage` 分页核对。四象限可用 `quadrant` 选择，也可用 `all` 看全部债务。
- 在 `.cc-topology/dependencies.json` 记录直接运行前提、消费者和清单路径。用 `mode="deps"` 查询。实测结果按节点 ID 写入 `.cc-topology/probe.json` 的 `nodes`，说明证据和实测边界。
- `verify.steps` 可声明在骨架根或节点上。子节点继承祖先和根计划，同名步骤优先采用最近定义。`inherit_root: false` 停止向上继承。
