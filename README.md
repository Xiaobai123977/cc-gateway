# cc-gateway

English | [简体中文](./README.zh-CN.md)

[![Software DOI](https://zenodo.org/badge/DOI/10.5281/zenodo.24718046.svg)](https://doi.org/10.5281/zenodo.24718046)
[![Whitepaper DOI](https://zenodo.org/badge/DOI/10.5281/zenodo.24719357.svg)](https://doi.org/10.5281/zenodo.24719357)
[v2.0.3 release](https://github.com/Xiaobai123977/cc-gateway/releases/tag/v2.0.3) · [v2.0.0 Zenodo archive](https://doi.org/10.5281/zenodo.24887629)

**cc-gateway** is a local Go orchestration gateway for running standard ACP (Agent Client Protocol) coding agents in parallel over one Git repository via MCP (defaulting to MiniMax Code `mcode acp`, and configurable to any ACP-compatible CLI). A fresh worker starts with bounded architecture navigation rather than another agent's chat transcript, edits freely inside an isolated Git worktree, self-verifies before handoff, and merges into the base branch only after passing a deterministic anti-rot topology debt and final-tree verification gate.

## Contents

- [Core Architecture (v2.0)](#core-architecture-v20)
- [Quick Start](#quick-start)
- [MCP Setup & Skill](#mcp-setup--skill)
- [MCP Tools Reference](#mcp-tools-reference)
- [CLI & Worker Subcommands](#cli--worker-subcommands)
- [Sharded Topology & Debt Gate](#sharded-topology--debt-gate)
- [Automated Verification & Final-Tree Merge](#automated-verification--final-tree-merge)
- [Embedded Dashboard](#embedded-dashboard)
- [Upgrading from v0.9.x to v2.0.0](#upgrading-from-v09x-to-v200)
- [Citation & License](#citation--license)

## Core Architecture (v2.0)

cc-gateway v2.0 separates **navigation**, **isolated execution**, and **merge governance** into three clean layers:

1. **Bounded Navigation Context (No Chat Inheritance)** — Bind a task to one or more modules with `worker(node_ids=[...])`. The gateway injects the selected subtrees, incident edges, immediate neighbors, code anchors, shard paths, and inherited external dependencies from the task's base revision. If the payload exceeds the **16 KiB** prompt budget, the gateway progressively trims detail and returns `context_warning`.
2. **Free Worktree Execution (No Edit Hooks)** — Every topology-bound or `isolate: true` task runs in its own branch (`cc-task/<task_id>`) and temporary Git worktree. v2.0 removes pre-edit file-scope hooks and disposition waivers: workers can refactor across modules freely inside their worktree while ACP permission callbacks and worker instructions prevent recursive dispatch to `cc-gateway` MCP.
3. **Worker Self-Verification Firewall (`worker submit`)** — Before ending a round, the worker runs `worker submit` via the local loopback CLI (`CC_GATEWAY_BIN`). The gateway checks topology validity, debt delta, merge compatibility against the latest base branch, and declared verification steps. Low-level defects are returned inline to the worker to fix before the main agent is notified.
4. **Monotonic Anti-Rot Debt Gate & Lock-Free CAS Merge** — Every merge enforces two objective invariants on the final merged candidate tree (`T_final`):
   - **No new blocking debt:** the final tree can keep or resolve existing blocking findings.
   - **No residual blocking debt on touched files:** the task must resolve blocking findings on the files it modifies.

   Tests run outside the repository lock; before advancing the base branch, the gateway compares both Git refs and the task tree hash (CAS), returning a retryable error on concurrent movement.

### Measured Dispatch Context Sizes

In the original whitepaper sample, dispatch prompt size depends on local node connectivity and contract detail rather than total repository size:

| Repository and node | Repository topology | Node projection | Prompt size |
| --- | ---: | ---: | ---: |
| APPstart (`turn-registry`) | 51 nodes / 96 edges | 1 edge / 1 neighbor | 2,152 bytes |
| UA3F (`runtime.config`) | 45 nodes / 85 edges | 3 edges / 3 neighbors | 3,252 bytes |
| k2p-tust-auth (`auth-cli`) | 29 nodes / 38 edges | 11 edges / 11 neighbors | 7,779 bytes |

Sizes are UTF-8 bytes in the generated topology prompt (excluding the user prompt and extra system prompt). [Measurement method and case studies](https://doi.org/10.5281/zenodo.24719357)

## Quick Start

Install and configure a local ACP-compatible coding agent before dispatching tasks (defaults to MiniMax Code `mcode acp`, override with `--agent`). By default, `cc-gateway` listens on `127.0.0.1:8765` and runs the ACP agent with your local user permissions; keep the unauthenticated MCP endpoint bound to trusted local clients.

### Linux

```sh
curl -fsSL https://raw.githubusercontent.com/Xiaobai123977/cc-gateway/main/scripts/install.sh | sh
~/.local/bin/cc-gateway --open
```

- Installs to `~/.local/bin/cc-gateway` by default (`--dir` or `CC_GATEWAY_INSTALL_DIR` overrides it; `CC_GATEWAY_BASE_URL` sets a mirror) and verifies `SHA256SUMS` when present.
- Prebuilt static binaries (`cc-gateway-linux-amd64`, `cc-gateway-linux-arm64`) are also available on [Releases](https://github.com/Xiaobai123977/cc-gateway/releases). On headless servers, omit `--open` and visit `http://127.0.0.1:8765/`.
- Arch Linux users can install `cc-gateway-bin` from the AUR (includes the systemd user service).
- To run as a systemd user service:

```sh
mkdir -p ~/.config/systemd/user
cp scripts/cc-gateway.service ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now cc-gateway
```

### Windows

Download [cc-gateway.exe](https://github.com/Xiaobai123977/cc-gateway/releases/latest/download/cc-gateway.exe) (portable x64 single executable) and double-click it to start without a console window:

- Left-click the tray icon to open the dashboard; right-click contains only **Exit**.
- Launching a second instance on the same address opens the existing dashboard instead of starting a duplicate daemon.
- Tray mode stores logs and verification outputs in `cc-gateway-data` next to the `.exe` (falling back to `%LOCALAPPDATA%\cc-gateway`), rotating `cc-gateway.log` at 2 MiB on startup.
- Use `--silent` to skip opening the browser on startup, or `.\cc-gateway.exe --no-tray` to run in PowerShell.

### Build from Source

Requires **Go 1.25+**. The binary embeds the dashboard assets (`internal/web/static`).

```sh
go test ./...
go build -trimpath -o bin/cc-gateway ./cmd/cc-gateway
./bin/cc-gateway --no-tray --open
```

On Windows (PowerShell):

```powershell
go test ./...
go build -trimpath -o bin/cc-gateway.exe ./cmd/cc-gateway
.\bin\cc-gateway.exe --no-tray
```

Release builds use `CGO_ENABLED=0` static binaries via `sh scripts/build-linux.sh`, `powershell -File scripts/build-windows.ps1`, or `sh scripts/build-windows.sh`. Pushing a `v*` tag triggers `.github/workflows/release.yml`, which verifies `--version`, builds all three platforms, generates `SHA256SUMS`, and publishes the GitHub Release.

## MCP Setup & Skill

Keep `cc-gateway` running, then register its Streamable HTTP endpoint (`http://127.0.0.1:8765/mcp`):

```sh
codex mcp add cc-gateway --url http://127.0.0.1:8765/mcp
claude mcp add --transport http cc-gateway http://127.0.0.1:8765/mcp
```

Install the optional [`cc-orchestrator`](./skills/cc-orchestrator/SKILL.md) skill so Codex follows the topology-first dispatch, wait, review, and merge workflow:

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

Restart your client and confirm all five tools are exposed in order: `topology`, `worker`, `wait`, `verify`, `merge`. To help Codex load the skill proactively, you can reference `$cc-orchestrator` in `~/.codex/AGENTS.md` or directly in a prompt.

## MCP Tools Reference

`tools/list` always returns the five gateway tools in fixed order. All responses include structured JSON alongside a text JSON copy.

| Tool | Parameters | Behavior |
| --- | --- | --- |
| `topology` | `workdir` or `task_id` (omit both for `mode="schema"`); optional `mode` (`shallow`, `node`, `lookup`, `coverage`, `deps`, `schema`), `node_id`, `node_ids` (up to 16), `depth` (default 2 at root, max 3), `path`, `line`, `symbol`, `query`, `quadrant`, `kind`, `limit` (default 20, max 50), `offset`. | Queries the repository or a task's candidate worktree: two-level architecture skeleton, batch node details with live source line spans, code/symbol ownership lookup, four-quadrant debt pagination, direct dependency filtering, or authoring schema. |
| `worker` | Capabilities: `list_capabilities: true` (optional `workdir`). Start (`task_id` omitted or `"new"`): `workdir`, `prompt`, optional `node_ids` (`node_id` alias), `model`, `thought_level`, `mode`, `config_options`, `isolate`, `base_branch`, `symlink_paths`, `title`, `permission_mode` (defaults to `bypassPermissions`), `max_turns`, `system_prompt`. Existing task: `task_id` with `prompt` (resume, optionally overriding `model`/`thought_level`/`mode`/`config_options`), or `interrupt: true` (stop, optionally with `redirect_prompt`). | Queries active ACP agent capabilities (available models, thought levels, modes, config options) or starts, resumes, interrupts, or redirects ACP agent rounds asynchronously. Binding `node_ids` automatically enables Git worktree isolation. Concurrent active tasks on the same directory emit `concurrent_workdir_warning` (and `concurrent_node_warning` for shared nodes) without blocking. |
| `wait` | Exactly one of `task_id` or `task_ids` (up to 32); optional `peek: true`. | Blocks up to 600s for the earliest finished round (18s transport heartbeats). Returns `keepalive` after 150s by default (`--cache-keepalive-sec`) so the caller can immediately re-call `wait` and refresh model prompt cache. Finished rounds return `submitted`, `touched_modules`, bounded `diff_stat` (≤ 1 KiB, including untracked files), `verify_status`, `tree_hash`, `resolved_debt_count`, `probe_updated`, and `files_read`. |
| `verify` | `task_id`; optional `force_rerun`, `extra_commands`, `verify_steps`, `approve_verify_change`. | Runs static debt checks and verification steps on the task tree; returns `debt_delta`, bounded `blocking_debt` / `warnings` preview, `touched_modules`, `tree_hash`, and step logs. |
| `merge` | `task_id`; optional `commit_message`, `approve_verify_change`, `cleanup` (default `true`), `abandon`, `force`. | Verifies the final candidate tree (`T_final`) and advances the base branch atomically, returning `merge_commit`, up to 50 first-parent `files_changed`, and `reused_verify`. Use `abandon: true` to clean up an idle task (`force: true` to discard unmerged changes). |

## CLI & Worker Subcommands

### Gateway Daemon Flags

| Flag | Default | Description |
| --- | --- | --- |
| `--addr` | `127.0.0.1:8765` | HTTP listen address for MCP (`/mcp`), dashboard (`/`), and worker loopback callbacks. |
| `--agent` | `mcode acp` | ACP agent command to launch (defaults to local MiniMax Code `mcode acp`; supports any ACP-compatible CLI). |
| `--model` | *(agent default)* | Optional default ACP model ID (can be overridden per `worker` call). |
| `--thought-level` | *(agent default)* | Optional default ACP reasoning/thinking effort (e.g. `low`, `medium`, `high`, `xhigh`, `max`). |
| `--mode` | *(agent default)* | Optional default ACP session mode (e.g. `default`, `plan`). |
| `--history` | *(in-memory)* | Path to a local JSONL file persisting tasks, events (last 200 per task), submissions, and receipts across restarts. Parent directory must exist; one file per daemon. |
| `--data-dir` | platform default | Directory for `verify-logs` and Windows tray logs (`$XDG_CONFIG_HOME/cc-gateway` on Linux, `cc-gateway-data` next to `.exe` in Windows tray mode). |
| `--cache-keepalive-sec` | `150` | Seconds before an active `wait` returns a lightweight `keepalive` response (`0` disables). |
| `--no-tray` | `false` | Run in the terminal without the Windows system tray icon. |
| `--silent` | `false` | Skip opening the dashboard automatically when Windows tray mode starts. |
| `--open` | `false` | Open the dashboard in the default browser after startup (`xdg-open` / `open` / Shell). |
| `--version` | `false` | Print the gateway version and exit. |

### Worker Loopback CLI

Inside a worker round, the gateway injects `CC_GATEWAY_BIN`, `CC_GATEWAY_URL`, `CC_GATEWAY_TASK_ID`, and a per-round `CC_GATEWAY_WORKER_TOKEN`. Workers use the same binary to query their own worktree topology and submit:

```sh
"$CC_GATEWAY_BIN" worker topology --mode shallow|node|lookup|coverage|deps|schema \
  [--node-id ID] [--node-ids A,B] [--depth N] [--path P] [--line N] [--symbol S] \
  [--query Q] [--kind K] [--quadrant Q] [--limit N] [--offset N]

"$CC_GATEWAY_BIN" worker submit
```

- `worker topology --mode schema` works offline without a running gateway or existing topology.
- `worker submit` runs the full static debt gate, merge-tree preflight against the latest base branch, and declared verification steps, printing bounded diagnostics inline.

## Sharded Topology & Debt Gate

### `.cc-topology/` Layout

v2.0 uses a single pure-JSON directory layout under `.cc-topology/` (YAML and single-file `.cc-topology.json` are no longer loaded):

| File | Role | Schema |
| --- | --- | --- |
| `.cc-topology/topology.json` | 1–2 level architecture skeleton, root `verify` plan, and `auxiliary_paths` (skeleton `edges` stay empty). | [topology.schema.json](./schemas/topology.schema.json) |
| `.cc-topology/leaves/*.json` | Module leaf shards (`parent` points to a skeleton node) containing file/symbol nodes, `code_anchors`, and leaf-to-leaf `edges`. | [topology-shard.schema.json](./schemas/topology-shard.schema.json) |
| `.cc-topology/dependencies.json` | Direct runtimes, native libs, libraries, CLIs, external services, and env vars (`consumers` validated against assembled tree). | [dependencies.schema.json](./schemas/dependencies.schema.json) |
| `.cc-topology/probe.json` | Independent runtime probe ledger (`probed` / `unprobeable` + evidence note), kept out of worker prompt contracts. | [probe.schema.json](./schemas/probe.schema.json) |

See also [examples/topology.example.json](./examples/topology.example.json) or run `cc-gateway worker topology --mode schema` for a quick template.

- **Logical anchors, live line spans:** `code_anchors` store repository-relative slash paths (`*`, `?`, `**` globs supported) and optional logical `symbols` (prefer key entrypoints, core types, and module boundaries rather than private helpers). Physical line ranges are never persisted; `topology` node and lookup queries compute current line spans directly from source.
- **Supported source languages:** Declaration parsing and static reachability cover **Go** (AST + `go.mod` + `//go:embed` + package/method linking), **TypeScript / JavaScript** (`.ts`, `.tsx`, `.js`, `.jsx`, `.mts`, `.cts`, `.mjs`, `.cjs`), **Python** (`.py`), **Rust** (`.rs`), plus HTML `src`/`href` and shell/PowerShell natural entrypoints.
- **Path isolation:** Production debt scanning excludes test files (`*_test.go`, `test_*.py`, `*_test.py`, `*.test.*`, `*.spec.*`), `.cc-topology/**`, and directories named `.git`, `vendor`, `node_modules`, `test`, `tests`, `__tests__`, `testdata`, `examples`, or `fixtures`. Explicit anchors still undergo validation. Use `auxiliary_paths` for non-code support files.

### Four-Quadrant Reachability Ledger & Six Debt Kinds

`topology(mode="coverage", quadrant=...)` classifies every tracked production file into four quadrants:

| Quadrant | Meaning |
| --- | --- |
| `healthy` | Owned by the topology (or `auxiliary_paths`) **and** statically reachable from an entry point. |
| `unowned_active` | Reachable in the codebase, but missing topology ownership (`unowned_file`). |
| `dead_owned` | Owned, with no path found by static reachability analysis (`unreachable_file`). |
| `dead_unowned` | Unowned, with no path found by static reachability analysis (`unowned_file` + `unreachable_file`). |

The unified debt scanner (`ScanDebt` on worktrees and `ScanCommitDebt` on immutable Git commits) tracks six finding types:

1. `unowned_file` — production file neither anchored nor listed in `auxiliary_paths`.
2. `unreachable_file` — static analysis found no path from an entry point to the source file.
3. `overlapping_owner` — one production file claimed by more than one module.
4. `missing_anchor_file` — `code_anchors[].path` matches no regular file.
5. `missing_anchor_symbol` — the parser found no matching declaration for the anchored symbol.
6. `missing_dep_manifest` — `dependencies.json` entry points to a missing `manifest` file.

Ownership gaps, overlapping claims, missing anchor files or manifests, and Go symbol misses confirmed by the AST can block `worker submit` and `merge`. The ledger retains `unreachable_file` and non-Go symbol misses, and new or touched findings of these types raise nonblocking warnings.

## Automated Verification & Final-Tree Merge

Declare `verify.steps` on the topology root or any node using `argv` (direct exec) or `command` (`sh -c` on Unix, `cmd.exe /D /S /C` on Windows):

```json
{
  "verify": {
    "steps": [
      { "name": "Go unit tests", "argv": ["go", "test", "-count=1", "./..."], "timeout_sec": 300 }
    ]
  }
}
```

- **Inheritance:** Steps inherit from target node → ancestors → root. Nearest definition wins on duplicate names. Set `"inherit_root": false` to stop root inheritance. Steps support `workdir_rel`, `timeout_sec` (default 60s, max 300s), and `required: false` (reports warning instead of blocking).
- **Policy Change Approval:** Modifying declared verification steps or `inherit_root` returns `approval_required` with a `tree_hash`. The main agent inspects the change and passes that exact `tree_hash` to `approve_verify_change` on `verify` or `merge`. If the base branch advances before merge, `merge` requires approval for the new final-tree hash.
- **Receipt Reuse & CAS Publish:** A passing verification receipt is reused automatically when the candidate tree, base commit, effective plan, and tracked toolchain environment match. If the base branch advanced after `worker submit`, `merge` builds a temporary merged candidate (`T_final`), checks debt and runs declared tests outside the repository lock, and publishes only if both the base ref and task tree remain unchanged. Full step logs are stored under `<data-dir>/verify-logs/`.
- **Shared Dependencies (`symlink_paths`):** Untracked read-only directories such as `node_modules` can be linked into worktrees via `symlink_paths` (excluded from Git snapshots and diffs; requires symlink privileges on Windows).

## Embedded Dashboard

The gateway embeds a zero-dependency 3-panel web UI at `http://127.0.0.1:8765/` (`GET /`, `/api/topology`, `/api/events`, `/api/tasks/{id}`, `/api/tasks/{id}/verify-log`):

1. **Architecture Overview** — Displays two-level modules, cross-module control/data edges, owned file counts, and rolled-up subtree probe counts. Clicking any module opens its summary, constraints, rolled-up probe ledger (including deeper child probes), inherited/direct external dependencies, and incident edges.
2. **Debt Ledger** — Paginated four-quadrant filter (`all`, `dead_unowned`, `dead_owned`, `unowned_active`, `healthy`) showing every file's debt diagnostics (`unowned_file`, `unreachable_file`, `overlapping_owner`, broken anchors/symbols, missing manifests).
3. **Tasks & Verification** — Live SSE stream of running and completed tasks showing `files_read`, `touched_modules`, blocking findings, lazy-loaded verification step logs, and recent tool events.

## Upgrading from v0.9.x to v2.0.0

| Area | v0.9.x | v2.0.0 |
| --- | --- | --- |
| Topology format | `.cc-topology.json` / `.yaml` / directory layout + persisted `lines` | `.cc-topology/` pure JSON sharded directory only; live line spans projected from source |
| Worker edits | PreToolUse file-scope hook, `worker explain`, `dispositions`, `skip_verify` | Free cross-module edits inside worktree; `worker submit` self-verification firewall |
| Merge gate | Multi-language dep parser, signature drift, line coverage limits | Six-kind debt ledger, objective blocking checks, advisory reachability, lock-free CAS final-tree merge |
| Dashboard | Interactive canvas + `Legend` + `WebProjection` | Minimal 3-panel UI (Overview with subtree probes, Four-Quadrant Debt Ledger, SSE Tasks) |

## Citation & License

Cite the software release you used. The Concept DOI (`10.5281/zenodo.24718046`) always resolves to the latest Zenodo-archived software release; cite a version-specific DOI when referencing an exact snapshot, and cite the whitepaper for the original architecture.

[Latest software archive (Concept DOI)](https://doi.org/10.5281/zenodo.24718046) · [v2.0.3 release](https://github.com/Xiaobai123977/cc-gateway/releases/tag/v2.0.3) · [v2.0.0 archive](https://doi.org/10.5281/zenodo.24887629) · [Architecture whitepaper](https://doi.org/10.5281/zenodo.24719357)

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

Licensed under **Apache-2.0**. Preserve copyright and attribution notices when redistributing; third-party components retain their own licenses. See [LICENSE](./LICENSE) and [NOTICE](./NOTICE).
