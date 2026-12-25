# 核心模块梳理与优化 TODO（v2.1.0 已收官）

> **状态**：**v2.1.0 全部批次改造、外围扫尾、GitHub 发布与本机真机验收已圆满完成**（核心提交：`fa6b468`、`7170683`、`6f19337`，发布标签：`v2.1.0`）。

---

## 核心设计共识（已拍板）

1. **项目本质不是“硬护栏监狱”，而是“高压缩率的活体代码目录”**：
   - 把几千行大文件拆成 20~50 个**代码叶子**（每个叶子一句摘要 + 绑定约 100~200 行逻辑并带源码行号），让 AI 和人先扫目录再精准跳读，不必从零盲读大文件。
2. **普适通用，彻底语言无关**：
   - 彻底删掉 Go 专属 AST / 多语言死代码可达性分析（`reachability.go`）；`coverage` 简化为纯语言无关的**全仓文件归属覆盖率**（老仓库重建拓扑查漏专用）。
3. **日常只验本次 Diff，不做无意义的全仓重扫与重复测试**：
   - 砍掉网关强制外部 `verify` 测试引擎；测试流水账与责任二选一的 `pass` 理由**写入仓库内 JSON 台账文件（类似 `probe.json`），随代码一起提交进 Git 历史**，可按提交哈希精准溯源查证。
4. **统一的“责任二选一”模型（替代割裂的硬拦截/软警告）**：
   - 面对任何疑点只有两条路：**要么修掉问题，要么把真实情况写进仓库台账并打 `pass` 标记**，由执行者负责、确保后人可理解。
   - 不强禁多模块共享同一文件，不对真实世界代码强设行数上限。
5. **隔离工作树是可选项，砍掉软链接这套防御**：
   - 老仓库初始化拓扑 / 只读摸底可直接不隔离、在主目录原地进行；多任务并发改代码时再显式开启 `isolate: true`。
   - 砍掉 `symlink_paths` 软链接及附带 ~120 行防篡改校验代码。

---

## 分批施工路线（已拍板：分两批推进）

- **第 1 批（地基提速 + 真并发拆锁 + 修真 Bug，不破坏现有对外协议）** ✅ 已完成验收：
  - `topology` 5 项查询器性能与百并发扩展；
  - `manager` 拆全局大锁 `m.mu` + 异步写历史（去重复大字段）+ `trackedTopology` 移出锁 + 清理目录移出主仓锁 + 修复子代理 `occupied` 看不到兄弟占用的 Bug + 放宽 `Wait` 32 上限；
  - `worktree` 支持自定义 worktree 存放根路径。
- **第 2 批（`gate` 大瘦身 + 仓库 JSON 台账 + 4 工具极简 MCP + 免检出合并 + 砍软链接，v2.1.0）** ✅ 已完成验收：
  - `gate` 彻底删死代码分析、解除 `overlapping_owner`、改 Diff 聚焦 + 责任二选一仓库台账 + 砍强制外部 `verify` 测试引擎；
  - `worktree` 联动改原生 `git merge-tree --write-tree` 免检出 20ms 合并 + 砍 `symlink_paths`；
  - `manager` 交差与主分支解耦、每仓库极速合入排队、`Wait` 批量返回、联动删减 `verify`/`debt` 沉重逻辑；
  - `mcp` 5 工具精简为 4 工具（删 `verify`、瘦身 `worker` / `wait` / `merge` / `topology` 入参）。

---

## 模块审查进度

- [x] `internal/topology`（架构导航引擎）
- [x] `internal/gate`（漂移门控、硬拦截 vs 软警告、四象限账本）
- [x] `internal/worktree`（Git Worktree 隔离、合并预检与原子发布）
- [x] `internal/manager`（任务生命周期、调度与验收合入协调）

---

## 一、`internal/topology`（架构导航引擎）

**当前结论**：功能完整、日常小中型仓库性能足够，**现阶段无需急改**。DFS 前序区间 `[ordinal, end)`、CSR 压缩边表、Glob 目录前缀分桶属于又轻又快的核心资产，后续继续保留。

