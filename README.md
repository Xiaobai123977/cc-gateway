# cc-gateway

English | [简体中文](./README.zh-CN.md)

[![Software DOI](https://zenodo.org/badge/DOI/10.5281/zenodo.24718046.svg)](https://doi.org/10.5281/zenodo.24718046)
[![Whitepaper DOI](https://zenodo.org/badge/DOI/10.5281/zenodo.24719357.svg)](https://doi.org/10.5281/zenodo.24719357)

**cc-gateway v2.3.1** is a local Go orchestration gateway for running standard ACP (Agent Client Protocol) coding agents in parallel over one Git repository via a minimal **4-tool MCP** (`topology`, `worker`, `wait`, `merge`) and a unified `cc-gateway topology` CLI. It defaults to MiniMax Code (`mcode acp`) and supports any ACP-compatible CLI.

## Core Architecture (v2.3.1)

1. **Unified Topology Query Engine & Zero-Truncation Signposts (Language-Agnostic)** — Organize large codebases into `.cc-topology/` JSON shards with an inverted-index search engine (sub-millisecond at 100k+ nodes). Both coordinator and workers share the single `cc-gateway topology` CLI (with `worker topology` alias and MCP `topology` as a thin wrapper), returning concise progressive-disclosure `hints`. Passing `nodes` to `worker` injects a compact, zero-truncation signpost card (summary, constraints, occupancy, asset counts, and exact inspect command) rather than half-truncated dumps.
2. **Diff-Focused Review + Responsibility-Choice Ledger (`.cc-topology/probe.json`)** — Instead of re-running external test suites inside the gateway, test records (`checks`) and intentional exceptions (`passes`) are committed directly into `.cc-topology/probe.json` alongside the code for Git-traceable review. Daily checks inspect only the current diff: for any finding (`unowned_file`, `missing_anchor_file`, `missing_dep_manifest`), the worker either fixes it or documents a non-empty rationale in `passes`.
3. **Optional Isolation, Decoupled Handoff & Configurable Cache Keepalive** — Leave `isolate` omitted/`false` for read-only exploration or initial topology drafting in-place; set `isolate: true` for parallel code edits in clean Git worktrees (customizable via `--worktree-dir` / `CC_GATEWAY_WORKTREE_DIR`). `worker submit` checks only the worker's own diff and ledger—completely decoupled from concurrent base-branch advances. `wait` defaults to 170s cache keepalive and supports per-client overrides up to 3600s via `/mcp?keepalive=<sec>`.
4. **Per-Repo Queued 20ms Zero-Checkout Merge + `probe.json` 3-Way Auto-Merge** — Concurrent `merge` calls on the same repository automatically serialize in a per-repo queue, compute the combined tree in the Git object database via `git merge-tree --write-tree` (zero disk checkout), deterministically 3-way merge `.cc-topology/probe.json` when it is the sole conflicting file (eliminating ledger hotspot conflicts), publish atomically via `git update-ref --stdin` CAS, and clean up the temporary worktree outside the lock.

## Quick Start

Requires **Go 1.25+** and **Git 2.38+** (for `git merge-tree --write-tree`).

```sh
go test ./...
go build -trimpath -o bin/cc-gateway ./cmd/cc-gateway
./bin/cc-gateway --no-tray --open
```

Register the Streamable HTTP MCP endpoint (`http://127.0.0.1:8765/mcp`):

```sh
codex mcp add cc-gateway --url http://127.0.0.1:8765/mcp
claude mcp add --transport http cc-gateway http://127.0.0.1:8765/mcp
```

Confirm all four tools appear in fixed order: `topology`, `worker`, `wait`, `merge`.

## MCP 4-Tool Reference

| Tool | Parameters | Behavior |
| --- | --- | --- |
| `topology` | `workdir` or `task_id` (omit both for `mode="schema"`); optional `mode` (`shallow`, `node`, `lookup`, `coverage`, `deps`, `schema`), `node_id`, `node_ids`, `depth` (default 2 at root, max 3), `path`, `line`, `symbol`, `query`, `kind`, `limit` (default 20), `offset`. | Two-level architecture skeleton, batch node details with live source line spans, indexed path/symbol/keyword lookup, language-agnostic file-ownership `coverage`, external dependency queries (`deps`), or authoring `schema`. |
| `worker` | `list_capabilities: true` (optional `workdir`); or start (`task_id` omitted/`"new"`): `workdir`, `prompt`, optional `title`, `isolate`, `base_branch`, `nodes`, `model`, `thought_level`, `mode`, `max_turns`; or existing `task_id`: send new `prompt` (auto-resumes if idle, auto-interrupts & redirects if active) or `stop: true` (pure stop). | Starts, resumes, redirects, or stops headless ACP workers (`bypassPermissions`). `nodes` marks module occupancy across same-repo tasks and auto-injects a compact cold-start topology coordinate card (paths, live line spans, constraints). |
| `wait` | `task_id` or `task_ids` (up to 256); optional `peek: true`. | Automatic 170s default cache keepalive (configurable up to 3600s via `--cache-keepalive-sec` or `/mcp?keepalive=<sec>`), carrying `tasks[]` liveness pulses (`turns`, `idle_sec`, `current_tool`). Deduplicates batch completions inside `completed[]` (`checks`, `passed_findings`, `diff_stat`, `touched_modules`, `files_read`). |
| `merge` | `task_id`; optional `commit_message`, `abandon: true`. | Queues a zero-checkout `git merge-tree --write-tree` merge (with deterministic 3-way semantic auto-merge for `.cc-topology/probe.json`), verifies the final diff & ledger, publishes atomically, and cleans up the temporary worktree outside the lock. Set `abandon: true` to discard and clean up immediately. |

## Worker Loopback CLI

```sh
"$CC_GATEWAY_BIN" worker topology --mode shallow|node|lookup|coverage|deps|schema \
  [--node-id ID] [--node-ids A,B] [--depth N] [--path P] [--line N] [--symbol S] \
  [--query Q] [--kind K] [--limit N] [--offset N]

"$CC_GATEWAY_BIN" worker submit
```

## `.cc-topology/` Layout

| File | Role | Schema |
| --- | --- | --- |
| `.cc-topology/topology.json` | 1–2 level architecture skeleton & `auxiliary_paths` (`edges` empty). | [topology.schema.json](./schemas/topology.schema.json) |
| `.cc-topology/leaves/*.json` | Module leaf shards (`parent` points to a skeleton node) with `code_anchors` and leaf-to-leaf `edges`. | [topology-shard.schema.json](./schemas/topology-shard.schema.json) |
| `.cc-topology/dependencies.json` | Direct runtimes, native libs, libraries, CLIs, services, and env vars. | [dependencies.schema.json](./schemas/dependencies.schema.json) |
| `.cc-topology/probe.json` | Git-committed ledger: `nodes` (runtime probe evidence), `checks` (test ledger: `name`, `status`, `note`), and `passes` (responsibility-choice notes). | [probe.schema.json](./schemas/probe.schema.json) |

## Embedded Dashboard

Visit `http://127.0.0.1:8765/` for the zero-dependency 3-panel UI:
1. **Architecture Overview** — Two-level module graph, rolled-up edges, owned file counts, and probe summaries.
2. **Coverage & Ledger** — Language-agnostic file-ownership totals (`owned_files / total_files`), paginated gaps, and responsibility-passed entries.
3. **Tasks & Review** — Live SSE task list showing `files_read`, `touched_modules`, diff findings, `probe.json` `checks` & `passed_findings`, merge conflicts, and recent events.

## Citation & License

Licensed under **Apache-2.0**. See [LICENSE](./LICENSE) and [NOTICE](./NOTICE).
