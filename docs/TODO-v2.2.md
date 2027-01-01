# cc-gateway v2.2 迭代与专项研究 TODO

> 本文档用于持续记录 v2.2 的小改动需求清单与「更快、更强」专项研究结论。

---

## 一、小修改清单（收集讨论中）

### 1. `wait` 缓存保活机制优化
- [x] **调高默认保活间隔**：`DefaultCacheKeepalive` 在 v2.2.0 从 `150s` 调整为 `240s`，v2.2.1 按实测收敛为 `170s`。
- [x] **解除 `maxWaitSeconds = 600` 对保活的隐式截断**：允许长缓存保活最长到 `3600s` 真正生效。
- [x] **按客户端区分缓存保活时长**：保留 `--cache-keepalive-sec` 作为全局默认，同时支持 `/mcp?keepalive=<sec>` 按客户端覆盖（`0..3600`）。

### 2. Skill 编排策略补充（防巨无霸单任务）
- [x] 在 `skills/cc-orchestrator/SKILL.md` 补充任务拆分与并行派发原则，并同步 170s 保活说明。

### 3. （暂缓 / 低优先级）仪表盘「选择文件夹」与最近仓库切换
- [-] 展示页日常使用频率低，暂不投入改动。

---

## 二、专项研究：如何让编排机制更快、更强

### 1. `probe.json` 语义自动合并
- [x] 多隔离 worktree 并发 `merge` 时，当冲突文件有且仅有 `.cc-topology/probe.json` 时，在 Git 对象库中执行严格三路 JSON 合并（`nodes`/`passes` 同 key 冲突老实退回，`checks` 追加去重）。

### 2. 压缩子代理冷启动盲摸（充分发挥拓扑价值）
- [x] 传 `nodes` 启动子代理时，在锁外通过缓存拓扑索引注入冷启动导航名片（v2.2.0 初始 2 KiB，现放宽至 32 KiB 预算：摘要 + 约束 + 叶子文件路径与实时行号区间），保留 `worker topology` 按需深挖。

### 3. ~~`wait` 保活异常哨兵~~（已否决）
- [-] 架构边界清晰化：工具调用超时、流式断连超时、死循环防护属于成熟 ACP 子代理自身的运行时职责，网关保持薄编排层，不重复造轮子。

---

## 三、待商议优化清单（v2.2.1 源码核验与 4 路子代理实测）

> 记录 2027-01-01 对 `c574dce` 开展 4 路只读子代理研究后沉淀的待拍板事项。仅整理结论与权衡，尚未动代码。

### 1. `wait` 契约修复（保活脉冲 + 完成态去重）
- [ ] **完成态去重（实测 Bug）**：`internal/mcp/server.go:248-259` 中 `wait()` 把同一完成任务同时写入顶层与 `completed[0]`，导致单任务返回体积翻倍（实测 `completed=1` 时 `8,967 B`，`completed=0` 时 `4,352 B`）。需去重且保留全部状态与 `other_tasks` 脉冲信息。
- [ ] **保活态补回极短脉冲**：`internal/mcp/server.go:245-247` 触发 `keepalive` 时返回的 `keepaliveResult` 仅含 `running_count`/`task_ids`/`next`，**丢失**了运行中任务的 `turns`/`idle_sec`/`current_tool`。补回极短脉冲（仅作观测，不越界做自动杀进程哨兵），防止某个子代理卡死在测试 IO 时主控被盲目通知继续等待。
- [ ] **保活策略共识备忘**：按 5m 缓存 TTL 估算（读 `0.1×` vs 写 `1.25×–2×`），30 分钟内每 ~3 分钟保活（`170s`）**显著省钱**；重点不是砍保活，而是给历史上下文和返回载荷瘦身（并按客户端缓存 TTL 用 `/mcp?keepalive=<sec>` 覆盖）。
- [ ] **主控侧上限与 SDK 双通道评估**：确认所用 MCP 客户端是否同时将 `StructuredContent` 与 `Content[0].TextContent` 喂给模型（`go-sdk v1.8.0` 及 `server.go:310-312`）；评估 `merge` 大变更文件列表（已移除 `mergeFileLimit=50`）与 `completed[256]` 极端情况下的预览收口。

