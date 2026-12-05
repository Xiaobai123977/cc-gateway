# cc-gateway

English | [简体中文](./README.zh-CN.md)

[![Software DOI](https://zenodo.org/badge/DOI/10.5281/zenodo.24718047.svg)](https://doi.org/10.5281/zenodo.24718047)
[![Whitepaper DOI](https://zenodo.org/badge/DOI/10.5281/zenodo.24719357.svg)](https://doi.org/10.5281/zenodo.24719357)

cc-gateway lets a coding agent start work in a large repository without inheriting another agent's conversation. It projects a bounded contract from the repository's recursive (fractal) topology, giving a fresh agent the relevant files, interfaces, and write scope. Git worktrees keep concurrent edits isolated. A deterministic local pull request gate checks scope and verification results before changes reach the base branch.

<!-- TODO: Add a dashboard and SVG topology canvas screenshot or GIF from docs/assets/ here. -->

## How It Works

### Bounded Topology Context

Bind a task to one or more nodes with `worker(node_ids=[...])`. The gateway combines their subtrees, incident edges, immediate neighbors, and allowed paths from the topology at the task's base revision. Agent contracts omit presentation styles and probe notes. If the context exceeds its 16 KiB prompt budget, the gateway trims it and returns a warning.

### Isolated Worktree

Each topology-bound task gets its own branch and Git worktree. Active tasks sharing a bound node are flagged as peers. Check file anchors before dispatching neighboring nodes in parallel, since distinct nodes can still own the same file.

### Local PR Drift Gate

An edit outside the bound scope prompts the worker to explain the change. On submission, the gateway checks the complete diff, validates topology and anchors, and runs the configured verification steps. The worker fixes mechanical failures and explains remaining warnings. The main agent reviews the submitted tree and decides whether to approve those explanations and merge.

### Measured Context Sizes

In the three whitepaper cases, the size of each dispatch prompt reflects the selected node's local connections and contract detail. The smallest repository topology in the sample produced the largest prompt.

| Repository and node | Repository topology | Node projection | Prompt size |
| --- | ---: | ---: | ---: |
| APPstart (`turn-registry`) | 51 nodes / 96 edges | 1 edge / 1 neighbor | 2,152 bytes |
| UA3F (`runtime.config`) | 45 nodes / 85 edges | 3 edges / 3 neighbors | 3,252 bytes |
| k2p-tust-auth (`auth-cli`) | 29 nodes / 38 edges | 11 edges / 11 neighbors | 7,779 bytes |

Sizes are UTF-8 bytes in the generated topology prompt, including its fixed instructions. The user task and any additional system prompt are outside these measurements. [Measurement method and case studies](https://doi.org/10.5281/zenodo.24719357)

## Quick Start

Install and sign in to the local Claude Code CLI before dispatching tasks. The gateway listens on `127.0.0.1:8765` by default. It runs Claude Code with your local user permissions, so use the unauthenticated MCP endpoint with trusted local clients.

### Linux

```sh
curl -fsSL https://raw.githubusercontent.com/Xiaobai123977/cc-gateway/main/scripts/install.sh | sh
~/.local/bin/cc-gateway --open
```

The installer defaults to `~/.local/bin` and verifies checksums when the release includes `SHA256SUMS`. You can also download `cc-gateway-linux-amd64` or `cc-gateway-linux-arm64` from [Releases](https://github.com/Xiaobai123977/cc-gateway/releases), make it executable with `chmod +x`, and run it. Omit `--open` on a headless system and browse to the dashboard directly. [Local dashboard](http://127.0.0.1:8765/)

### Windows

Download the portable x64 executable and double-click it to start the gateway and open the dashboard without a console window. Left-click the tray icon to open the dashboard. The right-click menu contains only **Exit**. Launching again at the same address opens the existing dashboard. Use `--silent` to skip opening the dashboard on startup or run `.\cc-gateway.exe --no-tray` from PowerShell. [Download cc-gateway.exe](https://github.com/Xiaobai123977/cc-gateway/releases/latest/download/cc-gateway.exe)

### Build from Source

Use Go 1.25 or later. The executable embeds the dashboard assets. Pushing a `v*` tag runs `.github/workflows/release.yml`, which builds all three platforms, checks the injected version, and creates the GitHub Release; `main` and pull requests run `.github/workflows/ci.yml`. The AUR `cc-gateway-bin` package follows with `sh packaging/aur/bump.sh v<version>`.

```sh
go test ./...
go build ./...
go build -trimpath -o bin/cc-gateway ./cmd/cc-gateway
./bin/cc-gateway --no-tray --open
```

On Windows, build and run from PowerShell.

```powershell
go test ./...
go build ./...
go build -trimpath -o bin/cc-gateway.exe ./cmd/cc-gateway
.\bin\cc-gateway.exe --no-tray
```

Use `--addr 127.0.0.1:9000` to change the listening address, `--claude <path>` to point to the native Claude executable, and `--data-dir <path>` to set the directory for recent repositories and verification logs. To persist task metadata and recent events across restarts, create the parent directory and pass `--history ./history.jsonl`. Release binaries are built with `CGO_ENABLED=0` and static; `go build` alone may link dynamically. [Windows packaging](./README.zh-CN.md#windows-绿色版) · [Linux systemd setup](./README.zh-CN.md#linux-服务与后台运行)

## MCP Setup

Keep the gateway running while registering it with your client.

| Transport | Endpoint or command |
| --- | --- |
| Streamable HTTP | `http://127.0.0.1:8765/mcp` |
| Legacy HTTP + SSE | `http://127.0.0.1:8765/sse` |
| stdio | Run the gateway binary with `mcp-stdio` while the daemon is running |

```sh
codex mcp add cc-gateway --url http://127.0.0.1:8765/mcp
claude mcp add --transport http cc-gateway http://127.0.0.1:8765/mcp
```

For a stdio client that accepts an `mcpServers` configuration, use the absolute path to the gateway binary. On Windows, set `command` to a path such as `D:/CC/bin/cc-gateway.exe`.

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

To install the optional `cc-orchestrator` skill for Codex on Linux or macOS, run the following.

```sh
mkdir -p ~/.agents/skills/cc-orchestrator
curl -fsSL 'https://raw.githubusercontent.com/Xiaobai123977/cc-gateway/main/skills/cc-orchestrator/SKILL.md' -o ~/.agents/skills/cc-orchestrator/SKILL.md
```

On Windows, use PowerShell.

```powershell
$skillDir = Join-Path $HOME '.agents/skills/cc-orchestrator'
New-Item -ItemType Directory -Force -Path $skillDir | Out-Null
Invoke-WebRequest -UseBasicParsing 'https://raw.githubusercontent.com/Xiaobai123977/cc-gateway/main/skills/cc-orchestrator/SKILL.md' -OutFile (Join-Path $skillDir 'SKILL.md')
```

Restart Codex and check that the five MCP tools are available. Invoke `$cc-orchestrator` for a topology-bound workflow. [Orchestration skill](./skills/cc-orchestrator/SKILL.md)

## Tools Overview

| Tool | Inputs | Behavior |
| --- | --- | --- |
| `topology` | Exactly one of `workdir` or `task_id`. Optional `mode`, `node_id`, `depth`, `path`, `line`, `symbol`, `query`, `limit`, `offset`. | Defaults to a shallow view at depth 1 (max 3). Use `node` to drill down, `lookup` to find owners, or `coverage` to page gaps. `limit` defaults to 20 and is capped at 50. |
| `worker` | New tasks take `workdir`, `prompt`, and optionally `node_ids`, `isolate`, `base_branch`, `symlink_paths`, `title`, `permission_mode`, `max_turns`, `system_prompt`. | Omit `task_id` or pass `new` to start. Pass an existing `task_id` and `prompt` to resume. Use `interrupt: true` to stop an active round, with optional `redirect_prompt` to resume afterward. |
| `wait` | `task_id` or up to 32 `task_ids`. Set `peek: true` for an immediate status check. | Waits up to 600 seconds for the first finished round, with transport heartbeats every 18 seconds. The ready result includes submission status and an optional `diff_stat` of up to 1 KiB. |
| `verify` | `task_id`. Optional `force_rerun`, `extra_commands`, `verify_steps`, `dispositions`, `approve_worker_reasons`. | Checks the current tree, reports open warnings and step results, and can record approved reasons without merging. |
| `merge` | `task_id`. Optional `approve_worker_reasons`, `dispositions`, `commit_message`, `cleanup`, `skip_verify`, `abandon`, `force`. | Merge after review and clean up by default. Use `abandon: true` to clean up an inactive task. Discarding unmerged work requires `force: true`. |

When active tasks share a working directory, both report `concurrent_workdir_warning` and continue running. MCP responses include structured JSON and a JSON text copy for legacy clients.

Each `wait` returns `keepalive` after 220 seconds by default if the tasks are still active. Call `wait` again with the returned `task_ids` to let the client refresh the model cache between waits. Change the daemon threshold with `--cache-keepalive-sec` and set it to `0` to disable these early returns.

Call `topology` before dispatch, then use `node` or `lookup` to inspect the relevant scope instead of reading the entire file. When `wait` reports `submitted: true`, review the reasons and use `diff_stat` to fetch relevant per-file diffs. The summary lists untracked files separately. Then call `merge` with `approve_worker_reasons: true` if you accept every reason. Browse task history and topology in the dashboard.

## Git Isolation & Topology

Isolated tasks require Git. When commit identity is missing, the gateway supplies a fallback for the Git command. Set `isolate: true` to create a temporary worktree on branch `cc-task/<task_id>`, based on the main checkout's active branch or an explicit `base_branch`. Binding `node_ids` enables isolation automatically. The legacy `node_id` parameter is folded into the same list. Tests beside anchored production files, declared auxiliary paths, and the topology file are in scope. `symlink_paths` can expose untracked dependencies such as `node_modules`. These links point to shared content and should be treated as read-only. Windows requires permission to create symlinks.

Isolated workers receive a local CLI through `CC_GATEWAY_BIN` and a Claude Code edit Hook. They record cross-scope edits with `worker explain --file PATH --reason REASON`. Workers in either mode explain warnings with `worker explain --warning ID --reason REASON` and run `worker submit` before ending the round. Non-isolated workers use the same round credentials and topology and anchor checks without a file-scope Hook or repository settings file. For an initial topology in a shared checkout, use `verify` to review and approve the submission without merging.

Commit `.cc-topology/topology.json` as the architecture skeleton and put module fragments under `.cc-topology/leaves/`. Each fragment names a skeleton node in `parent` and supplies its `nodes` and optional `edges`. Existing repositories can still use a root `.cc-topology.json` or `.cc-topology.yaml`. Use repository-relative, slash-separated code anchors. `*` and `?` match within a path segment, and `**` spans directories. Use `auxiliary_paths` for supporting files. [Skeleton schema](./schemas/topology.schema.json) · [Shard schema](./schemas/topology-shard.schema.json) · [Single-file example](./examples/topology.example.json)

Set `"granularity": "leaf"` to check ownership of repository files and substantive code. Keep readable architecture names, summaries, and real flow edges. Under modules, code leaves may use source names directly and omit prose or artificial connections. Prefer `symbols` (including Go `Type.Method`); use 1-based inclusive `lines: [[start, end]]` to split a long function or a script. A path-only leaf can own a whole source file with at most 80 substantive lines. Omit `granularity` to keep standard diagnostics.

Workers can run `"$CC_GATEWAY_BIN" worker topology --mode lookup --path internal/topology/index.go --line 59` or `worker topology --mode coverage` with `--limit` and `--offset`. The query uses the current round's worktree. `verify`, `merge`, and `worker submit` report an open warning count and bound their warning previews; page coverage findings via `topology` or inspect the full warning report in the dashboard.

Open the dashboard's topology view and select a repository to browse one level at a time. Drill down, use search to jump to a node, or inspect a rolled-up edge to see its underlying connections. Node positions and review annotations are saved per repository in the browser. Store observations and probe limitations in `.cc-topology/probe.json` or in `.cc-probe.json` for the single-file layout. The dashboard overlays entries keyed by node ID under `nodes` and falls back to existing inline notes. [Probe schema](./schemas/probe.schema.json)

Keep the target checkout clean for merges. Git preflight highlights conflicts in code and topology, and an actual merge conflict rolls back the target checkout. Use `--history` to recover isolated task records and warning dispositions across daemon restarts.

## Automated Verification

Declare `verify` at the topology root or on a node. A step's `argv` runs directly. Use `command` for a shell command. Both run with the gateway user's permissions in the task worktree.

```json
{
  "verify": {
    "steps": [
      {"name": "Go unit tests", "argv": ["go", "test", "./..."], "timeout_sec": 120}
    ]
  }
}
```

Verification inherits steps from the target node through its ancestors and then the root. The nearest definition wins for duplicate step names. Set `inherit_root: false` to stop inheritance at that level. `workdir_rel` selects a subdirectory within the worktree. Steps default to a 60-second timeout with a maximum of 300 seconds. A failed `required: false` step is reported as a warning. A task with no configured steps skips dynamic verification.

Isolated tasks read their plan from the base revision. Non-isolated Git tasks use committed `HEAD`, not commands from a newly drafted topology. Multi-node plans deduplicate identical commands in the same working directory. `verify` can replace the plan with `verify_steps` or append `extra_commands`. Merge rescans the changes and reuses a passing receipt for an identical tree and plan, including a worker's submission receipt. Use `verify(force_rerun: true)` when checks depend on ignored files or shared links. Explicitly skipping a declared plan adds a `verify_skipped` warning.

Failures from additional checks stay on the current tree until the matching check passes or its warning is handled.

Review `hard_errors`, `warnings`, and `open_warning_count` from `verify`. Both `verify` and `merge` accept `dispositions` to approve a specific warning with `{warning_id, action: "ignore", reason}` and `approve_worker_reasons: true` to accept the submitted reasons. Merge records accepted reasons in Git trailers and task history. Verification logs live under `verify-logs`.

Each topology issue has its own warning ID. The gateway saves approved `topology_quality` warnings with a local fingerprint under `warnings` in the active probe ledger, preserving existing `nodes` notes. For non-isolated tasks this happens on `verify` with approval, and for isolated tasks it happens on `merge`. If the base advanced, the gateway rechecks the approvals against the actual merge tree before writing them. Later tasks can reuse an approval trusted from the base commit or the pre-dispatch ledger. Changes to the relevant source, file list, or topology reopen the warning. Resolving it removes the entry on the next ledger update. Other approvals stay scoped to the reviewed tree. A worker cannot approve its own warnings by editing the ledger.

## Architecture Whitepaper & Citation

Cite the software archive when referencing cc-gateway v0.8.1. Cite the whitepaper when discussing topology-driven dispatch, worktree isolation, or the local PR gate. [Software archive (10.5281/zenodo.24718047)](https://doi.org/10.5281/zenodo.24718047) · [Architecture whitepaper (10.5281/zenodo.24719357)](https://doi.org/10.5281/zenodo.24719357)

```bibtex
@software{ccgateway_software,
  author    = {从, 宸},
  title     = {{cc-gateway}: Topology-Driven Dispatch and Gated Local Merges for Stateless Coding Agents},
  year      = {2026},
  publisher = {Zenodo},
  version   = {v0.8.1},
  doi       = {10.5281/zenodo.24718047},
  url       = {https://doi.org/10.5281/zenodo.24718047}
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

## License

The current source tree is licensed under Apache-2.0. Preserve the applicable copyright and attribution notices when redistributing under the license. Third-party components retain their own licenses. [LICENSE](./LICENSE) · [NOTICE](./NOTICE)
