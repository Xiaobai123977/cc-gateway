# cc-gateway

用 Go 构建的本地 Claude Code 任务网关。主 Agent 通过 MCP 异步调度 Claude Code CLI。内嵌仪表盘可查看任务进展、审阅仓库拓扑和整理批注。

## 快速开始

1. **启动网关。** 下载 [Windows x64 绿色版](https://github.com/Xiaobai123977/cc-gateway/releases/latest/download/cc-gateway.exe)，双击 `cc-gateway.exe`。启动后会打开[本地仪表盘](http://127.0.0.1:8765/)。只试用托盘和仪表盘，到这里就可以了。
2. **让 Codex 调用网关。** 保持网关运行，在 PowerShell 执行下面的命令。实际派发任务前，确保本机已安装并登录 Claude Code。

   ```powershell
   codex mcp add cc-gateway --url http://127.0.0.1:8765/mcp
   ```

3. **安装编排 Skill（可选）。** MCP 提供工具。[cc-orchestrator](skills/cc-orchestrator/SKILL.md) 给 Codex 提供使用这些工具的工作流程。

   ```powershell
   $skillDir = Join-Path $HOME '.agents/skills/cc-orchestrator'
   New-Item -ItemType Directory -Force -Path $skillDir | Out-Null
   Invoke-WebRequest -UseBasicParsing 'https://raw.githubusercontent.com/Xiaobai123977/cc-gateway/main/skills/cc-orchestrator/SKILL.md' -OutFile (Join-Path $skillDir 'SKILL.md')
   ```

重启 Codex 后，可先发一句「请用 cc-gateway 的 `task_list` 查看当前任务」。注册其他客户端见 [MCP 接入](#mcp-接入)。

### 让 Codex 主动参考 Skill

安装后，Agent 仍可能不会主动加载 Skill。自动选择取决于提示和 Skill 描述，例如「生成项目拓扑」有时会被理解为写一份 Mermaid 架构文档。经常用 cc-gateway 时，建议把下面这条偏好加到 Codex 的全局 `~/.codex/AGENTS.md`。如果配置了 `CODEX_HOME`，请使用该目录下的全局指引文件。

> 处理软件开发任务，或在用户明确要求生成、更新或审查项目拓扑、开展多智能体协作或使用子代理时，先参考 `$cc-orchestrator` Skill，再按任务范围和授权决定是否委派。

单次任务可以在提示里显式指定 Skill，例如「`$cc-orchestrator` 根据源码生成项目完整拓扑，输出仓库根目录的 `.cc-topology.json`，并用 `topology_view` 校验」。

## 编译与启动

需要 Go 1.25 或更新版本。真实任务使用本机已安装、已授权的 Claude Code CLI 及其现有认证和权限配置。

```powershell
go test ./...
go build ./...
go build -trimpath -o bin/cc-gateway.exe ./cmd/cc-gateway
.\bin\cc-gateway.exe --no-tray
```

macOS / Linux 使用 `go build -trimpath -o bin/cc-gateway ./cmd/cc-gateway`，然后运行 `./bin/cc-gateway`。二进制已内嵌看板资源。

- 浏览器仪表盘默认位于 [127.0.0.1:8765](http://127.0.0.1:8765/)。
- `--addr 127.0.0.1:9000` 修改监听地址。网关使用当前用户权限运行 Claude Code，提供无认证的本地 MCP 接口，适用于可信客户端。默认监听回环地址。
- `--claude <路径>` 指定 Claude 原生可执行文件。Windows 自动识别当前 npm 包中的原生 `claude.exe`。如果使用其他包装脚本，请指定其对应的原生可执行文件。
- `--history ./history.jsonl` 保存任务元数据、会话 ID 和事件摘要。默认只保存在内存。启用后，重启会加载每个任务最近 200 条事件，并将意外退出时未完成的轮次置为 `failed`。一个历史文件供一个守护进程使用，其中可能包含工作目录、工具参数、输出片段和追加的系统提示。
- `--data-dir <目录>` 覆盖最近仓库记录和托盘日志的数据目录。macOS 和 Linux 默认使用系统用户配置目录下的 `cc-gateway`。同一个数据目录供一个守护进程使用。
- 通过 Ctrl+C 停止服务。Unix 向子进程组发送 SIGINT，Windows 通过 Claude 的流式输入发送中断请求。宽限期后仍未退出的 Claude 进程会被强制停止。

## Windows 绿色版

从 [Releases](https://github.com/Xiaobai123977/cc-gateway/releases) 下载 `cc-gateway.exe` 后可直接双击启动。默认在 `127.0.0.1:8765` 运行，启动成功后打开仪表盘。托盘左键打开仪表盘，右键可查看状态、复制 MCP 地址、重启服务或退出。相同监听地址再次启动时会打开已有实例的仪表盘。启动器可加 `--silent` 跳过首次自动打开。

托盘将数据写到 EXE 同级的 `cc-gateway-data`。目录不可写时改用 `%LOCALAPPDATA%\cc-gateway`。托盘日志为 `cc-gateway.log`，达到约 2 MiB 时轮转并保留一份备份。任务事件可另用 `--history` 保存。重启或退出会中断运行中的 Claude Code 任务，未启用 `--history` 时任务列表随服务重启清空。

在 PowerShell 中用 `.\cc-gateway.exe --no-tray` 从终端运行。通过托盘复制的地址可填入主 Agent 的 Streamable HTTP MCP 配置，默认是 `http://127.0.0.1:8765/mcp`。仅支持 stdio 的客户端仍可用 `cc-gateway.exe mcp-stdio`。

Windows 可执行 `powershell -File scripts/build-windows.ps1` 打包。Linux 和 macOS 可执行 `sh scripts/build-windows.sh` 交叉编译。两个脚本均生成 `dist/cc-gateway.exe` 并输出大小。更换 `internal/tray/icon.ico` 后，可分别用 `-RefreshIcon` 或 `--refresh-icon` 同步 EXE 的内嵌资源。

## MCP 接入

| 传输 | 入口 |
| --- | --- |
| Streamable HTTP | `http://127.0.0.1:8765/mcp` |
| 旧版 HTTP + SSE | `http://127.0.0.1:8765/sse` |
| stdio | 同一个二进制的 `mcp-stdio` 子命令，守护进程需先启动 |

Claude Code 接入 Streamable HTTP 的示例。

```sh
claude mcp add --transport http cc-gateway http://127.0.0.1:8765/mcp
```

支持 `mcpServers` 配置的 stdio 客户端示例。

```json
{
  "mcpServers": {
    "cc-gateway": {
      "command": "D:/CC/bin/cc-gateway.exe",
      "args": ["mcp-stdio", "--addr", "127.0.0.1:8765"]
    }
  }
}
```

## 工具与状态

| 工具 | 参数 | 行为 |
| --- | --- | --- |
| `task_start` | `workdir`, `prompt`。可选 `title`, `permission_mode`, `max_turns`, `system_prompt` | 异步启动并返回任务 ID。默认使用 Claude Code 的 `auto` 权限模式，由 Claude Code 自动审批。省略 `max_turns` 或传 `0` 时，网关不设轮数上限。 |
| `task_continue` | `task_id`, `prompt`。可选 `max_turns` | 对已有会话的 `idle`、`aborted` 或 `failed` 任务开启新一轮。沿用任务的权限模式，省略 `max_turns` 或传 `0` 时，网关不设轮数上限。 |
| `task_list` | 可选 `status_filter` | 返回任务摘要。支持 `all`、`active`、`idle`。 |
| `task_wait` | `task_id`。可选 `timeout_sec` | 等待当前轮完成，默认 25 秒，最长 55 秒。超时返回进度和最近三次工具调用。 |
| `task_inspect` | `task_id`。可选 `tail` | 查询最近的结构化事件，默认 20 条，最多 200 条。 |
| `task_interrupt` | `task_id`。可选 `redirect_prompt` | 先等待旧进程退出。有会话 ID 时可用纠偏提示恢复。 |

同一实际工作目录的活跃任务会标记 `concurrent_workdir_warning`，两边的任务均可执行。MCP 响应提供结构化 JSON，也包含 JSON 文本以兼容旧客户端。最终结果是最多 4096 字节的摘要，工具记录和事件片段也有长度限制。等待绑定调用时的轮次，纠偏时旧的等待会收到 `aborted`。

主 Agent 可直接加载 [cc-orchestrator Skill](skills/cc-orchestrator/SKILL.md)。单元测试使用模拟 JSON 流和子进程，无需 Claude 凭据。

## Git 隔离与拓扑

隔离任务需要本机 Git 及有效的 Git 提交身份。给 `task_start` 传入 `isolate: true`，网关会基于当前主工作区分支或显式的 `base_branch` 在系统临时目录创建 `cc-task/<task_id>`。`symlink_paths` 可映射主工作区内未纳入任务分支的路径，例如 `.env` 或 `node_modules`。链接指向共享内容，适合仅供读取的依赖。Windows 创建链接需要相应的系统权限。

将拓扑文件作为 `.cc-topology.json` 或 `.cc-topology.yaml` 提交到基准分支根目录。可从 [拓扑示例](examples/topology.example.json) 起步，编辑器可加载 [JSON Schema](schemas/topology.schema.json)。锚点使用相对仓库根目录的斜杠路径。`*` 和 `?` 匹配单个路径段，`**` 跨目录，目录路径可以以 `/` 结尾。

在仪表盘选择「拓扑」并输入仓库目录。成功加载的合法拓扑会被记入 `recent_repos.json`。点击快捷仓库标签会重新读取硬盘上的文件，点击 × 可从历史中移除。对应接口为 `GET /api/topology/repos` 和 `DELETE /api/topology/repos?workdir=...`，删除也支持 JSON 请求体 `{"workdir":"..."}`。

画布一次展示一层。用节点上的「下钻」和面包屑切换层级，点击节点或连线打开契约面板，节点可按上游和下游高亮。拖动节点后的坐标和批注分别按仓库保存在当前浏览器，可在批注篮中定位、删除和复制。把导出的语义坐标交给加载了 [cc-orchestrator Skill](skills/cc-orchestrator/SKILL.md) 的主 Agent，即可按拓扑契约定位代码。

| 工具 | 参数 | 行为 |
| --- | --- | --- |
| `topology_view` | `workdir`。可选 `node_id`、`depth`、`validate` | 浏览节点、数据流和运行占用。默认校验并返回两层。 |
| `task_diff` | `task_id`。可选 `include_patch`、`max_bytes` | 查看当前改动、最近验收回执和 `gate_stale`。补丁默认关闭，开启时默认最多 16,000 字节。 |
| `task_verify` | `task_id`。可选 `force_rerun`、`extra_commands`、`verify_steps` | 对待命或已中断的任务运行静态检查和测试，返回精简回执。 |
| `task_merge` | `task_id`。可选 `commit_message`、`cleanup`、`confirm_contract_unchanged`、`force_rerun`、`skip_verify` | 验收通过后自动提交并串行合入本地分支，默认清理已合入的工作区。 |
| `task_cleanup` | `task_id`，可选 `force` | 移除非活跃任务的工作区和分支。丢弃未合入提交或本地文件需要 `force: true`。 |

`task_start(node_id=...)` 会启用隔离和节点占用检查，将目标、直属上下游和允许修改的路径附加到 Claude 的系统提示。合入会检查原始锚点范围、候选拓扑和锚点存活性，再检查常见源码签名变化。`confirm_contract_unchanged` 只覆盖签名启发式检查。门禁阻止对未声明写入关系的 store 锚点文件的提交。运行时数据访问遵循节点提示和 Claude 的权限模式。

合入要求目标分支工作区干净。若发生冲突，网关回滚目标分支并保留任务工作区供修复。隔离任务的状态由 `--history` 恢复，建议在跨守护进程重启的工作流中启用历史。

## 自动化验收

在拓扑文档顶层或 `process` 节点中加入 `verify`。步骤可用 `argv` 直接执行，或用 `command` 交给系统 Shell。网关以当前用户身份在任务工作区运行命令。

```json
{
  "verify": {
    "steps": [
      {"name": "Go 单元测试", "argv": ["go", "test", "./..."], "timeout_sec": 120}
    ]
  }
}
```

验收从目标节点向祖先和文档顶层收集步骤，同名保留离目标最近的一项。`inherit_root: false` 停止继承。`workdir_rel` 指定工作区内子目录，超时默认 60 秒，最长 300 秒。`required: false` 的失败显示为警告。未声明步骤时跳过动态验收。

隔离任务用基准提交里的验收计划，普通 Git 任务查看当前 `HEAD`。`task_verify` 可用 `verify_steps` 临时替换计划，或用 `extra_commands` 追加临时检查。合入时始终检查静态契约，并在代码树与计划都匹配时复用动态回执。Git 忽略文件和配置的共享链接不计入代码树指纹，依赖这些内容的测试可传 `force_rerun: true` 强制重跑。经用户同意可用 `skip_verify: true` 跳过动态验收。

合入被拒绝时返回 `gate_failed` 和失败阶段，保留工作区供修复。任务详情的「门禁验收 Checks」可展开每步原始日志，日志落在数据目录的 `verify-logs`。
