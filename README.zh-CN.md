# cc-gateway

[English](./README.md) | 简体中文

[![Software DOI](https://zenodo.org/badge/DOI/10.5281/zenodo.24788429.svg)](https://doi.org/10.5281/zenodo.24788429)
[![Whitepaper DOI](https://zenodo.org/badge/DOI/10.5281/zenodo.24719357.svg)](https://doi.org/10.5281/zenodo.24719357)

用 Go 编写的本地 Claude Code 任务网关。主 Agent 通过 MCP 异步派发 Claude Code CLI 任务，内嵌仪表盘用来查看任务、审阅仓库拓扑和记录批注。Windows 版带托盘，Linux 版提供静态二进制、安装脚本和 systemd 用户服务。

## 快速开始

### Linux

1. **安装并启动网关。** 安装脚本默认装到 `~/.local/bin`，Release 带 `SHA256SUMS` 时会校验。

   ```sh
   curl -fsSL https://raw.githubusercontent.com/Xiaobai123977/cc-gateway/main/scripts/install.sh | sh
   ~/.local/bin/cc-gateway --open
   ```

   `--open` 用 `xdg-open` 打开[本地仪表盘](http://127.0.0.1:8765/)，装到别的目录就改前面的路径。在服务器上可以不传这个参数，直接访问地址。也可以从 Releases 下载 `cc-gateway-linux-amd64` 或 `cc-gateway-linux-arm64`，`chmod +x` 后运行。只想看仪表盘的话，做完这一步就行。
2. **让 Codex 调用网关。** 保持网关运行。实际派发任务前，确保本机已安装并登录 Claude Code。

   ```sh
   codex mcp add cc-gateway --url http://127.0.0.1:8765/mcp
   ```

3. **安装编排 Skill（可选）。** MCP 负责提供工具；[cc-orchestrator](skills/cc-orchestrator/SKILL.md) 给 Codex 一套使用这些工具的工作流程。

   ```sh
   mkdir -p ~/.agents/skills/cc-orchestrator
   curl -fsSL 'https://raw.githubusercontent.com/Xiaobai123977/cc-gateway/main/skills/cc-orchestrator/SKILL.md' -o ~/.agents/skills/cc-orchestrator/SKILL.md
   ```

### Windows

1. **启动网关。** 下载 [Windows x64 绿色版](https://github.com/Xiaobai123977/cc-gateway/releases/latest/download/cc-gateway.exe)，双击 `cc-gateway.exe`，启动后会打开[本地仪表盘](http://127.0.0.1:8765/)。只想看托盘和仪表盘的话，做完这一步就行。
2. **让 Codex 调用网关。** 保持网关运行，在 PowerShell 执行下面的命令。实际派发任务前，确保本机已安装并登录 Claude Code。

   ```powershell
   codex mcp add cc-gateway --url http://127.0.0.1:8765/mcp
   ```

3. **安装编排 Skill（可选）。** MCP 负责提供工具；[cc-orchestrator](skills/cc-orchestrator/SKILL.md) 给 Codex 一套使用这些工具的工作流程。

   ```powershell
   $skillDir = Join-Path $HOME '.agents/skills/cc-orchestrator'
   New-Item -ItemType Directory -Force -Path $skillDir | Out-Null
   Invoke-WebRequest -UseBasicParsing 'https://raw.githubusercontent.com/Xiaobai123977/cc-gateway/main/skills/cc-orchestrator/SKILL.md' -OutFile (Join-Path $skillDir 'SKILL.md')
   ```

重启 Codex 后，可先发一句「请用 cc-gateway 的 `task_list` 查看当前任务」。注册其他客户端见 [MCP 接入](#mcp-接入)。

### 让 Codex 主动参考 Skill

安装 cc-gateway 之后，Agent 仍然可能不会自己加载这个 Skill，因为 Agent 是否自动加载取决于提示和 Skill 描述，比如「生成项目拓扑」有时会被理解成写一份 Mermaid 架构文档。经常用 cc-gateway 的话，可以把下面这句加到 Codex 的全局 `~/.codex/AGENTS.md`（配置了 `CODEX_HOME` 就用那个目录下的全局指引文件）。

> 处理软件开发任务，或在用户明确要求生成、更新或审查项目拓扑、开展多智能体协作或使用子代理时，先参考 `$cc-orchestrator` Skill，再按任务范围和授权决定是否委派。

单次任务可以在提示里点名 Skill，比如「`$cc-orchestrator` 根据源码生成项目完整拓扑，输出仓库根目录的 `.cc-topology.json`，并用 `topology_view` 校验」。

## 编译与启动

需要 Go 1.25 或更新版本。真实任务用的是本机已安装、已授权的 Claude Code CLI，以及它现有的认证和权限配置。

Windows：

```powershell
go test ./...
go build ./...
go build -trimpath -o bin/cc-gateway.exe ./cmd/cc-gateway
.\bin\cc-gateway.exe --no-tray
```

Linux / macOS：

```sh
go test ./...
go build ./...
go build -trimpath -o bin/cc-gateway ./cmd/cc-gateway
./bin/cc-gateway --no-tray --open
```

二进制内嵌了看板资源。Linux 的 amd64/arm64 发布物用 `sh scripts/build-linux.sh` 生成，见 [Linux 服务与后台运行](#linux-服务与后台运行)。发布物是 `CGO_ENABLED=0` 静态构建；直接用 `go build` 可能得到动态链接的二进制。

- 浏览器仪表盘默认位于 [127.0.0.1:8765](http://127.0.0.1:8765/)。
- `--addr 127.0.0.1:9000` 修改监听地址。网关使用当前用户权限运行 Claude Code，提供无认证的本地 MCP 接口，适用于可信客户端。默认监听回环地址。
- `--open` 启动成功后用系统默认浏览器打开仪表盘：Linux 调 `xdg-open`，macOS 调 `open`，Windows 走 Shell 打开。没有桌面环境时只记一条失败日志，服务照常运行。
- `--claude <路径>` 指定 Claude 原生可执行文件。Windows 会自动在 npm 包里找 `claude.exe`；Linux/macOS 默认从 `PATH` 找 `claude`，用 mise、asdf 或其他包装脚本安装时可以直接指定原生可执行文件。
- `--history ./history.jsonl` 把任务元数据、会话 ID 和事件摘要存到本地。默认只放在内存里。启用后，重启会恢复每个任务最近 200 条事件，并把意外退出时还没跑完的轮次标成 `failed`。一个历史文件只给一个守护进程用，里面可能有工作目录、工具参数、输出片段和追加的系统提示。历史文件所在的目录要事先建好。
- `--data-dir <目录>` 换掉最近仓库记录、验收日志和托盘日志用的数据目录。Linux 默认是 `$XDG_CONFIG_HOME/cc-gateway`，通常是 `~/.config/cc-gateway`；macOS 用系统用户配置目录。一个数据目录只给一个守护进程用。
- 用 Ctrl+C、`SIGTERM` 或关掉终端（`SIGHUP`）停服务。Unix 会给子进程组发 SIGINT，宽限期（默认 3 秒）过了还没退出的 Claude 进程会被强制结束。Windows 通过 Claude 的流式输入发中断请求。

## Windows 绿色版

从 [Releases](https://github.com/Xiaobai123977/cc-gateway/releases) 下载 `cc-gateway.exe`，双击就能启动，默认监听 `127.0.0.1:8765`，启动成功后自动打开仪表盘。托盘左键打开仪表盘；右键菜单可以看状态、复制 MCP 地址、重启服务或退出。用同一个地址再启动一次，会打开已经在跑的实例的仪表盘。启动器加 `--silent` 可以跳过首次自动打开。

托盘把数据写在 EXE 同级的 `cc-gateway-data`，目录不可写时改用 `%LOCALAPPDATA%\cc-gateway`。托盘日志是 `cc-gateway.log`，涨到约 2 MiB 时轮转一次，保留一份备份。任务事件可以另用 `--history` 保存。重启或退出会中断正在跑的 Claude Code 任务；没开 `--history` 时，任务列表会随服务重启清空。

在 PowerShell 里用 `.\cc-gateway.exe --no-tray` 从终端运行。托盘复制出来的地址可以直接填进主 Agent 的 Streamable HTTP MCP 配置，默认是 `http://127.0.0.1:8765/mcp`。只支持 stdio 的客户端仍然可以用 `cc-gateway.exe mcp-stdio`。

Windows 上用 `powershell -File scripts/build-windows.ps1` 打包，Linux 和 macOS 上用 `sh scripts/build-windows.sh` 交叉编译，两个脚本都会生成 `dist/cc-gateway.exe` 并打印大小。换了 `internal/tray/icon.ico` 之后，用 `-RefreshIcon` 或 `--refresh-icon` 同步 EXE 里的内嵌资源。

## Linux 服务与后台运行

### 发布流程

推送 `v*` 标签后，GitHub Actions 自动跑测试、构建 linux/amd64、linux/arm64 和 Windows 产物、写入三平台 `SHA256SUMS`，再创建 GitHub Release：

```sh
git tag v0.9.0
git push origin v0.9.0
```

工作流在 `.github/workflows/release.yml`，版本号从标签注入 `mcp.Version`，构建完成后会校验 `--version` 输出版本与标签一致。`main` 分支和 PR 由 `.github/workflows/ci.yml` 跑 vet、测试和三平台交叉编译。

AUR 的 `cc-gateway-bin` 包在 Release 创建后更新：

```sh
sh packaging/aur/bump.sh v0.9.0          # 刷新 PKGBUILD 和 .SRCINFO
# 把 PKGBUILD、bump.sh、cc-gateway.service、LICENSE、NOTICE、.SRCINFO 推到
# ssh://aur@aur.archlinux.org/cc-gateway-bin.git
```

### 构建与发布物

```sh
sh scripts/build-linux.sh              # amd64 + arm64
sh scripts/build-linux.sh arm64        # 只构建 arm64
```

输出 `dist/cc-gateway-linux-amd64`、`dist/cc-gateway-linux-arm64` 和 `dist/SHA256SUMS`（只包含本次构建的架构）。本地发布时把这三个文件一起传上 GitHub Release，安装脚本会到 `releases/latest/download` 或 `releases/download/<tag>` 找它们。这些二进制是 `CGO_ENABLED=0` 静态构建。

### 安装脚本

```sh
sh scripts/install.sh
sh scripts/install.sh --version v0.8.0 --dir "$HOME/bin"
```

默认装到 `~/.local/bin/cc-gateway`，可以用 `--dir` 或 `CC_GATEWAY_INSTALL_DIR` 换目录。`CC_GATEWAY_BASE_URL` 指向镜像或内网发布服务器，比如下载代理的根地址。Release 带了 `SHA256SUMS` 就校验，没有的话只打一条警告，不挡安装。

Arch Linux 也可以从 AUR 装 `cc-gateway-bin`（预编译二进制，附带 systemd 用户服务）。

### systemd 用户服务

```sh
mkdir -p ~/.config/systemd/user
cp scripts/cc-gateway.service ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now cc-gateway
```

服务默认执行 `~/.local/bin/cc-gateway --no-tray`，unit 里已经把 `~/.local/bin` 加进了服务的 `PATH`。装到别的位置，或者 `claude` 由 mise、asdf 这类版本管理器提供时，改 unit 的 `Environment` 和 `ExecStart`。mise 管理的真实二进制在 `~/.local/share/mise/installs/claude/*/claude`，直接用它补 `--claude` 最省事。看日志用 `journalctl --user -u cc-gateway -f`；想注销后继续跑，执行 `loginctl enable-linger "$USER"`。

数据目录是 `~/.config/cc-gateway`，放最近仓库记录和 `verify-logs`。要在重启后保留任务，先建好目录，再把 unit 里的 `ExecStart` 换成下面这行：

```sh
mkdir -p ~/.local/share/cc-gateway
# ExecStart=%h/.local/bin/cc-gateway --no-tray --history %h/.local/share/cc-gateway/history.jsonl
```

关掉终端（`SIGHUP`）、按 Ctrl+C 或执行 `systemctl --user stop`，都会先取消正在跑的任务，宽限期（默认 3 秒）过后再强制结束 Claude 进程组。前台运行时 `SIGHUP` 和 Ctrl+C 一样触发优雅停止；交给 systemd 托管后，停止请用 `systemctl --user stop`。机器没有桌面环境时别传 `--open`。

## MCP 接入

| 传输 | 入口 |
| --- | --- |
| Streamable HTTP | `http://127.0.0.1:8765/mcp` |
| 旧版 HTTP + SSE | `http://127.0.0.1:8765/sse` |
| stdio | 同一个二进制的 `mcp-stdio` 子命令，守护进程需先启动 |

Claude Code 接入 Streamable HTTP：

```sh
claude mcp add --transport http cc-gateway http://127.0.0.1:8765/mcp
```

支持 `mcpServers` 配置的 stdio 客户端：

```json
{
  "mcpServers": {
    "cc-gateway": {
      "command": "/home/you/.local/bin/cc-gateway",
      "args": ["mcp-stdio", "--addr", "127.0.0.1:8765"]
    }
  }
}
```

Windows 客户端把 `command` 换成 `cc-gateway.exe` 的绝对路径，比如 `D:/CC/bin/cc-gateway.exe`。

## 工具与状态

| 工具 | 参数 | 行为 |
| --- | --- | --- |
| `task_start` | `workdir`, `prompt`。可选 `title`, `permission_mode`, `max_turns`, `system_prompt` | 异步启动，立刻返回任务 ID。默认走 Claude Code 的 `auto` 权限模式，由 Claude Code 自己审批。`max_turns` 省略或传 `0` 就不限轮数。 |
| `task_continue` | `task_id`, `prompt`。可选 `max_turns` | 给 `idle`、`aborted` 或 `failed` 任务再开一轮，沿用原来的权限模式。`max_turns` 规则和 `task_start` 相同。 |
| `task_list` | 可选 `status_filter` | 列出任务摘要，`status_filter` 可以取 `all`、`active`、`idle`。 |
| `task_wait` | `task_id` 或 `task_ids`。可选 `timeout_sec` | 等单任务或最多 32 个任务中最早就绪的结果。批量等待同时返回 `other_tasks`。默认 25 秒，上限 55 秒。 |
| `task_inspect` | `task_id`。可选 `tail` | 查最近的结构化事件，默认 20 条，最多 200 条。 |
| `task_interrupt` | `task_id`。可选 `redirect_prompt` | 先等旧进程退出；有会话 ID 时可以带纠偏提示恢复。 |

同一实际工作目录下有活跃任务时，两边都会带上 `concurrent_workdir_warning`，任务照常执行。MCP 响应里有结构化 JSON，也附带一份 JSON 文本给旧客户端。最终结果是上限 4096 字节的摘要，工具记录和事件片段也有长度上限。`task_wait` 等的是调用时绑定的那一轮；纠偏后，旧的等待会收到 `aborted`。

主 Agent 可以直接加载 [cc-orchestrator Skill](skills/cc-orchestrator/SKILL.md)。单元测试用模拟 JSON 流和子进程，不需要 Claude 凭据。

## Git 隔离与拓扑

隔离任务需要本机装有 Git。缺少提交身份时，网关会为该次 Git 命令补上默认身份。给 `task_start` 传 `isolate: true`，网关会从当前主工作区的分支或显式指定的 `base_branch` 出发，在系统临时目录建一个 `cc-task/<task_id>`。`symlink_paths` 可以映射 `node_modules` 等未跟踪的依赖。链接指向共享内容，应按只读依赖使用。Windows 上建链接需要相应的系统权限。

把拓扑文件以 `.cc-topology.json` 或 `.cc-topology.yaml` 的名字提交到基准分支根目录。可以从[拓扑示例](examples/topology.example.json)起步，编辑器可以加载 [JSON Schema](schemas/topology.schema.json)。锚点路径相对仓库根目录，用斜杠分隔；`*` 和 `?` 匹配一个路径段，`**` 跨目录，目录路径可以以 `/` 结尾。

在仪表盘点「拓扑」并输入仓库目录。加载成功的合法拓扑会记进 `recent_repos.json`。点快捷仓库标签会重新读硬盘上的文件，点 × 从历史里移除。对应接口是 `GET /api/topology/repos` 和 `DELETE /api/topology/repos?workdir=...`，删除也支持 JSON 请求体 `{"workdir":"..."}`。

拓扑以 `nodes` 声明卡片，以顶层 `edges` 记录实际连线。用 `legend` 定义卡片样式、连线图层和默认显隐，用 `auxiliary_paths` 登记仓库外围文件。网关读取旧版文件时会在内存中转换节点类型与连线。

拓扑视图和任务审查报告的 `diagnostics` 提示链路断头、悬空引用和未覆盖的配套文件等问题。可选的 `probe` 用来记录真实观察或无法探测的原因。仪表盘在绑定任务的详情中显示告警状态和处置理由。

画布一次展示一层并自动聚合跨子树连线。用「下钻」和面包屑切换层级，点击汇总边查看底层连线。节点血缘高亮沿开启的图层追踪。拖动节点后的坐标和批注分别按仓库保存在当前浏览器，可在批注篮中定位、删除和复制。把导出的语义坐标交给加载了 [cc-orchestrator Skill](skills/cc-orchestrator/SKILL.md) 的主 Agent，即可按拓扑契约定位代码。

| 工具 | 参数 | 行为 |
| --- | --- | --- |
| `topology_view` | `workdir`。可选 `node_id`、`depth`、`validate` | 浏览节点树、动态图例、当前层投影及节点占用。默认校验并返回两层节点。 |
| `task_diff` | `task_id`。可选 `include_patch`、`max_bytes` | 看当前改动、最近一次验收回执和 `gate_stale`。补丁默认不返回，要的话默认上限 16,000 字节。 |
| `task_verify` | `task_id`。可选 `force_rerun`、`extra_commands`、`verify_steps`、`include_patch`、`max_bytes` | 扫描告警并执行待命或已中断任务的验收计划。 |
| `task_handle_warnings` | `task_id`、`dispositions` | 为当前快照上的告警记录 `ignore` 处置和非空理由。 |
| `task_merge` | `task_id`。可选 `dispositions`、`commit_message`、`cleanup`、`force_rerun`、`skip_verify` | 告警闭环后合入本地分支，默认清理合完的工作区。 |
| `task_cleanup` | `task_id`，可选 `force` | 删掉非活跃任务的工作区和分支。要丢未合入的提交或本地文件，得传 `force: true`。 |

`task_start(node_id=...)` 会启用隔离，并把目标、相关连线和原定范围附加到 Claude 的系统提示。同节点的任务各有独立工作树，新启动任务通过 `concurrent_node_warning` 和 `concurrent_node_task_ids` 获知活跃任务。

合入要求目标分支工作区干净。Git 预检会高亮代码和拓扑里的冲突，实际合并遇到冲突时会回滚目标工作区。使用 `--history` 可在进程重启后恢复任务和处置记录。

## 自动化验收

在拓扑文档顶层或任意节点中加入 `verify`。步骤可用 `argv` 直接执行，或用 `command` 交给系统 Shell（Linux/macOS 使用 `sh -c`）。网关以当前用户身份在任务工作区运行命令。

```json
{
  "verify": {
    "steps": [
      {"name": "Go 单元测试", "argv": ["go", "test", "./..."], "timeout_sec": 120}
    ]
  }
}
```

验收会从目标节点一路往祖先和文档顶层收集步骤，同名的只留离目标最近的那一项。`inherit_root: false` 让继承停在这里。`workdir_rel` 指定工作区内的子目录，超时默认 60 秒、最长 300 秒。`required: false` 的步骤失败只显示警告。没声明任何步骤就跳过动态验收。

隔离任务用基准提交里的验收计划，普通 Git 任务用当前 `HEAD`。`task_verify` 支持用 `verify_steps` 临时替换计划，或用 `extra_commands` 追加步骤。业务告警出现时验收照常运行，失败步骤产生 `verify_failed`。合入会重查静态告警，代码树和计划一致时可以复用通过的验收。测试依赖 Git 忽略的文件或共享链接时，可传 `force_rerun: true`。显式跳过已声明计划会产生一条 `verify_skipped` 告警。

追加验收失败也会保留在当前代码树的告警中。可重跑同一步骤消除失败，或附理由处置。

用 `task_diff` 和 `task_verify` 查看 `hard_errors`、`warnings` 和 `open_warning_count`。同次合并应包含代码与对应拓扑。警告可通过修复消除，也可提交 `{warning_id, action: "ignore", reason}` 记录处置。处置绑定 `tree_hash`，工作树变更后重新审查。仍有待处理项时，合入返回 `warnings_open` 和具体明细。成功合入会返回已处置告警，并把理由写入 Git 合并提交和任务历史。任务详情能展开原始验收日志，文件位于数据目录的 `verify-logs`。

## Architecture Whitepaper & Citation

使用 cc-gateway v0.8.2 的研究，请引用[软件归档（10.5281/zenodo.24788429）](https://doi.org/10.5281/zenodo.24788429)。讨论拓扑驱动的派发方法、工作树隔离或本地 PR 门禁设计时，请引用[技术架构白皮书（10.5281/zenodo.24719357）](https://doi.org/10.5281/zenodo.24719357)。

```bibtex
@software{ccgateway_software,
  author    = {从, 宸},
  title     = {{cc-gateway}: Topology-Driven Dispatch and Gated Local Merges for Stateless Coding Agents},
  year      = {2026},
  publisher = {Zenodo},
  version   = {v0.8.2},
  doi       = {10.5281/zenodo.24788429},
  url       = {https://doi.org/10.5281/zenodo.24788429}
}

@techreport{ccgateway_whitepaper,
  author      = {从, 宸},
  title       = {cc-gateway 技术架构白皮书：拓扑驱动的无状态 Agent 派发与本地隔离 PR 门禁},
  year        = {2026},
  institution = {Zenodo},
  doi         = {10.5281/zenodo.24719357},
  url         = {https://doi.org/10.5281/zenodo.24719357}
}
```

## License & Attribution

当前仓库源码采用 Apache License 2.0。分发源码或二进制时，请按许可证条款保留适用的版权和署名声明。第三方组件遵循各自的许可证。参见 [LICENSE](./LICENSE) 和 [NOTICE](./NOTICE)。

研究或技术文档中使用本项目时，请引用上方对应的软件版本或白皮书。两个 DOI 指向已发布的归档记录。
