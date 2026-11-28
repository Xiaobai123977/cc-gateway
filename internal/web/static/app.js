"use strict";

const byID = (id) => document.getElementById(id);
const statusLabels = { queued: "排队", running: "运行中", idle: "待命", aborted: "已中断", failed: "失败" };
const prLabels = { unmerged: "待合入", gate_passed: "门禁通过", drift_violation: "门禁拦截", conflict: "合入冲突", merged: "已合入" };
const eventLabels = {
  session: "会话", status: "状态", turn: "模型轮次", thinking: "思考", text: "输出",
  tool_start: "工具开始", tool_update: "工具参数", tool_end: "工具结束", result: "最终结果", error: "错误",
};
const statusMessages = {
  queued: "等待启动", running: "开始运行", idle: "本轮完成", aborted: "任务已中断",
  "interruption requested": "已请求中断",
  "Session captured": "已获取会话 ID",
  "Assistant turn started": "模型开始本轮响应",
  "Another task is active in this working directory": "此工作目录有其他任务运行",
};
const clock = new Intl.DateTimeFormat("zh-CN", { hourCycle: "h23", hour: "2-digit", minute: "2-digit", second: "2-digit" });
const rows = new Map();
const dashboard = byID("dashboard");
const list = byID("tasks");
const query = byID("query");
const detail = byID("detail");
const events = byID("events");
const log = byID("event-log");
const copy = byID("copy");
const filterButtons = [...document.querySelectorAll("[data-filter]")];
const singleColumn = window.matchMedia("(max-width: 920px)");

let tasks = [];
let filter = "all";
let selected = "";
let selectionButton = null;
let observedAt = performance.now();
let connected = false;
let loaded = false;
let revision = 0;
let lastSequence = 0;
let pending;
let retryAt = 0;
let sessionID = "";

byID("endpoint").textContent = window.location.host;

function active(task) {
  return task.status === "queued" || task.status === "running";
}

function problem(task) {
  return task.status === "aborted" || task.status === "failed";
}

function updateBadge(badge, task) {
  badge.className = "badge " + task.status;
  badge.textContent = statusLabels[task.status] || task.status;
}

function duration(seconds) {
  if (seconds < 60) return seconds + "s";
  if (seconds < 3600) return Math.floor(seconds / 60) + ":" + String(seconds % 60).padStart(2, "0");
  return Math.floor(seconds / 3600) + "h " + Math.floor((seconds % 3600) / 60) + "m";
}

function updateTimers() {
  const drift = connected ? Math.floor((performance.now() - observedAt) / 1000) : 0;
  for (const task of tasks) {
    const row = rows.get(task.task_id);
    const seconds = task.elapsed_sec + (task.status === "running" ? drift : 0);
    if (row && !row.node.hidden) row.duration.textContent = duration(seconds);
    if (task.task_id === selected) byID("detail-duration").textContent = duration(seconds);
  }
}

function createRow(id) {
  const node = byID("task-template").content.firstElementChild.cloneNode(true);
  const row = { node, button: node.querySelector(".task"), revision: -1 };
  for (const name of ["title", "path", "id", "phase", "warning", "duration", "turns"]) {
    row[name] = node.querySelector(".task-" + name);
  }
  row.badge = node.querySelector(".badge");
  row.review = node.querySelector(".task-review");
  row.pr = node.querySelector(".task-pr");
  row.binding = node.querySelector(".task-binding");
  row.button.addEventListener("click", () => openDetail(id, row.button));
  rows.set(id, row);
  return row;
}

function updateRow(row, task) {
  if (row.revision === task.revision) return;
  row.revision = task.revision;
  row.title.textContent = row.title.title = task.title;
  row.path.textContent = row.path.title = task.workdir;
  row.id.textContent = task.task_id;
  row.phase.textContent = row.phase.title = task.current_tool || task.error_message ||
    (task.phase === "thinking" ? "思考中" : task.status === "queued" ? "等待启动" : "–");
  row.warning.hidden = !task.concurrent_workdir_warning;
  row.turns.textContent = task.turns;
  row.turns.setAttribute("aria-label", task.turns + " 轮");
  updateBadge(row.badge, task);
  row.review.hidden = !task.isolated;
  row.binding.textContent = [task.node_id, task.branch].filter(Boolean).join(" · ");
  updatePRBadge(row.pr, task);
}