### A. 查询器性能与百并发扩展（目标：65 万节点级毫秒响应 + 70~200 并发不堵车）

- [x] **给关键词搜索补轻量倒排索引**（`internal/topology/index_lookup.go`）
  - 现状：`search(query)` 每次遍历全量 `idx.nodes` 逐字段 `strings.Contains`，复杂度 O(N × F)，65 万节点会掉到百毫秒~秒级。
  - 方向：建索引时顺手维护轻量词元/2-gram 倒排表，查询走倒排交集，把 65 万节点查询压回 1ms 内。
- [x] **干掉 `queryNode` 里的 O(N) 全树递归**（`internal/topology/index_query.go`、`internal/topology/verify.go`）
  - 现状：`queryNode` 算 `EffectiveVerify` 时调了 `tree.ResolveTaskVerifyPlan`，每次从根全树递归搜索。
  - 方向：直接顺着 `idx.nodes[ordinal].parent` 向上走 O(depth) 步（通常 3~5 步）拼出验收计划。
- [x] **放宽缓存槽位 + 读盘建表移出全局锁**（`internal/topology/index_cache.go`）
  - 现状：`indexCacheCapacity = 4` 在 70~200 并发 worktree 下几乎必然互相挤出缓存；且 `readTopologyMeta`、`assemble()`、`NewIndex()` 全在 `cache.mu.Lock()` 全局锁里执行，一个冷目录重建会卡住全部并发请求。
  - 方向：槽位放宽（如 32~64，按大工程并发需求设定）；把读盘和建索引移出全局锁，并按 `root` 做同目录并发合并（singleflight）。
- [x] **瘦身 3 个冗余大 Map，减少内存与建表耗时**（`internal/topology/index.go`）
  - 现状：同时维护 `ByID`、`ParentOf`、`DepthOf`、`positions` 4 份 `map[string]`。
  - 方向：只保留 `positions map[string]int`，其余改为通过 `idx.nodes[pos]` 访问的极简方法。
- [x] **按 10 倍量级按需放宽硬上限**（`internal/topology/topology.go`、`internal/topology/layout.go`）
  - 现状：硬编码 `MaxNodes = 65536`、`MaxShards = 2048`、`TotalSizeLimit = 32 MiB`。
  - 方向：真要跑 65 万节点规模时对应抬高上限。

### B. 未来可选演进项（v2.1.0 暂不实施，按需再看）

- [ ] **代码叶子“目录盲区”软提醒**（如未来需要语言无关的大文件覆盖度提示，再按需评估）。
- [x] **非 Go 语言符号解析定位**：v2.1.0 已彻底去语言特化，`gate` 不再依赖任何语言 AST/正则，`source.go` 仅作 `topology` 查询行号辅助展示。

### C. 可选代码洁癖

- [x] `BuildTaskContext` 与硬编码调度 Prompt 已在第 2 批随 `nodes` 降级为轻量占用标签一并彻底删除。

---

## 二、`internal/gate`（防腐债务与验收引擎）

**当前结论**：`gate` 目前 1,100 行里，很大一部分逻辑（Go 专属 AST 符号硬拦、Go/多语言正则死代码可达性图、`overlapping_owner` 禁令、强制全仓重扫与强制全量重跑外部 `verify`）与“普适通用、只验 Diff、责任台账二选一、不重复跑测试”的原始构想存在较大偏差。先完整记账，待审完 `worktree` 与 `manager` 后统一拍板取舍。

### A. 与原生设计对齐的方向（重大理念取舍，待通盘拍板）

- [x] **彻底去语言特化，删死代码分析，简化 `coverage`**（`internal/gate/reachability.go`、`internal/gate/debt.go`、`internal/topology/source.go`）
  - 现状：Go 走 `go/parser` 享一等公民硬拦截与包内引用图，TS/JS/Python/Rust 走脆弱正则，其它语言完全失明；同时导致 Go 文件双倍 AST 解析与裸标识符误判。
  - 方向：彻底删除 `reachability.go` 死代码可达性分析，不再为单一语言开后门；`coverage` 简化为纯语言无关的**全仓文件归属覆盖率（已归属 / 未归属）**，服务于老仓库重建拓扑查漏。
