# cc-gateway

[English](./README.md) | 简体中文

[![Software DOI](https://zenodo.org/badge/DOI/10.5281/zenodo.24718046.svg)](https://doi.org/10.5281/zenodo.24718046)
[![Whitepaper DOI](https://zenodo.org/badge/DOI/10.5281/zenodo.24719357.svg)](https://doi.org/10.5281/zenodo.24719357)
[v2.0.3 发布版](https://github.com/Xiaobai123977/cc-gateway/releases/tag/v2.0.3) · [v2.0.0 Zenodo 归档](https://doi.org/10.5281/zenodo.24887629)

**cc-gateway** 是用 Go 编写的本地 ACP（Agent Client Protocol）子代理编排网关，通过 MCP 让主 Agent 在同一个 Git 仓库上并行派发多个无状态 ACP 兼容子代理（默认对接本机 MiniMax Code `mcode acp`，也可指向任意标准 ACP CLI）。新启动的子代理不继承其他会话的聊天记录，而是从仓库分片拓扑获取有界导航上下文，在独立的 Git Worktree 内自由编辑与自检，最终通过确定性的防腐债务门禁与最终候选树验收后再合入基准分支。

## 目录

- [核心架构（v2.0）](#核心架构v20)
- [快速开始](#快速开始)
- [MCP 接入与编排 Skill](#mcp-接入与编排-skill)
- [MCP 五项工具参考](#mcp-五项工具参考)
- [命令行参数与子任务 CLI](#命令行参数与子任务-cli)
- [JSON 分片拓扑与债务门禁](#json-分片拓扑与债务门禁)
- [自动化验收与最终树合入](#自动化验收与最终树合入)
- [内嵌三面板仪表盘](#内嵌三面板仪表盘)
- [Windows 绿色版与 Linux 后台部署](#windows-绿色版与-linux-后台部署)
- [从 v0.9.x 升级到 v2.0.0](#从-v09x-升级到-v200)
- [引用与许可证](#引用与许可证)

## 核心架构（v2.0）

cc-gateway v2.0 将**导航**、**隔离执行**与**合入治理**彻底解耦为四个明确机制：

1. **有界拓扑导航（不继承聊天历史）**：通过 `worker(node_ids=[...])` 绑定一个或多个模块节点。网关从任务基准版本提取对应子树、关联边、相邻节点、代码锚点、分片路径与继承的外部依赖作为导航提示。上下文超出 **16 KiB** 预算时逐步软裁剪，并在派发响应中返回 `context_warning`。
2. **工作树内自由编辑（取消编辑 Hook 围栏）**：所有绑定节点或传 `isolate: true` 的任务都在独立分支（`cc-task/<task_id>`）和临时 Git Worktree 中运行。v2.0 移除了事前文件范围 Hook、`worker explain`、`dispositions` 与 `skip_verify`：子代理可在自己的工作树内自由跨模块重构，同时网关在 ACP 权限回调与协议提示中阻止递归调用 `cc-gateway` MCP。
3. **子任务自检防火墙（`worker submit`）**：子代理在结束本轮前通过回环 CLI（`CC_GATEWAY_BIN`）运行 `worker submit`。网关自动执行拓扑校验、债务差值扫描、最新基准合并预检与声明测试；底层问题直接内联退回子代理原地修复，通过后才交差通知主 Agent。
4. **单调防腐债务门禁与无锁 CAS 终审合入**：合入前在最终合并候选树（`T_final`）上强制校验两条客观不变量：
   - **不新增阻断债务**：最终候选树中的阻断项只能持平或减少。
   - **改动文件零残留阻断项**：本次任务须清理改动文件上的阻断项。

   声明测试在仓库锁外执行；推进基准分支前同时核对基准引用与任务树哈希（CAS），遇到并发变更时返回可重试错误而非覆写提交。

### 派发上下文实测体积

在原始技术白皮书的三个真实仓库样本中，派发提示体积取决于所选节点的局部连接与契约细节，而非整个仓库体量：

| 仓库与绑定节点 | 仓库拓扑规模 | 节点局部投影 | 派发提示体积 |
| --- | ---: | ---: | ---: |
| APPstart（`turn-registry`） | 51 节点 / 96 边 | 1 边 / 1 邻接 | 2,152 bytes |
| UA3F（`runtime.config`） | 45 节点 / 85 边 | 3 边 / 3 邻接 | 3,252 bytes |
| k2p-tust-auth（`auth-cli`） | 29 节点 / 38 边 | 11 边 / 11 邻接 | 7,779 bytes |

统计口径为生成的拓扑提示 UTF-8 字节数（含固定协议指引，不含用户任务提示与额外系统提示）。[测量方法与案例研究](https://doi.org/10.5281/zenodo.24719357)

## 快速开始

实际派发任务前，请确保本机已安装并配置好 ACP 兼容子代理（默认使用 MiniMax Code `mcode acp`，也可通过 `--agent` 切换为任意标准 ACP 代理）。网关默认监听 `127.0.0.1:8765`，并以当前用户权限调用本地 ACP 代理；无认证的本地 MCP 端点仅面向可信本机客户端。

### Linux

```sh
curl -fsSL https://raw.githubusercontent.com/Xiaobai123977/cc-gateway/main/scripts/install.sh | sh
~/.local/bin/cc-gateway --open
```

- 安装脚本默认安装到 `~/.local/bin/cc-gateway`（可用 `--dir` 或 `CC_GATEWAY_INSTALL_DIR` 指定目录，`CC_GATEWAY_BASE_URL` 指定镜像源），Release 包含 `SHA256SUMS` 时自动校验。
- 也可从 [Releases](https://github.com/Xiaobai123977/cc-gateway/releases) 下载静态二进制 `cc-gateway-linux-amd64` 或 `cc-gateway-linux-arm64`，`chmod +x` 后直接运行。无桌面环境省略 `--open`，直接访问 [http://127.0.0.1:8765/](http://127.0.0.1:8765/)。
- Arch Linux 可直接从 AUR 安装 `cc-gateway-bin`（预编译静态二进制，附带 systemd 用户服务）。

### Windows

下载 [Windows x64 绿色版（cc-gateway.exe）](https://github.com/Xiaobai123977/cc-gateway/releases/latest/download/cc-gateway.exe)，双击即可在系统托盘启动并自动打开[本地仪表盘](http://127.0.0.1:8765/)（无黑框控制台）。
- 托盘左键打开仪表盘，右键菜单仅包含「退出」。
- 同地址再次双击会唤起已有实例的仪表盘，不重复拉起守护进程。
- 使用 `--silent` 跳过首次自动打开浏览器，或在 PowerShell 用 `.\cc-gateway.exe --no-tray` 前台运行。

### 从源码编译

需要 **Go 1.25** 或更高版本，二进制自动内嵌前端静态资源（`internal/web/static`）：

```sh
# Linux / macOS
go test ./...
go build -trimpath -o bin/cc-gateway ./cmd/cc-gateway
./bin/cc-gateway --no-tray --open
```

```powershell
# Windows (PowerShell)
go test ./...
go build -trimpath -o bin/cc-gateway.exe ./cmd/cc-gateway
.\bin\cc-gateway.exe --no-tray
```

## MCP 接入与编排 Skill

保持网关运行，通过 Streamable HTTP 接入 `http://127.0.0.1:8765/mcp`：

```sh
codex mcp add cc-gateway --url http://127.0.0.1:8765/mcp
claude mcp add --transport http cc-gateway http://127.0.0.1:8765/mcp
```

安装可选的 [`cc-orchestrator`](./skills/cc-orchestrator/SKILL.md) 编排 Skill，让 Codex 遵循「浅层查图 → 并行派发 → 批量等待 → 审阅合入」的标准流程：

```sh
# Linux / macOS
mkdir -p ~/.agents/skills/cc-orchestrator
curl -fsSL 'https://raw.githubusercontent.com/Xiaobai123977/cc-gateway/main/skills/cc-orchestrator/SKILL.md' -o ~/.agents/skills/cc-orchestrator/SKILL.md
```

```powershell
# Windows (PowerShell)
$skillDir = Join-Path $HOME '.agents/skills/cc-orchestrator'
New-Item -ItemType Directory -Force -Path $skillDir | Out-Null
Invoke-WebRequest -UseBasicParsing 'https://raw.githubusercontent.com/Xiaobai123977/cc-gateway/main/skills/cc-orchestrator/SKILL.md' -OutFile (Join-Path $skillDir 'SKILL.md')
```

重启客户端后，确认已按固定顺序发现五项工具：`topology`、`worker`、`wait`、`verify`、`merge`。

### 让 Codex 主动参考 Skill

若希望 Codex 在涉及多代理派发或拓扑维护时主动加载该 Skill，可将下面这句写入全局 `~/.codex/AGENTS.md`（设置了 `CODEX_HOME` 则写入对应目录下的 `AGENTS.md`）：

> 处理软件开发任务，或在用户明确要求生成、更新或审查项目拓扑、开展多智能体协作或使用子代理时，先参考 `$cc-orchestrator` Skill，再按任务范围和授权决定是否委派。

也可在单次对话里直接点名，例如：`"$cc-orchestrator 根据源码生成或维护 .cc-topology/ 分片拓扑，并用 coverage 核对债务"`。

## MCP 五项工具参考

`tools/list` 固定按 `topology`、`worker`、`wait`、`verify`、`merge` 返回，响应同时包含结构化 JSON 与文本 JSON 副本。

| 工具 | 参数 | 行为 |
| --- | --- | --- |
| `topology` | `workdir` 与 `task_id` 二选一（`mode="schema"` 两者皆可省略）；可选 `mode`（`shallow`、`node`、`lookup`、`coverage`、`deps`、`schema`）、`node_id`、`node_ids`（最多 16 个）、`depth`（根浅层默认 2，最大 3）、`path`、`line`、`symbol`、`query`、`quadrant`、`kind`、`limit`（默认 20，最大 50）、`offset`。 | 查询仓库或任务候选工作树：返回两级架构骨架、批量节点详情与实时源码行区间、文件/行号/符号归属反查、四象限债务分页、外部依赖过滤，或无仓库建图契约模板。 |
| `worker` | 能力查询：传 `list_capabilities: true`（可选 `workdir`）。新建（省略 `task_id` 或传 `"new"`）：`workdir`、`prompt`，可选 `node_ids`（兼容 `node_id`）、`model`、`thought_level`、`mode`、`config_options`、`isolate`、`base_branch`、`symlink_paths`、`title`、`permission_mode`（默认 `bypassPermissions`）、`max_turns`、`system_prompt`。已有任务：传 `task_id` 与 `prompt` 续跑（支持覆盖 `model`/`thought_level`/`mode`/`config_options`），或传 `interrupt: true` 中断（可附带 `redirect_prompt` 立即纠偏续跑）。 | 查询当前 ACP 代理可用模型/思考强度/模式，或异步启动、续跑、中断、纠偏 ACP 子代理轮次。绑定 `node_ids` 自动启用 Git Worktree 隔离。同目录并发活跃任务返回 `concurrent_workdir_warning`（同节点返回 `concurrent_node_warning`），不阻断运行。 |
| `wait` | `task_id` 或最多 32 个 `task_ids` 二选一；可选 `peek: true` 即时巡检。 | 最长阻塞 600 秒等待最早完成的轮次（每 18 秒发协议心跳）。默认 150 秒（`--cache-keepalive-sec`）返回精简 `keepalive`，客户端直接用返回的 `task_ids` 再次 `wait` 以刷新模型缓存。就绪轮次返回 `submitted`、`touched_modules`、有界 `diff_stat`（≤ 1 KiB，单列未跟踪文件）、`verify_status`、`tree_hash`、`resolved_debt_count`、`probe_updated` 与本轮 `Read` 工具去重数 `files_read`。 |
| `verify` | `task_id`；可选 `force_rerun`、`extra_commands`、`verify_steps`、`approve_verify_change`。 | 校验任务树静态债务并执行验收步骤，返回 `debt_delta`、有界 `blocking_debt` 与 `warnings` 预览、`touched_modules`、`tree_hash` 及步骤日志路径。 |
| `merge` | `task_id`；可选 `commit_message`、`approve_verify_change`、`cleanup`（默认 `true`）、`abandon`、`force`。 | 校验最终候选树（`T_final`）并原子推进基准分支，返回 `merge_commit`、最多 50 项首父 `files_changed` 和 `reused_verify`。传 `abandon: true` 清理非活跃任务（丢弃未合入改动需加 `force: true`）。 |

## 命令行参数与子任务 CLI

### 网关守护进程参数

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `--addr` | `127.0.0.1:8765` | HTTP 监听地址，共用 MCP（`/mcp`）、仪表盘（`/`）与 Worker 回环接口。 |
| `--agent` | `mcode acp` | 要启动的 ACP 代理命令（默认本机 MiniMax Code `mcode acp`，可替换为任意标准 ACP CLI 命令）。 |
| `--model` | *(代理默认)* | 可选的默认 ACP 模型 ID（可在单次 `worker` 调用中覆盖）。 |
| `--thought-level` | *(代理默认)* | 可选的默认 ACP 思考强度（如 `low`/`medium`/`high`/`xhigh`/`max`，可在单次 `worker` 调用中覆盖）。 |
| `--mode` | *(代理默认)* | 可选的默认 ACP 会话模式（如 `default`/`plan`）。 |
| `--history` | *(仅内存)* | 本地 JSONL 历史文件路径，用于重启后恢复任务、最近 200 条事件、交差摘要与验收回执（父目录需预先存在，单实例独占）。 |
| `--data-dir` | 按平台默认 | 存放 `verify-logs` 与托盘日志的数据目录（Linux 默认 `$XDG_CONFIG_HOME/cc-gateway`，Windows 托盘默认 EXE 同级 `cc-gateway-data`）。 |
| `--cache-keepalive-sec` | `150` | 常规 `wait` 提前返回精简 `keepalive` 的秒数阈值，`0` 表示关闭。 |
| `--no-tray` | `false` | 不启动 Windows 系统托盘，直接在终端前台运行。 |
| `--silent` | `false` | Windows 托盘启动时跳过首次自动打开浏览器。 |
| `--open` | `false` | 启动成功后用系统默认浏览器打开仪表盘（Linux `xdg-open` / macOS `open` / Windows Shell）。 |
| `--version` | `false` | 输出当前版本号并退出。 |

### 子任务本地回环 CLI

每个任务轮次启动时，网关会注入 `CC_GATEWAY_BIN`、`CC_GATEWAY_URL`、`CC_GATEWAY_TASK_ID` 及单轮次凭据 `CC_GATEWAY_WORKER_TOKEN`。子代理通过同一可执行文件查询自身工作树拓扑并交差：

```sh
"$CC_GATEWAY_BIN" worker topology --mode shallow|node|lookup|coverage|deps|schema \
  [--node-id ID] [--node-ids A,B] [--depth N] [--path P] [--line N] [--symbol S] \
  [--query Q] [--kind K] [--quadrant Q] [--limit N] [--offset N]

"$CC_GATEWAY_BIN" worker submit
```

- `worker topology --mode schema` 可在无网关或尚未建图的仓库中离线输出建图契约与示例。
- `worker submit` 会在回环接口上执行静态债务扫描、最新基准合并预检和声明测试，并内联输出有界诊断；若基准已前进且存在冲突或合并后失败，子代理在工作树内先合入基准并修复后再次交差。

## JSON 分片拓扑与债务门禁

### `.cc-topology/` 目录布局

v2.0 统一为 `.cc-topology/` 纯 JSON 分片目录（已移除 YAML 和旧单文件 `.cc-topology.json`）：

| 文件 | 职责 | Schema |
| --- | --- | --- |
| `.cc-topology/topology.json` | 一二级架构骨架、根级 `verify` 验收计划与 `auxiliary_paths` 外围路径（骨架 `edges` 保持空数组）。 | [topology.schema.json](./schemas/topology.schema.json) |
| `.cc-topology/leaves/*.json` | 模块叶分片（`parent` 指向骨架节点），承载文件/符号节点、`code_anchors` 与真实叶节点间 `edges`。 | [topology-shard.schema.json](./schemas/topology-shard.schema.json) |
| `.cc-topology/dependencies.json` | 直接运行时、系统原生库、第三方库、外部 CLI、外部服务与环境变量（`consumers` 必须存在于装配后的节点树）。 | [dependencies.schema.json](./schemas/dependencies.schema.json) |
| `.cc-topology/probe.json` | 独立节点实测台账（`probed` / `unprobeable` + 实测证据），不注入子任务契约。 | [probe.schema.json](./schemas/probe.schema.json) |

也可参考 [examples/topology.example.json](./examples/topology.example.json) 或运行 `cc-gateway worker topology --mode schema`。

- **逻辑符号锚点 + 实时行区间投影**：`code_anchors` 仅记录仓库相对斜杠路径（支持 `*`、`?`、`**` 通配）与可选逻辑 `symbols`（建议只锚定阅读入口、核心类型和关键边界，不锚定私有琐碎辅助函数）。物理行号不再落盘，由 `topology` 的 `node` 与 `lookup` 查询实时从当前源码计算。
- **内置源码解析与静态可达性语言**：支持 **Go**（AST、`go.mod`、`//go:embed`、包名解析与独立方法文件关联）、**TypeScript / JavaScript**（`.ts/.tsx/.js/.jsx/.mts/.cts/.mjs/.cjs`）、**Python**（`.py`）、**Rust**（`.rs`），以及 HTML `src`/`href` 和脚本天然入口。
- **默认排除项**：生产债务扫描排除测试文件（`*_test.go`、`test_*.py`、`*_test.py`、`*.test.*`、`*.spec.*`）、`.cc-topology/**` 以及名为 `.git`、`vendor`、`node_modules`、`test`、`tests`、`__tests__`、`testdata`、`examples`、`fixtures` 的目录。显式锚点仍会校验。非源码配套文件登记在 `auxiliary_paths`。

### 四象限可达性账本与六类债务

`topology(mode="coverage", quadrant=...)` 将所有被追踪的生产文件划入四个象限：

| 象限 | 含义 |
| --- | --- |
| `healthy` | 已被拓扑（或 `auxiliary_paths`）归属，**且**从入口静态可达。 |
| `unowned_active` | 代码库内活跃可达，但缺少拓扑归属（`unowned_file`）。 |
| `dead_owned` | 已归属，静态分析未找到入口路径（`unreachable_file`）。 |
| `dead_unowned` | 无归属，静态分析未找到入口路径（`unowned_file` 与 `unreachable_file`）。 |

统一债务引擎（磁盘工作树 `ScanDebt` 与不可变 Git 提交 `ScanCommitDebt` 共用同一套规则）统计六类债务：

1. `unowned_file`：生产文件既未命中任何 `code_anchors`，也未登记在 `auxiliary_paths`。
2. `unreachable_file`：静态分析未找到从入口到源码文件的路径。
3. `overlapping_owner`：同一生产文件被多个模块重复认领。
4. `missing_anchor_file`：`code_anchors[].path` 未匹配到任何常规文件。
5. `missing_anchor_symbol`：解析器未找到与锚定符号匹配的声明。
6. `missing_dep_manifest`：`dependencies.json` 指向的清单文件不存在。

缺少归属、重复认领、断文件锚点、缺失清单及经 Go AST 确认的断符号可阻断交差与合入。`unreachable_file` 与非 Go 符号缺失保留在账本中，新增或触及这些问题时仅发出非阻塞告警。

## 自动化验收与最终树合入

在拓扑根或任意节点声明 `verify.steps`，支持 `argv` 直接执行或 `command` 交由系统 Shell（Unix `sh -c`、Windows `cmd.exe /D /S /C`）：

```json
{
  "verify": {
    "steps": [
      { "name": "全量测试", "argv": ["go", "test", "-count=1", "./..."], "timeout_sec": 300 }
    ]
  }
}
```

- **继承与覆盖**：从目标节点向祖先和根节点收集步骤，同名步骤以离目标最近的定义为准；设置 `"inherit_root": false` 可阻断向上继承。支持 `workdir_rel`、`timeout_sec`（默认 60 秒，上限 300 秒）与 `required: false`（失败仅记告警）。
- **验收策略变更审批**：修改声明的验收步骤或继承规则时，交差/验收/合入返回 `approval_required` 及当前候选树的 `tree_hash`。主 Agent 审查策略后，将该确切哈希传给 `verify` 或 `merge` 的 `approve_verify_change`。若合入前基准前进，需对新的最终候选树哈希再次批准。
- **回执复用与无锁 CAS 发布**：基准、候选树、生效验收计划和工具链环境一致时，直接复用通过回执；若基准已前进，`merge` 在临时合并候选树（`T_final`）上于仓库锁外重跑债务检查和声明测试，发布前再次核对基准与任务树引用。完整日志保存在 `<data-dir>/verify-logs/`。
- **共享只读依赖（`symlink_paths`）**：可通过 `symlink_paths` 将 `node_modules` 等未跟踪依赖链接进 Worktree（自动从 Git 快照与差异中排除；Windows 需相应符号链接权限）。

## 内嵌三面板仪表盘

浏览器访问 [http://127.0.0.1:8765/](http://127.0.0.1:8765/) 即可使用零外部依赖的三面板仪表盘（对应 `/api/topology`、`/api/events`、`/api/tasks/{id}`、`/api/tasks/{id}/verify-log`）：

1. **架构全景**：输入仓库路径展示一二级架构模块、跨模块控制/数据连线、归属文件数与子树实测记录数；点击任一模块查看职责、约束、汇总后的子树实测台账（含深层子模块实测记录）、直接与继承外部依赖及模块连线。
2. **债务账本**：支持按四象限（`全部债务`、`无主死文件`、`有主死文件`、`无主活跃`、`健康`）分页筛选并查看每条文件的具体债务诊断。
3. **任务与验收**：通过 SSE 实时推送任务状态，展示 `files_read` 读取量、`touched_modules` 改动模块、阻断项、按需展开的完整验收日志与近期工具事件。

## Windows 绿色版与 Linux 后台部署

### Windows 托盘与打包

- 托盘模式默认把数据写入 EXE 同级 `cc-gateway-data`（不可写时回退 `%LOCALAPPDATA%\cc-gateway`）；启动时若 `cc-gateway.log` 达到 2 MiB 自动轮转为一份备份。退出托盘会中断当前活跃任务。
- 本地打包脚本：`powershell -File scripts/build-windows.ps1`（Windows）或 `sh scripts/build-windows.sh`（Linux/macOS 交叉编译），产物输出至 `dist/cc-gateway.exe`。更换 `internal/tray/icon.ico` 后附加 `-RefreshIcon` / `--refresh-icon` 刷新内嵌图标资源。

### Linux 静态构建、systemd 与发布流程

- **静态构建**：`sh scripts/build-linux.sh`（同时编译 `amd64` + `arm64`，或传单个架构名），生成 `dist/cc-gateway-linux-*` 与 `dist/SHA256SUMS`（`CGO_ENABLED=0` 静态链接）。
- **systemd 用户服务**：

```sh
mkdir -p ~/.config/systemd/user
cp scripts/cc-gateway.service ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now cc-gateway
```

  - 服务默认运行 `~/.local/bin/cc-gateway --no-tray`。若 `claude` 由 `mise` / `asdf` 管理，可在 unit 中用 `--claude ~/.local/share/mise/installs/claude/*/claude` 指定原生二进制；持久化历史则创建 `~/.local/share/cc-gateway` 并追加 `--history %h/.local/share/cc-gateway/history.jsonl`。
  - 查看日志用 `journalctl --user -u cc-gateway -f`；退出登录保持常驻执行 `loginctl enable-linger "$USER"`。停止服务用 `systemctl --user stop`（宽限期 3 秒后强制清理子进程组）。
- **版本发布与 AUR**：推送 `v*` 标签后，`.github/workflows/release.yml` 自动测试、注入 `mcp.Version`、校验 `--version`、构建三平台产物与 `SHA256SUMS` 并创建 GitHub Release；`main` 与 PR 由 `.github/workflows/ci.yml` 校验。Release 创建后可执行 `sh packaging/aur/bump.sh v2.0.3` 刷新 `PKGBUILD` 与 `.SRCINFO` 推送 AUR。

## 从 v0.9.x 升级到 v2.0.0

| 维度 | v0.9.x | v2.0.0 |
| --- | --- | --- |
| 拓扑格式 | 支持单文件 JSON / YAML / 目录布局及落盘 `lines` 行号 | 仅支持 `.cc-topology/` 纯 JSON 分片目录，源码行区间查询时实时计算 |
| 子任务编辑 | 事前文件范围 Hook、`worker explain`、`dispositions`、`skip_verify` | 工作树内自由跨模块编辑，统一由 `worker submit` 自检把关 |
| 合入验收门禁 | 多语言依赖解析、签名漂移、物理行覆盖上限 | 六类债务账本、客观阻断项、静态可达性告警、无锁 CAS 终审合入 |
| 仪表盘 | 交互式大画布 + `Legend` 图例 + `WebProjection` | 极简三面板（两层全景 + 子树实测聚合、四象限债务账本、SSE 任务日志） |

## 引用与许可证

请引用实际使用的软件版本。软件合集总 DOI（`10.5281/zenodo.24718046`）始终解析到最新的 Zenodo 归档版本；引用精确历史快照时请使用对应版本的 DOI，讨论原始架构设计时请引用白皮书 DOI。

[最新软件归档（Concept DOI）](https://doi.org/10.5281/zenodo.24718046) · [v2.0.3 发布版](https://github.com/Xiaobai123977/cc-gateway/releases/tag/v2.0.3) · [v2.0.0 归档](https://doi.org/10.5281/zenodo.24887629) · [技术架构白皮书](https://doi.org/10.5281/zenodo.24719357)

```bibtex
@software{ccgateway_software,
  author    = {从, 宸},
  title     = {{cc-gateway}: Topology-Driven Dispatch and Gated Local Merges for Stateless Coding Agents},
  year      = {2026},
  publisher = {Zenodo},
  version   = {v2.0.3},
  doi       = {10.5281/zenodo.24718046},
  url       = {https://doi.org/10.5281/zenodo.24718046}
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

当前仓库源码采用 **Apache License 2.0**。分发源码或二进制时请保留版权与署名声明，第三方组件遵循各自许可证，详见 [LICENSE](./LICENSE) 与 [NOTICE](./NOTICE)。