function matching(task, search) {
  if (filter === "active" && !active(task)) return false;
  if (filter === "idle" && task.status !== "idle") return false;
  if (filter === "problem" && !problem(task)) return false;
  return !search || [task.title, task.workdir, task.task_id].some((field) => field.toLowerCase().includes(search));
}

function renderTasks() {
  const search = query.value.trim().toLowerCase();
  const ids = new Set(tasks.map((task) => task.task_id));
  for (const [id, row] of rows) {
    if (ids.has(id)) continue;
    row.node.remove();
    rows.delete(id);
  }
  if (selected && !ids.has(selected)) {
    closeDetail();
    return;
  }
  let running = 0;
  let idle = 0;
  let issues = 0;
  let visible = 0;
  let next = list.firstElementChild;
  for (const task of tasks) {
    const row = rows.get(task.task_id) || createRow(task.task_id);
    // Existing nodes stay mounted so SSE updates preserve keyboard focus.
    if (row.node !== next) list.insertBefore(row.node, next);
    next = row.node.nextElementSibling;
    row.node.hidden = !matching(task, search);
    if (!row.node.hidden) visible++;
    if (task.status === "running") running++;
    if (task.status === "idle") idle++;
    if (problem(task)) issues++;
    updateRow(row, task);
    row.button.setAttribute("aria-pressed", String(task.task_id === selected));
  }
  if (loaded) {
    byID("running").textContent = running;
    byID("idle").textContent = idle;
    byID("problem").textContent = issues;
    byID("total").textContent = tasks.length;
    byID("queue-count").textContent = visible === tasks.length ? tasks.length : visible + " / " + tasks.length;
  }
  byID("clear-query").hidden = !query.value;
  byID("empty").hidden = visible > 0;
  byID("empty-title").textContent = loaded
    ? (tasks.length ? "没有符合条件的任务" : "暂无任务")
    : (connected ? "正在加载任务" : byID("connection").classList.contains("offline") ? "等待网关重新连接" : "正在连接网关");
  updateTimers();
}

function openDetail(id, button) {
  const task = tasks.find((item) => item.task_id === id);
  if (!task || selected === id) return;
  pending?.abort();
  pending = undefined;
  selected = id;
  selectionButton = button;
  revision = lastSequence = retryAt = 0;
  setCopyFeedback("");
  byID("event-count").textContent = "";
  byID("empty-event").textContent = "正在读取事件…";
  byID("empty-event").hidden = false;
  events.replaceChildren();
  byID("review").open = false;
  byID("review-contract").hidden = true;
  byID("review-gate").hidden = true;
  detail.hidden = false;
  byID("detail-empty").hidden = true;
  byID("close-detail").hidden = false;
  dashboard.classList.add("detail-open");
  showMetadata(task);
  renderTasks();
  if (singleColumn.matches) {
    window.scrollTo(0, 0);
    byID("detail-title").focus({ preventScroll: true });
  }
  loadDetail();
}

function closeDetail() {
  pending?.abort();
  pending = undefined;
  selected = "";
  sessionID = "";
  detail.hidden = true;
  byID("detail-empty").hidden = false;
  byID("close-detail").hidden = true;
  dashboard.classList.remove("detail-open");
  renderTasks();
  if (selectionButton && selectionButton.isConnected && !selectionButton.closest("[hidden]")) {
    selectionButton.focus();
  } else {
    query.focus();
  }
  selectionButton = null;
}