- [x] **验收从“全仓扫描”改为“聚焦本次 Diff 变更文件”**（`internal/gate/debt.go`）
  - 现状：每次自检/验收都扫全仓文件并建全仓引用图，大仓库百并发下很快成为性能瓶颈（叠加 `paths.go` 无分桶 glob 扫描）。
  - 方向：只围绕本次任务实际修改的 Diff 文件和涉及的拓扑分片做检查，复杂度从 O(全仓库) 降为 O(变更集)。
- [x] **解除 `overlapping_owner` 伪禁令**（`internal/gate/debt.go`）
  - 现状：禁止两个模块认领同一个文件。
  - 方向：允许真实世界里的共享文件/大文件由多个模块或代码叶子共同引用，不强制一文件一模块。
- [x] **把“硬拦截 / 软警告”统一为“责任二选一（修复 或 说明原因 + pass）”**（`internal/gate/debt.go`、`internal/gate/model.go`）
  - 现状：5 类债务直接硬拦截且阻断后续流程。
  - 方向：发现任何异常/疑点时，允许执行者二选一——要么直接修掉，要么把真实情况写明并打上 `pass` 标记留痕，由主控审阅。
- [x] **砍掉强制外部 `verify` 执行引擎，改为“随 Git 提交的仓库 JSON 测试/责任台账”**（`internal/gate/verify.go`）
  - 现状：网关内置整套外部命令调度、继承合并与回执缓存，在交差与合入时反复强制重跑全量测试，耗时过长且测试本身只能证明特定条件下的可用性。
  - 方向：彻底不再由网关强制替子代理重跑测试；改为**写入仓库内 JSON 台账文件（类似 `probe.json`），随代码提交进 Git 历史**，记录某次提交跑过了什么测试、状态与结果、以及例外项的 `pass` 说明，供主控审阅与按提交哈希精准溯源查证。

---

## 三、`internal/worktree`（Git 隔离与合并引擎）

**当前结论**：全仓工程质量最扎实的核心基座，95% 以上直接调用原生 `git` 命令（含原子事务发布与临时草稿纸快照），**主体无需推翻，继续保留**。

### A. 联动大提速 & 大工程适配项

- [x] **联动砍测试改造：合并预检改为原生 `git merge-tree --write-tree` 免检出合并**（`internal/worktree/merge.go`）
  - 现状：基准分支推进后，`mergeCandidate` 需临时新建 `--detach` worktree 并完整铺开整仓文件到硬盘跑 `git merge`，主要是为了在硬盘上跑外部测试命令，大仓库每次合并耗时数秒且磁盘 IO 重。
  - 方向：配合砍掉网关强制测试后，直接用 Git 原生 `git merge-tree --write-tree` 在对象库中零检出计算合并树与冲突，再 `commit-tree` 生成合并提交，将并发合入压到几十毫秒级、省掉 99% 硬盘拷贝。
- [x] **支持自定义 Worktree 存放根路径**（`internal/worktree/git.go`、`internal/worktree/merge.go`）
  - 现状：临时工作目录写死 `os.MkdirTemp("", ...)`，Windows 默认全塞在 C 盘 `%TEMP%`，70~200 并发大项目易打爆 C 盘且跨盘拷贝慢。
  - 方向：支持配置自定义 worktree 根路径（放到空间充裕的数据盘）。
- [x] **砍掉 `symlink_paths` 软链接及附带防篡改防御代码**（`internal/worktree/git.go`、`internal/worktree/diff.go`）
  - 现状：为给裸 worktree 共享忽略依赖，自己写了 `os.Symlink` 建软链 + 近 120 行排除/防修改/防误提交/清理特判逻辑，且存在污染主仓依赖与 Windows 非管理员权限问题。
  - 方向：老仓库初始化与只读排查直接采用不隔离模式原地执行，彻底解决依赖问题；隔离工作树保持纯净原生 `git worktree`，直接砍掉 `symlink_paths` 及其防御代码。
