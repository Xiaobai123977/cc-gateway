---
name: cc-orchestrator
description: 生成、更新或校验供 cc-gateway 使用的项目拓扑（.cc-topology.json / .cc-topology.yaml），通过 MCP 编排 Claude Code 多智能体或子代理协作、审查和合入隔离改动，或解析 cc-node / cc-edge 批注坐标。
---

# 通过 cc-gateway 编排 Claude Code

把可独立验证、能用简短提示划清边界的工作交给子代理。并行的只读审查、独立模块的实现、可以同时跑的验证都适合派出去；有前后依赖的任务按顺序排。几个子代理同时改同一个仓库时，尽量让它们各用各的工作目录或工作树；收到 `concurrent_workdir_warning` 就先核对文件范围，避免改到同一块。

1. 用 `task_start` 提交工作。填 `workdir`、简短 `title`、预期产物和验收命令，记下返回的 `task_id`。`permission_mode` 一般不用填，Claude Code 的 `auto` 模式会自己审批；只有用户点名要某个模式时才设。
2. 用 `task_wait` 等这一轮。用默认的 25 秒，或者按客户端的超时设长一点，别高频短轮询。超时后看 `phase`、`current_tool` 和 `recent_actions` 判断进度，一般继续等就行。
3. 一直没进展、工具调用越界或报错看不懂时，用 `task_inspect` 读最近 10 到 20 条事件。确实要纠偏就调 `task_interrupt`，在 `redirect_prompt` 里写清楚该停什么、下一步验收什么。返回 `redirected: true` 的话，用同一个 `task_id` 等新一轮。没有会话 ID，就按需开一个范围更小的新任务。
4. 状态到 `idle` 后检查最终摘要和实际产物。验收有遗漏，就在同一个任务上用 `task_continue` 补收尾要求；`aborted` 或 `failed` 但有会话 ID 且可以恢复的，也可以根据诊断接着跑。每次续跑都要重新等这一轮结束。

派发和续跑一般不用填 `max_turns`，让子代理做到任务完成自然结束；只有用户明确给了轮数预算才设。`system_prompt` 用来写贯穿整个会话的边界，比如「只改 `internal/runner/` 和对应测试，保留公共 API，不提交也不推送。完成后报告改了哪些文件、跑了什么测试、还有什么没验证」。每一轮的 `prompt` 写具体目标、必要背景和验收条件。

## 按拓扑派发并审查本地改动

1. 接手带拓扑文件的仓库，先用 `topology_view(workdir, depth=1)` 看一遍业务数据流，再按 `node_id` 往下钻。用契约里的上下游和锚点定位要动的地方，不要直接扫全库。
2. 独立的写节点可以并行 `task_start(node_id=...)`。网关会给每个任务建隔离 Worktree、占住节点，并把最小契约注入进去。并行之前先比较相邻节点的锚点范围。仓库没有拓扑时，用 `isolate: true` 单独开 Git 隔离。
3. `task_wait` 返回 `idle` 后，先用 `task_verify` 跑验收。要看改动就用 `task_diff` 查文件范围和 `gate_stale`，需要时再读补丁。验收通过后调 `task_merge`，网关会重查静态契约，代码和验收计划都对得上就复用测试回执。旧网关没有 `task_verify` 时，用 `task_diff` 审查，再用 `task_merge` 走该版本支持的门禁。
4. 碰到 `gate_failed`，按 `stage` 取出静态错误或失败步骤的 `failure_digest`，用 `task_continue` 发回原子代理修。修完重新等、重新验收，全过了再合。旧版的 `drift_violation` 按静态错误处理。没有用户同意不要传 `skip_verify: true`。只有已经核对过签名变化、确认契约没变，才传 `confirm_contract_unchanged: true`。
5. 碰到 `conflict` 时，基准分支已经回滚了。用 `task_continue` 把冲突路径、摘要和基准分支给子代理，让它在自己的 Worktree 里协调。重新跑验收，再审查、合入。
6. 合入默认会清理工作区。放弃未合入的任务前，先确认还需要的结果有没有留下；真能丢的时候才调 `task_cleanup(force=true)`。

## 编写拓扑与处理批注

用户要你生成项目拓扑时，从入口、模块、数据存储和实际调用链入手，把节点和数据流理出来。仓库里已经有 `.cc-topology.json` 或 `.cc-topology.yaml` 就接着用，第一次生成就写到 Git 根目录的 `.cc-topology.json`。原有的节点 ID 不要改，给关键节点补上能核对的 `code_anchors`。用户指定了别的交付格式，就按他的要求来。

节点的 `name`、`description`、`transform.summary` 和数据流描述默认写简洁的中文，技术专有名词照留。除非用户要求，否则不要用英文。写完用 `topology_view(workdir, validate=true)` 校验一遍，再核对关键节点。MCP 用不了的话，对着实际源码和[拓扑 Schema](https://github.com/Xiaobai123977/cc-gateway/blob/main/schemas/topology.schema.json)手工核对，并说明网关校验没跑。

收到 `[cc-node: <workdir> #<node_id> | <node_name>]`、`[cc-edge: <workdir> | <from> -> <to> | <flow_label>]` 或批注篮导出的编号清单时，第一步先 `topology_view(workdir, node_id)` 读出节点契约和 `code_anchors`。连线要分别查两端的仓库内节点；一端是 `external` 的，从另一端的输入或输出契约往上追。用锚点直接去看源码，不要反问用户文件在哪。坐标和当前拓扑对不上，就说明哪个 ID 失效了，再按现有拓扑核对相关节点。有多项互不依赖的修改，优先按 `node_id` 并发 `task_start` 派隔离任务。