function showMetadata(task) {
  updateBadge(byID("detail-badge"), task);
  byID("detail-title").textContent = task.title;
  byID("detail-path").textContent = task.workdir;
  byID("detail-id").textContent = task.task_id;
  byID("detail-turns").textContent = task.turns;
  byID("detail-warning").hidden = !task.concurrent_workdir_warning;
  const newSession = task.session_id || "";
  if (newSession !== sessionID) setCopyFeedback("");
  sessionID = newSession;
  byID("session").textContent = sessionID || "尚未获取";
  copy.disabled = !sessionID;
  byID("review").hidden = !task.isolated;
  updatePRBadge(byID("review-status"), task);
  byID("review-path").textContent = task.worktree_path || "";
  byID("review-branch").textContent = task.branch && task.base_branch ? task.branch + " → " + task.base_branch : "";
  byID("review-node-row").hidden = !task.node_id;
  byID("review-node").textContent = task.node_id || "";
}

function updatePRBadge(badge, task) {
  badge.dataset.state = task.pr_status || "";
  badge.textContent = prLabels[task.pr_status] || "";
  badge.hidden = !task.pr_status;
}

function labelValue(list, label, values) {
  if (!values.length) return;
  const term = document.createElement("dt");
  term.textContent = label;
  list.append(term);
  for (const value of values) {
    const desc = document.createElement("dd");
    desc.textContent = value;
    list.append(desc);
  }
}

function contractFlow(node) {
  const flow = document.createElement("dl");
  flow.className = "topology-flow";
  labelValue(flow, "输入", (node.inputs || []).map((edge) => edge.from + " → " + edge.schema + " · " + edge.description));
  labelValue(flow, "转换", node.transform ? [node.transform.summary, ...(node.transform.constraints || [])] : []);
  labelValue(flow, "输出", (node.outputs || []).map((edge) => edge.schema + " → " + edge.to + " · " + edge.description));
  return flow;
}

function renderReview(data) {
  const contract = byID("review-contract");
  const gate = byID("review-gate");
  contract.hidden = !data.contract;
  if (data.contract) contract.replaceChildren(contractFlow(data.contract.node));
  gate.hidden = !data.gate_report && !data.conflict;
  if (gate.hidden) return;
  const heading = document.createElement("strong");
  const report = data.gate_report;
  heading.textContent = report?.passed ? "防漂移门禁通过" : "防漂移检查";
  const list = document.createElement("ul");
  const messages = [
    ...(report?.out_of_bounds_files || []).map((file) => "越界文件 · " + file),
    ...(report?.topology_errors || []), ...(report?.anchor_errors || []),
    ...(report?.signature_drift_detected ? [report.contract_unchanged_confirmed ? "签名漂移已确认" : "检测到签名漂移"] : []),
    ...(report?.signature_lines || []), ...(data.conflict?.conflicting_files || []).map((file) => "冲突文件 · " + file),
  ];
  for (const message of messages) {
    const item = document.createElement("li");
    item.textContent = message;
    list.append(item);
  }
  gate.replaceChildren(heading, list);
}

function eventNode(item) {
  const row = document.createElement("li");
  row.classList.add("event");
  if (item.failed || item.kind === "error") row.classList.add("error");
  else if (item.kind.startsWith("tool_")) row.classList.add("tool");
  else if (item.kind === "result") row.classList.add("result");
  else if (item.kind === "thinking" || item.kind === "text") row.classList.add("event-" + item.kind);
  row.dataset.sequence = item.sequence;

  const heading = document.createElement("div");
  heading.className = "event-heading";
  const time = document.createElement("time");
  time.dateTime = item.time;
  time.textContent = clock.format(new Date(item.time));
  const label = document.createElement("strong");
  label.textContent = (eventLabels[item.kind] || item.kind) + " · 第 " + item.round + " 轮";
  heading.append(label, time);
  const text = document.createElement("pre");
  const canTranslate = item.kind === "status" || item.kind === "session" || item.kind === "turn";
  text.textContent = (canTranslate && statusMessages[item.summary]) || item.summary;
  row.append(heading, text);
  return row;
}