- [x] **顺带收益（无需单独大改）**：减少高频重复快照检查后，`.git/objects` 悬空对象增长压力自然大幅减轻。

---

## 四、`internal/manager`（任务调度与闭环总编排）

**当前结论**：脉络清晰，但骨子里是按“单并发、世界静止”思维写的——存在大量串行大锁与防御性误打回，在 70~200 并发大工程下极易互相卡死或踩踏重试；同时背负了大量随 `gate` 而来的复杂度，伴随 `gate` 瘦身可同步减负。

### A. 真并发改造（消除阻塞点与误打回）

- [x] **拆掉全局大锁 `m.mu`，实现状态与写盘解耦**（`internal/manager/manager.go`、`internal/manager/history.go`）
  - 现状：所有任务状态变更、流式事件、同步写 `history.jsonl`（每次重复序列化 64KB `SystemPrompt` 等大字段）、以及全员广播唤醒全挤在一把 `m.mu` 大锁里；且历史文件只追加不归档，启动全量加载。
  - 方向：拆成三块——花名册只留纳秒级登记短锁（或 `sync.Map`）+ **每任务独立小锁** + **写历史移出锁交由后台单协程异步落盘**；大块 `SystemPrompt` 仅写一次不重复抄写，支持历史归档/裁剪。
- [x] **交差（`submit`）与主分支解耦，消除百并发踩踏活锁**（`internal/manager/worker.go`）
  - 现状：子代理交差时绑死主分支不能推进，一旦并发任务在期间合入主分支，交差直接报错作废重来，高并发极易活锁。
  - 方向：子代理交差只验收并冻结**自己分支上的成果**（本次 Diff + 拓扑检查 + 提交哈希测试流水账），彻底不管主分支是否前进，百并发各自独立交差、零互相打回。
- [x] **合入（`merge`）改为每仓库极速排队，消除并发 `ErrMergeChanged` 互撞报错**（`internal/manager/review.go`）
  - 现状：多个并发合入同时进来时，只要主分支被前一个推进，其余合入直接撞 `ErrMergeChanged` 报错打回。
  - 方向：配合 `worktree` 的 `git merge-tree --write-tree`（20ms 免检出合并），同仓库合入依次排队自动拿最新主分支 → 对象库合并 → 原子发布；除非真有代码文本冲突，否则并发合入自动排着队全部成功。
- [x] **删临时大目录挪出主仓锁 + 修复锁内调 Git 阻塞**（`internal/manager/review.go`、`internal/manager/debt.go`）
  - 现状：合入后清理 worktree 锁着仓库大锁删整棵大目录，堵死其他任务合入；`trackedTopology` 锁着 `cache.mu` 调外部 `git cat-file` 阻塞并发查询；内部多套小缓存容量仅 8~16。
  - 方向：删除临时目录挪到主仓锁外（可异步清理）；所有缓存一律放锁后再调外部 `git` 并按需放宽容量。

### B. `Wait` 重设计与真 Bug 修复

- [x] **重新设计 `Wait` 机制**（`internal/manager/manager.go`）
  - 现状：硬编码 `WaitTaskLimit = 32` 装不下 70~200 并发；一次只能返回 1 个完成结果，其余已完成任务仅列简略状态；依赖全员惊群广播反复抢大锁重扫。
  - 方向：放宽/取消 32 上限；支持一次批量收走所有已完成任务结果；改为按目标任务终态精准唤醒。
- [x] **修复子代理查拓扑看不到兄弟占用（`occupied`）的 Bug**（`internal/manager/topology_query.go`）
  - 现状：`topologyOccupancy` 用当前查询目录（子代理自己的隔离 worktree 路径）去匹配其他任务的 `RepoRoot`/`WorktreePath`，导致路径永远对不上，子代理查拓扑时看不到同仓库其他并发任务正在占用的模块。
  - 方向：统一按任务所属 `RepoRoot` 匹配活跃占用状态。

