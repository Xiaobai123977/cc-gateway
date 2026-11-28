---
name: cc-orchestrator
description: Delegate and supervise bounded Claude Code sessions through cc-gateway MCP. Use for independent implementation, review, or verification tasks with clear working directories and deliverables, including resuming or redirecting those sessions.
---

# 通过 cc-gateway 编排 Claude Code

把可独立验证、能用简短提示划清边界的工作交给子代理。适合并行的只读审查、独立模块的实现，以及可并行执行的验证。依赖彼此产物的任务按顺序安排。多个子代理同时修改时，优先使用各自的工作目录或工作树。收到 `concurrent_workdir_warning` 时检查文件范围，避免交叉修改。

1. 用 `task_start` 提交工作。填写现有的 `workdir`、简短的 `title`、预期产物和验收命令，记录返回的 `task_id`。权限模式由 Claude Code 执行，常规修改使用默认的 `acceptEdits`。
2. 调用 `task_wait` 等待当前轮次。使用默认的 25 秒或按客户端超时设置较长的等待。不要高频短轮询。超时后根据 `phase`、`current_tool` 和 `recent_actions` 判断进度，通常继续等待。
3. 遇到持续无进展、越界工具调用或不明错误时，用 `task_inspect` 读取最近 10 到 20 条事件。确认需要纠偏时调用 `task_interrupt` 并传入 `redirect_prompt`，明确指出应停止的工作和下一步验收要求。若 `redirected` 为 true，用同一个 `task_id` 等待新轮次。没有会话 ID 时，按需用受限范围启动新任务。
4. 在 `idle` 时检查最终摘要和实际产物。有验收遗漏时，在同一个任务上用 `task_continue` 补充收尾要求。对于可恢复且已有会话 ID 的 `aborted` 或 `failed` 任务，也可根据诊断继续。每次续跑后重新等待该轮结束。

用 `max_turns` 限制探索成本。聚焦的检查可先给 4 到 8 轮，范围清晰的实现通常从默认的 15 轮开始。达到上限后先查看已完成的工作，再细化需求与剩余预算。用 `system_prompt` 写贯穿整个会话的边界，例如「只修改 `internal/runner/` 和对应测试，保留公共 API，不提交或推送。完成后报告修改文件、测试命令和未验证项」。用每轮 `prompt` 写具体目标、必要背景和验收条件。