### 2. 让子代理真正“看见”拓扑（补强自动展开 `NavigationCard`）
- [ ] **补 1 跳 `edges`（上下游关系）**：`internal/topology/index_query.go:603-686` 当前只输出节点摘要、`constraints` 与 `path: Symbol(Lstart-Lend)`，86 条真实 `edges` 一条不进卡片；32 KiB 预算完全够装 1 跳关系。
- [ ] **补同包/关联测试文件坐标**：仓库 27 个 `*_test.go`（6,547 行，占 Go 代码量 37%）被 `isProductionFile`/`IsTestPath` 排除出锚点，导致子代理做精准增量测试时仍要翻目录找测试。
- [ ] **按需评估签名摘要与占用提示**：`source.go` 目前只提取符号 `[2]int` 行号范围，无函数签名/结构体字段；且卡片不含同仓其他任务占用状态。是否补入待商议（需兼顾语言无关）。

### 3. 测试规范与 `probe.json` 台账逻辑深化
- [ ] **核心定位明确**：`probe.json` 就是**测试规范本身**——以落账（`checks`: `passed`/`failed`/`untested` + `note`；`passes`: 责任二选一非空理由）把测试约束在“**高效、增量、有质量**”，既不盲目追求虚假全量空跑，也不潦草静默跳过。
- [ ] **测试纪律落地**：约定“不重复测已通过且未受影响的包；只做增量有意义的验证；遇到过时/卡死的测试先修测试再跑”。
- [ ] **待压测项**：`probe.json` 的 `passes` 机制在本仓库历史上尚未实际使用过，需在真实大项目并发缺口场景下观察体验。

### 4. 重写 `skills/cc-orchestrator/SKILL.md`
- [ ] **去掉主控粘贴完整 `schema`**：已核实 `cmd/cc-gateway/worker.go:103-104` 支持子代理本地直接执行 `worker topology --mode schema`（无需联网或已有拓扑）。删除 `SKILL.md:12` 要求主控逐任务复制 ~2.6 KiB `schema` 的指示，直接砍掉主控高价输出 token 与常驻历史垃圾。
- [ ] **补齐核心纪律**：① 主控少输出、靠网关自动展开拓扑；② 上述增量测试与 `probe.json` 规范；③ `wait` 批量等待与观察 `turns`/`idle_sec` 脉冲防卡死；④ 小任务不乱拆、跨模块先落契约再并发。

### 5. 时间维度、全局任务文档与大文件拆分（待定范围/优先级）
- [ ] **时间维度分层（已辨析）**：
  - *实测新鲜度（低风险推荐）*：不改 `probe.json` schema，可只读用 `git log` 动态提示“该节点锚点文件晚于 `probe.json` 提交多少次”。
  - *决策/否决理由（推荐极简落位）*：如“170s 为实测上限勿盲目调回 240s”“已否决自动杀进程哨兵”等反直觉结论，记在节点 `constraints` 或独立决策记录，避免新会话重踩旧坑。
  - *在途任务文档（单写者原则）*：若维护全局批次/路线图文档，**只由主控单写者维护**，绝不让并发子代理共写同一文件，也不往 `.cc-topology/` 塞高频 WIP 进度（避免合并冲突与双写漂移）。
- [ ] **大文件物理拆分（独立重构，优先级靠后）**：当前自举拓扑中“每节点 ~200 行”只是均值巧合，核心热点为 `internal/runner/runner.go`（1,372 行，单叶子背整文件）、`internal/manager/manager.go`（1,049 行，4 叶子共享）、`internal/topology/index_query.go`（686 行）。后续可按职责拆分文件并同步叶子锚点。
- [ ] **其他待观察点**：默认 `thinkingEffort=high` 对小分片单轮延迟的影响；跨模块横向契约（如改输出上限联动 `mcp`/`gate`/`worktree`/`topology` 及 6 个测试文件）需靠 `edges`/约束而非仅靠拆文件解决。