### C. 联动 `gate` 瘦身同步减负

- [x] 随 `gate` 砍掉强制外部测试和全仓债务扫描后，同步大幅删减 `review.go`、`verify.go`、`debt.go` 中围绕全仓基线/候选树测试回执与日志目录的沉重逻辑（`committedDebt`、`verifyLogs` 等可一并退役）。

---

## 五、`internal/mcp`（MCP 工具面瘦身：5 工具 → 4 工具）

- [x] **彻底删除 `verify` 工具**（`internal/mcp/review.go`、`internal/mcp/server.go`）
  - 理由：砍掉网关强制跑测试后，`verify` 工具已无独立存在必要；拓扑完整性、本次 Diff 归属与仓库 JSON 台账核对自动融进交差与合入流程。
- [x] **大幅精简 `worker` 参数（19 个 → 约 10 个核心参数）**（`internal/mcp/server.go`）
  - 砍掉 `interrupt` 与 `redirect_prompt`：改为对同一 `task_id` 直接发新 `prompt`（空闲=续跑，运行中=自动打断转向）。
  - 砍掉 `permission_mode`、`system_prompt`、`config_options`、`symlink_paths`；将 `node_id` / `node_ids` 合并为极轻的 `nodes` 占用标签（仅标记模块占用，不再自动拼 16KB 重上下文）。
  - **保留 `isolate` 为可选项**（初始化拓扑/只读摸底不隔离，并发改代码时按需开启），保留 `task_id`、`workdir`、`prompt`、`title`、`model`、`thought_level`、`mode`、`max_turns`、`base_branch`、`list_capabilities`。
- [x] **精简 `wait` 工具（挂起等待 + 缓存保活）**（`internal/mcp/server.go`）
  - 保留作为标准 MCP 客户端的阻塞等待与 150s 缓存保活机制；取消 32 个任务上限，精简冗余参数（聚焦 `task_ids`），一次打包返回所有已完成任务。
- [x] **精简 `merge` 工具（收口发布 + 自动清理）**（`internal/mcp/review.go`）
  - 保留为极简收口按钮，只留 `task_id`、`commit_message`、`abandon` 3 个核心参数；后台自动排队免检出合并 + 核对台账 + 异步清理临时 worktree 与分支。
- [x] **同步精简 `topology` 参数**（`internal/mcp/topology.go`）
  - 砍掉死代码相关的 `quadrant` 四象限过滤参数，保留纯语言无关的文件归属 `coverage` 供老仓库重建拓扑查漏。

---

## 六、外围壳子审查清单

### 1. `internal/runner`（ACP 子代理执行器）& `internal/subprocess`（进程树工具）

**当前结论**：`runner` 主体扎实规范；`subprocess` 中原供 `gate/verify.go` 使用的 `RunTree` 和 `Shell` 在第 2 批后已成零调用死代码，但其中的 `startTree`（Windows Job Object）恰好就是 `runner` 缺少的进程树必杀能力，合并重构一举两得。

- [x] **导出 `subprocess.StartTree` 接入 `runner`，同时删除死代码 `RunTree` / `Shell`**（`internal/subprocess/tree*.go`、`internal/runner/process_*.go`、`internal/runner/runner.go`）
  - 现状：Unix 已用进程组杀整棵树，但 Windows `runner` 的 `hardStop` 仅调 `cmd.Process.Kill()` 只杀直接子进程 `node.exe`（孙进程会变孤儿、攥着 stdout 管道导致回合卡死、并锁死 worktree 目录删不掉）；与此同时 `subprocess` 里已有现成的 Windows Job Object `startTree` 实现，而 `RunTree` 和 `Shell` 已零调用。
  - 方向：将 `subprocess.StartTree(cmd) (stop func(), err error)` 导出直接给 `runner` 复用，删除死代码 `RunTree`、`Shell` 及 `.cc-topology/dependencies.json` 中失效的 `cli-cmd-exe`/`cli-sh` 依赖项。
