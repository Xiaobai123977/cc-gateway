# cc-gateway

[English](./README.md) | 简体中文

[![Software DOI](https://zenodo.org/badge/DOI/10.5281/zenodo.24718046.svg)](https://doi.org/10.5281/zenodo.24718046)
[![Whitepaper DOI](https://zenodo.org/badge/DOI/10.5281/zenodo.24719357.svg)](https://doi.org/10.5281/zenodo.24719357)

**cc-gateway v2.3.1** 是用 Go 编写的本地 ACP（Agent Client Protocol）子代理编排网关，通过极简的 **4 工具 MCP**（`topology`、`worker`、`wait`、`merge`）与统一的 `cc-gateway topology` CLI 让主 Agent 在同一个 Git 仓库上并行编排多个标准 ACP 子代理（默认对接本机 MiniMax Code `mcode acp`，也可通过 `--agent` 切换为任意 ACP 兼容 CLI）。

## 核心架构（v2.3.1）

1. **统一拓扑查询内核 + 零截断路标（彻底语言无关）**：以 `.cc-topology/` 纯 JSON 分片维护仓库架构与代码叶子，内置倒排索引（10 万级节点亚毫秒响应）。主控与子代理共用 `cc-gateway topology` CLI（`worker topology` 为别名，MCP `topology` 为薄壳转发），返回带渐进披露 `hints` 的结果；派发 `worker` 传入 `nodes` 时仅注入零截断极简路标（摘要、约束、兄弟占用、资产计数与 `inspect` 命令），杜绝半截截断导致的二次重读。
2. **日常只验本次 Diff + 责任二选一仓库台账（`.cc-topology/probe.json`）**：砍掉网关强制外部 `verify` 测试执行器；测试流水账（`checks`）与责任放行理由（`passes`）直接写入 `.cc-topology/probe.json` 随代码提交进 Git 历史。面对任何缺口（`unowned_file`、`missing_anchor_file`、`missing_dep_manifest`），执行者二选一：**要么修掉，要么在 `passes` 里写明非空原因放行**。
3. **隔离工作树可选 + 交差解耦 + 自定义缓存保活**：老仓库初始化拓扑或只读摸底默认不隔离（`isolate: false` 原地执行）；并行改代码时显式开启 `isolate: true`（支持 `--worktree-dir` / `CC_GATEWAY_WORKTREE_DIR`）。`worker submit` 只验自己分支的 Diff 与 `probe.json`，绝不因主分支前进被打回。`wait` 默认 170s 缓存保活，支持通过 `/mcp?keepalive=<sec>` 按客户端覆盖（最长 3600s）。
4. **每仓库排队 20ms 免检出合并 + `probe.json` 三路语义自动合并**：同仓库并发 `merge` 自动串行排队，通过原生 `git merge-tree --write-tree` 在对象库完成零检出合并；当 `.cc-topology/probe.json` 是唯一冲突文件时自动执行严格三路 JSON 合并（彻底消除多路并发台账热点冲突，同 key 冲突仍退回），再通过 `git update-ref --stdin` CAS 原子发布并在锁外自动清理临时工作树与分支。

## 快速开始

需要 **Go 1.25+** 与 **Git 2.38+**（支持 `git merge-tree --write-tree`）。

```sh
go test ./...
go build -trimpath -o bin/cc-gateway ./cmd/cc-gateway
./bin/cc-gateway --no-tray --open
```

接入 Streamable HTTP MCP（`http://127.0.0.1:8765/mcp`）：

```sh
codex mcp add cc-gateway --url http://127.0.0.1:8765/mcp
claude mcp add --transport http cc-gateway http://127.0.0.1:8765/mcp
```

重启客户端后，确认按固定顺序发现四项工具：`topology`、`worker`、`wait`、`merge`。

## MCP 四项工具参考

| 工具 | 参数 | 行为 |
| --- | --- | --- |
| `topology` | `workdir` 与 `task_id` 二选一（`mode="schema"` 皆可省略）；可选 `mode`（`shallow`、`node`、`lookup`、`coverage`、`deps`、`schema`）、`node_id`、`node_ids`、`depth`（根浅层默认 2，最大 3）、`path`、`line`、`symbol`、`query`、`kind`、`limit`（默认 20）、`offset`。 | 查询一二级架构骨架、批量节点详情与实时源码行区间、倒排搜索与路径/符号反查、纯文件归属 `coverage`、外部依赖 `deps` 或建图 `schema`。 |
| `worker` | 能力探测：`list_capabilities: true`（可选 `workdir`）。新建（省略 `task_id` 或 `"new"`）：`workdir`、`prompt`，可选 `title`、`isolate`、`base_branch`、`nodes`、`model`、`thought_level`、`mode`、`max_turns`。已有 `task_id`：发新 `prompt`（空闲自动续跑，运行中自动打断并重定向），或 `stop: true` 纯停止。 | 无头模式（`bypassPermissions`）启动、续跑、自动打断转向或停止 ACP 子代理。`nodes` 标记同仓模块占用，并自动注入轻量冷启动拓扑坐标卡（路径、实时行号、约束）。 |
| `wait` | `task_id` 或最多 256 个 `task_ids`；可选 `peek: true`。 | 默认 170 秒返回缓存保活 `keepalive`（支持 `--cache-keepalive-sec` 或 `/mcp?keepalive=<sec>` 最长 3600 秒覆盖），并携带运行中任务的 `tasks[]` 活体脉冲（`turns`、`idle_sec`、`current_tool`）。批量完成时仅在 `completed[]` 返回完整结果（消除顶层重复拷贝，含 `checks`、`passed_findings`、`diff_stat`、`touched_modules`、`files_read`）。 |
| `merge` | `task_id`；可选 `commit_message`、`abandon: true`。 | 每仓库自动排队执行 20ms 免检出合并（含 `.cc-topology/probe.json` 三路语义自动合并）、核对最终 Diff 与台账、原子推进主分支并在锁外清理临时目录；`abandon: true` 直接强制丢弃并清理。 |

## 子任务回环 CLI

```sh
"$CC_GATEWAY_BIN" worker topology --mode shallow|node|lookup|coverage|deps|schema \
  [--node-id ID] [--node-ids A,B] [--depth N] [--path P] [--line N] [--symbol S] \
  [--query Q] [--kind K] [--limit N] [--offset N]

"$CC_GATEWAY_BIN" worker submit
```

## `.cc-topology/` 目录与台账

| 文件 | 职责 | Schema |
| --- | --- | --- |
| `.cc-topology/topology.json` | 一二级架构骨架与 `auxiliary_paths`（骨架 `edges` 为空数组）。 | [topology.schema.json](./schemas/topology.schema.json) |
| `.cc-topology/leaves/*.json` | 模块叶分片（`parent` 指向骨架节点），含 `code_anchors` 与叶节点间 `edges`。 | [topology-shard.schema.json](./schemas/topology-shard.schema.json) |
| `.cc-topology/dependencies.json` | 直接运行时、系统库、第三方库、CLI、服务与环境变量。 | [dependencies.schema.json](./schemas/dependencies.schema.json) |
| `.cc-topology/probe.json` | 随代码提交的仓库台账：`nodes`（节点实测记录）、`checks`（测试流水账 `passed`/`failed`/`untested`）、`passes`（责任二选一非空放行说明）。 | [probe.schema.json](./schemas/probe.schema.json) |

## 内嵌三面板仪表盘

浏览器访问 [http://127.0.0.1:8765/](http://127.0.0.1:8765/)：
1. **架构全景**：一二级模块关系、归属文件数、子树实测记录与外部依赖。
2. **覆盖率与台账**：全仓文件归属覆盖率（`已归属 / 总文件数`）、待处理缺口分页与 `probe.json` 已放行记录。
3. **任务与验收**：SSE 实时任务列表，展示 `files_read`、`touched_modules`、阻断项、责任放行、`probe.json` 测试流水账、合并冲突与近期事件。

## 许可证

采用 **Apache License 2.0**，详见 [LICENSE](./LICENSE) 与 [NOTICE](./NOTICE)。