---

## 四、v2.3.1 待办与边界收敛（基于真实大仓 5 路并发实测复盘）

> 边界已明确：**视觉验收、外部夹具 `../fixtures`、Gradle 并发参数不归网关管**（归目标项目 / `SKILL.md`）；网关只治台账 Delta 与返回契约两根主线。

### 网关侧（本轮实施）
- [ ] **台账 Delta**：在 `evaluateSubmission` 与 `Merge` 读取基准提交 `originalProbes`，`wait` / `merge` 默认只返本分支新增/变更的 `checks` + `checks_total`（消除 48–52 KB 历史回灌）。
- [ ] **保留提交后 `summary`**：移除 `internal/mcp/server.go:208-210` 对已提交成功任务丢弃 `FinalResult` 的逻辑，让主控真正看到结论。
- [ ] **`wait` 统一 `completed[]`**：单任务与批量完成返回同一套 `{task_id, status, timed_out, other_tasks, completed[]}` 结构。
- [ ] **`probe.json` 报错带示例**：`DecodeProbeDocumentStrict` 报错附 1 行正确 JSON 示例；`workerProtocol()` 明示 `passes` 是对象 map 而非字符串数组。
- [ ] **`node` 查询提示**：`addQueryHints` 在 `result.Nodes` 非空时说明子节点位于平级 `nodes[]`（而非 `node.children`）。

### Skill 侧（本轮实施，不越界进网关）
- [x] 补 Windows/Gradle 并发重构建提示（`--max-workers=2` 及合理 test `maxHeapSize`）。
- [x] 补长只读审计报告落盘回路径约定（不指望 `wait` 的 4,096 B `summary` 硬装）。
- [-] UI/WebView 视觉验收属于特定项目场景而非通用编排规则，已从 `SKILL.md` 移除。

### 6. 核心根因与已收敛架构方向：统一查询内核 + 消除“半截截断”
- [ ] **唯一权威查询内核 + MCP 薄壳**：
  - 将拓扑查询彻底归一到同一套内核与 CLI（`cc-gateway topology`，保留 `worker topology` 别名兼容），统一参数、场景化 `--help`、输出结构与渐进披露路标；
  - 保留 MCP `topology` 工具作为**纯薄壳转发**（兼顾无 Shell / 远程 / 沙盒客户端与热缓存），避免两套逻辑和说明漂移；后续新增账目类型或查询维度只改一处。
- [ ] **消灭“半截截断 = 白传”原则**：
  - 对严谨的现代模型，**截断到一半的展开信息等于白传**（如 50 KiB 只传 32 KiB 并标 `truncated`，模型一定会重新核实一遍，反而双重浪费上下文）；
  - 启动注入收口为两档清晰策略：**要么给极简完整路标**（负责的节点 ID、关联 `edges`/`deps`/`probe.nodes`/`occupied`/`*_test.go` 数量 + 一行可复制的查询命令，零截断），**要么按需一次性拉取完整原子节点**，去掉尴尬的半截截断区。
- [ ] **补全并场景化 `workerProtocol()`（`internal/manager/worker.go:15-25`）与 `SKILL.md`**：当前只丢了一行残缺语法（漏列 `--node-ids`/`--query`/`--line`/`--depth`/`--kind`/`--limit`/`--offset`），补成按“你要干什么 → 跑哪条命令”的场景引导（含 `lookup`/`node`/`deps`/`coverage`/`schema` 与 `probe.json` 增量测试规范）。
- [ ] **分片定位（已确认）**：`.cc-topology/` 拆为 4 类文件（`topology.json` 骨架不含连线、`leaves/*.json` 含 86 条真实 `edges` 与锚点、`dependencies.json` 外部依赖、`probe.json` 含 `nodes`/`checks`/`passes`）继续保留以防单文件爆上下文，靠统一查询内核 + 路标把分散资产串起来。