- [x] **给 `Probe()` 能力探查加轻量短缓存 + 清理 `ConfigOptions` 残留**（`internal/runner/runner.go`）
  - 现状：每次 `list_capabilities` / `/api/capabilities` 都冷启动一次全新 `node.exe`（耗时 1~2 秒）；且上层已砍掉 `ConfigOptions` 透传，底层协商分支已成死代码。
  - 方向：为 `Probe()` 加短 TTL 内存缓存（如 30~60 秒）；清理未使用的 `Request.ConfigOptions` 残留。

### 2. `cmd/cc-gateway`（入口与子任务 CLI）

**当前结论**：主体清爽，只需清理第 2 批重构留下的 3 处小尾巴。

- [x] **删除死代码 `diagnosticTail` 及废弃 `dataDir` 透传**（`cmd/cc-gateway/worker.go`、`service.go`、`main.go`、`internal/manager/manager.go`）
  - 现状：`worker.go` 中 `diagnosticTail()` 已无生产调用；`manager.New` 的 `dataDir` 参数原仅用于 `verify-logs` 已彻底失效，且 `--no-tray` 命令行模式仍会多余创建并探写空 `cc-gateway-data` 目录。
  - 方向：删掉 `diagnosticTail` 及其测试、移除 `manager.New` 的废弃 `dataDir` 参数（仅 Windows 托盘模式写日志时才按需初始化日志目录）。
- [x] **小细节打磨**（`cmd/cc-gateway/worker.go`、`signals_unix.go`）
  - `callWorker` 校验回环地址时兼容 `localhost` 字面量；更新 `signals_unix.go` 中过时的 `"Claude process groups"` 注释。

### 3. `internal/web`、`internal/tray`、`internal/workerapi`、`internal/textutil`

**当前结论**：全部检查完毕，**零真残留，无需改动**。
- `internal/web`：第 2 批已完整适配新字段（覆盖率待处理/已放行、`findings`/`passed_findings`/`checks`、已删 `/verify-log`），仅 `index.html` 沿用了一处无害的 CSS 类名 `class="quadrants"`。
- `internal/tray`：纯 Windows 托盘壳子，与业务零耦合，零残留。
- `internal/workerapi`（78 行）与 `internal/textutil`（19 行 UTF-8 安全截断）：极简干净，零残留。

---

## 七、v2.1.0 发布与本机部署验收记录

- [x] **代码提交与发版**：`fa6b468`（第 1 批）→ `7170683`（第 2 批 v2.1.0，净删减 3,724 行）→ `6f19337`（外围扫尾），已推送至 `origin/main` 并打标推送 **`v2.1.0`** 触发 GitHub Release 三平台自动打包。
- [x] **本机全局 Skill 同步**：已同步更新 `C:\Users\Administrator\.agents\skills\cc-orchestrator\SKILL.md` 为 v2.1.0（4 工具 + `probe.json` 台账 + 256 批量等待 + 队列免检出合入）。
- [x] **本机网关二进制更新**：使用 `CGO_ENABLED=0 go build -trimpath -ldflags="-H=windowsgui -s -w -X cc-gateway/internal/mcp.Version=2.1.0"` 编译并替换 `D:\cc-gateway\cc-gateway.exe`（**10.52 MB，无黑窗托盘版**；同步更新 `D:\CC\dist\cc-gateway.exe`）。
- [x] **真机 6 项端到端实测全部通过**：
  - MCP `initialize` 返回 `version: 2.1.0`；
  - `tools/list` 固定返回 4 工具（`topology` / `worker` / `wait` / `merge`）；
  - `topology(mode="coverage")` 返回 `93/93` 已归属、`0` 缺口；
  - `worker(list_capabilities: true)` 对接本机 `minimax-code 0.9.2`（8 模型），冷启动 `2059ms` → 命中缓存 `4ms`；
  - Web `/api/topology` 返回 `200 OK`（28 模块 / 49 折叠连线）；
  - 真实派发非隔离 `mcode acp` 只读任务 + `wait` 实测返回 `1.25.0`（`files_read: 1`）。