async function loadDetail() {
  const id = selected;
  const current = tasks.find((item) => item.task_id === id);
  if (!current || pending || current.revision <= revision || Date.now() < retryAt) return;

  const request = new AbortController();
  pending = request;
  try {
    const response = await fetch("/api/tasks/" + encodeURIComponent(id), { cache: "no-store", signal: request.signal });
    if (!response.ok) throw new Error("Unable to load events");
    const data = await response.json();
    if (pending !== request) return;

    showMetadata(data.task);
    renderReview(data);
    const follow = log.scrollHeight - log.scrollTop - log.clientHeight < 44;
    const first = data.events[0]?.sequence;
    while (events.firstElementChild && Number(events.firstElementChild.dataset.sequence) < first) {
      events.firstElementChild.remove();
    }
    const additions = document.createDocumentFragment();
    for (const item of data.events) {
      if (item.sequence <= lastSequence) continue;
      additions.append(eventNode(item));
      lastSequence = item.sequence;
    }
    events.append(additions);
    revision = data.task.revision;
    byID("event-count").textContent = data.events.length + " 条";
    byID("empty-event").textContent = "暂无事件";
    byID("empty-event").hidden = data.events.length > 0;
    if (follow) log.scrollTop = log.scrollHeight;
  } catch {
    if (pending === request) {
      byID("event-count").textContent = "事件加载失败";
      byID("empty-event").textContent = "等待重试…";
      retryAt = Date.now() + 3000;
    }
  } finally {
    if (pending === request) {
      pending = undefined;
      if (tasks.some((task) => task.task_id === id && task.revision > revision) && Date.now() >= retryAt) loadDetail();
    }
  }
}

function setCopyFeedback(label) {
  copy.toggleAttribute("data-copied", label === "已复制会话 ID");
  copy.querySelector("use").setAttribute("href", copy.hasAttribute("data-copied") ? "#check" : "#copy-icon");
  copy.title = label || "复制会话 ID";
  byID("copy-status").textContent = label;
}

function connection(state, label) {
  connected = state === "online";
  const node = byID("connection");
  node.className = "connection " + state;
  node.lastElementChild.textContent = label;
  if (!loaded) renderTasks();
}

for (const button of filterButtons) {
  button.addEventListener("click", () => {
    filter = button.dataset.filter;
    for (const item of filterButtons) item.setAttribute("aria-pressed", String(item === button));
    renderTasks();
  });
}
query.addEventListener("input", renderTasks);
byID("clear-query").addEventListener("click", () => {
  query.value = "";
  renderTasks();
  query.focus();
});
byID("close-detail").addEventListener("click", closeDetail);
document.addEventListener("keydown", (event) => {
  if (event.key === "Escape" && selected && event.target !== query) closeDetail();
});
copy.addEventListener("click", async () => {
  const id = selected;
  const value = sessionID;
  let label;
  try {
    await navigator.clipboard.writeText(value);
    label = "已复制会话 ID";
  } catch {
    label = "无法复制会话 ID";
  }
  if (selected === id && sessionID === value) setCopyFeedback(label);
});

const source = new EventSource("/api/events");
source.addEventListener("open", () => connection("online", "实时在线"));
source.addEventListener("error", () => connection("offline", "重新连接中"));
source.addEventListener("tasks", (event) => {
  tasks = JSON.parse(event.data);
  loaded = true;
  observedAt = performance.now();
  renderTasks();
  loadDetail();
  updateTopologyOccupancy();
});
setInterval(() => { updateTimers(); loadDetail(); }, 1000);

const pageButtons = [...document.querySelectorAll("[data-page]")];
const topologyPath = byID("topology-path");
const topologyTree = byID("topology-tree");
const topologyStatus = byID("topology-status");
let topologyRoot = "";
let topologyRequest;

