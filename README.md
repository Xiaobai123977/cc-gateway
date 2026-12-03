# cc-gateway

English | [简体中文](./README.zh-CN.md)

[![Software DOI](https://zenodo.org/badge/DOI/10.5281/zenodo.24718047.svg)](https://doi.org/10.5281/zenodo.24718047)
[![Whitepaper DOI](https://zenodo.org/badge/DOI/10.5281/zenodo.24719357.svg)](https://doi.org/10.5281/zenodo.24719357)

cc-gateway lets a coding agent start work in a large repository without inheriting another agent's conversation. It projects a bounded contract from the repository's recursive (fractal) topology, giving a fresh agent the relevant files, interfaces, and write scope. Git worktrees keep concurrent edits isolated. A deterministic local pull request gate checks scope and verification results before changes reach the base branch.

<!-- TODO: Add a dashboard and SVG topology canvas screenshot or GIF from docs/assets/ here. -->

## How It Works

### Bounded Topology Context

Bind a task to a node with `task_start(node_id=...)`. `BuildNodeContext` reads the selected subtree, its incident edges, immediate neighbors, and allowed paths from the topology committed at the task's base revision. The gateway enforces a **16 KiB hard limit** on the generated topology prompt and the optional caller-supplied system prompt together. It rejects a dispatch that exceeds the limit.

### Isolated Worktree

Each topology-bound task gets its own branch and Git worktree. The gateway reserves the selected node while its task is active. Check file anchors before dispatching neighboring nodes in parallel, since distinct nodes can still own the same file.

### Local PR Drift Gate

Before merging, the gateway checks the complete diff against the base revision's declared paths, validates the candidate topology and relevant file and symbol anchors, and runs the configured verification steps. It serializes local merges per repository and aborts conflicts. Topology diagnostics and exported signature changes appear in the review report for the operator to assess.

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

Download the portable x64 executable and double-click it. The tray icon opens the dashboard and provides controls to view status, copy the MCP URL, restart, or exit. Use `--silent` to skip opening the dashboard on startup or run `.\cc-gateway.exe --no-tray` from PowerShell. [Download cc-gateway.exe](https://github.com/Xiaobai123977/cc-gateway/releases/latest/download/cc-gateway.exe)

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

Restart Codex and ask it to call `task_list` to verify the connection. Invoke `$cc-orchestrator` for a topology-bound workflow. [Orchestration skill](./skills/cc-orchestrator/SKILL.md)

## Tools Overview

| Tool | Inputs | Behavior |
| --- | --- | --- |
| `task_start` | `workdir`, `prompt`. Optional `title`, `permission_mode`, `max_turns`, `system_prompt`, `isolate`, `base_branch`, `symlink_paths`, `node_id` | Start a task asynchronously. Claude Code uses its `auto` permission mode by default. Omit `max_turns` or set it to `0` for unlimited turns. |
| `task_continue` | `task_id`, `prompt`. Optional `max_turns` | Resume an idle, aborted, or failed task with its existing permission mode. |
| `task_list` | Optional `status_filter` | List all, active, or idle tasks. |
| `task_wait` | `task_id` or `task_ids`. Optional `timeout_sec` | Wait for one task or the first ready task in a batch of up to 32. Batch responses include `other_tasks`. The default wait is 25 seconds and the maximum is 55. |
| `task_inspect` | `task_id`. Optional `tail` | Read recent structured events. The default is 20 and the maximum is 200. |
| `task_interrupt` | `task_id`. Optional `redirect_prompt` | Stop the current process. With a captured session ID, resume with a redirect after it exits. |
| `topology_view` | `workdir`. Optional `node_id`, `depth`, `validate` | Show the projected graph and node occupancy. Defaults to validation and two levels. |
| `task_diff` | `task_id`. Optional `include_patch`, `max_bytes` | Review the changed files, verification receipt, and `gate_stale`. Request the patch explicitly. Its default display limit is 16,000 bytes. |
| `task_verify` | `task_id`. Optional `force_rerun`, `extra_commands`, `verify_steps`, `include_patch`, `max_bytes` | Scan for warnings and run verification for an idle or aborted task. |
| `task_handle_warnings` | `task_id`, `dispositions` | Record an `ignore` action and a nonempty reason for each specified warning on the current tree. |
| `task_merge` | `task_id`. Optional `dispositions`, `commit_message`, `cleanup`, `force_rerun`, `skip_verify` | Commit and merge once warnings are resolved or explicitly handled. Successful merges clean up by default. |
| `task_cleanup` | `task_id`. Optional `force` | Remove an inactive task's worktree and branch. Discarding unmerged commits or local edits requires `force`. |

When active tasks share a working directory, both report `concurrent_workdir_warning` and continue running. MCP responses include structured JSON and a JSON text copy for legacy clients.

## Git Isolation & Topology

Isolated tasks require Git. When commit identity is missing, the gateway supplies a fallback for the Git command. Set `isolate: true` to create a temporary worktree on branch `cc-task/<task_id>`, based on the main checkout's active branch or an explicit `base_branch`. A `node_id` enables isolation and provides a planned scope. Concurrent tasks on that node receive independent worktrees, and a new task reports `concurrent_node_warning` and `concurrent_node_task_ids` when peers are active. `symlink_paths` can expose untracked dependencies such as `node_modules`. These links point to shared content and should be treated as read-only. Windows requires permission to create symlinks.

Commit one `.cc-topology.json` or `.cc-topology.yaml` at the root of the base branch. Use repository-relative, slash-separated paths for code anchors. `*` and `?` match within one path segment and `**` spans directories. Define the hierarchy under `nodes` and declare each real connection once in the top-level `edges`. Use `legend` for node styles and edge layers and `auxiliary_paths` for supporting files. [Example topology](./examples/topology.example.json) · [JSON Schema](./schemas/topology.schema.json)

Open the dashboard's topology view and select a repository to browse one level at a time. Drill down into nodes or inspect a rolled-up edge to see its underlying connections. Node placement and review annotations are saved per repository in the browser. Topology diagnostics flag issues such as dangling references and unclaimed companion files. Optional `probe` notes can record real observations or explain why a probe was unavailable.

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

Isolated tasks read their plan from the base revision. Ordinary Git tasks use `HEAD`. `task_verify` can replace the plan with `verify_steps` or append `extra_commands`. Verification runs with open warnings and reports failures as `verify_failed`. Merge rescans the changes and can reuse a passing verification run for an identical tree and plan. Use `force_rerun: true` when checks depend on ignored files or shared links. Explicitly skipping a declared plan adds a `verify_skipped` warning.

Failures from additional checks stay on the current tree until the matching check passes or its warning is handled.

Review `hard_errors`, `warnings` and `open_warning_count` from `task_diff` and `task_verify`. Merge code and the accompanying topology together. Fix each warning or supply `{warning_id, action: "ignore", reason}` to record the decision against the current `tree_hash`. If the tree changes, review its warnings again. A `warnings_open` merge result includes the unresolved warnings. Successful merges return the handled warnings and record their reasons in Git trailers and task history. Verification logs live under `verify-logs`.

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