for (const button of pageButtons) {
  button.addEventListener("click", () => {
    for (const tab of pageButtons) {
      const chosen = tab === button;
      if (chosen) tab.setAttribute("aria-current", "page");
      else tab.removeAttribute("aria-current");
      byID(tab.dataset.page).hidden = !chosen;
    }
    if (button.dataset.page !== "topology-page") return;
    const repos = [...new Set(tasks.map((task) => task.repo_root || task.workdir))];
    byID("topology-repos").replaceChildren(...repos.map((repo) => {
      const option = document.createElement("option");
      option.value = repo;
      return option;
    }));
    if (!topologyPath.value && repos.length) {
      topologyPath.value = repos[0];
      loadTopology();
    }
  });
}

async function fetchTopology(dir, id, signal) {
  const query = new URLSearchParams({ workdir: dir, depth: "2" });
  if (id) query.set("node_id", id);
  const response = await fetch("/api/topology?" + query, { signal });
  const data = await response.json();
  if (!response.ok || !data.valid) throw new Error(data.error || data.validation_errors?.join(" · ") || "无法读取拓扑");
  return data;
}

function topologyNode(node) {
  const element = document.createElement("details");
  element.className = "topology-node";
  const header = document.createElement("summary");
  const name = document.createElement("strong");
  name.textContent = node.name;
  const id = document.createElement("span");
  id.className = "topology-node-id mono";
  id.textContent = " · " + node.id + " · " + node.type;
  const occupied = document.createElement("span");
  occupied.className = "topology-node-occupied";
  occupied.dataset.node = node.id;
  occupied.textContent = " · 执行中";
  occupied.hidden = !node.occupied;
  header.append(name, id, occupied);

  const desc = document.createElement("p");
  desc.textContent = node.description;
  const flow = contractFlow(node);
  labelValue(flow, "上游节点", (node.upstream || []).map((peer) => peer.name));
  labelValue(flow, "下游节点", (node.downstream || []).map((peer) => peer.name));
  element.append(header, desc, flow);
  if (node.has_children) {
    const children = document.createElement("div");
    children.className = "topology-children";
    if (node.children?.length) children.append(...node.children.map(topologyNode));
    else {
      const more = document.createElement("button");
      more.type = "button";
      more.className = "control-button";
      more.textContent = "加载子节点";
      more.addEventListener("click", async () => {
        more.disabled = true;
        try {
          const branch = await fetchTopology(topologyRoot, node.id, topologyRequest.signal);
          children.replaceChildren(...(branch.nodes[0]?.children || []).map(topologyNode));
        } catch {
          more.disabled = false;
          more.textContent = "重试加载子节点";
        }
      });
      children.append(more);
    }
    element.append(children);
  }
  return element;
}

function updateTopologyOccupancy() {
  if (!topologyRoot) return;
  const key = (dir) => /^[a-z]:/i.test(dir) ? dir.replaceAll("\\", "/").toLowerCase() : dir;
  const activeNodes = new Set(tasks.filter((task) => active(task) && task.repo_root &&
    key(task.repo_root) === key(topologyRoot)).map((task) => task.node_id));
  for (const node of topologyTree.querySelectorAll("[data-node]")) node.hidden = !activeNodes.has(node.dataset.node);
}

async function loadTopology() {
  topologyRequest?.abort();
  const request = new AbortController();
  topologyRequest = request;
  topologyRoot = "";
  topologyTree.replaceChildren();
  topologyStatus.textContent = "正在读取拓扑…";
  try {
    const result = await fetchTopology(topologyPath.value.trim(), "", request.signal);
    if (request !== topologyRequest) return;
    topologyRoot = result.repo_root;
    topologyStatus.textContent = result.repo_root;
    for (const root of result.nodes) {
      const element = topologyNode(root);
      element.open = true;
      topologyTree.append(element);
    }
  } catch (error) {
    if (request === topologyRequest) topologyStatus.textContent = error.message;
  }
}

byID("topology-form").addEventListener("submit", (event) => {
  event.preventDefault();
  loadTopology();
});
