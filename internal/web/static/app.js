"use strict";

const byID = (id) => document.getElementById(id);
const statusLabels = { queued: "Queued", running: "Running", idle: "Idle", aborted: "Aborted", failed: "Failed" };
const eventLabels = {
  session: "会话", status: "状态", turn: "模型轮次", thinking: "思考", text: "输出",
  tool_start: "工具开始", tool_update: "工具参数", tool_end: "工具结束", result: "最终结果", error: "错误",
};
const cards = new Map();
const detail = byID("detail");
const events = byID("events");
const log = byID("event-log");
const copy = byID("copy");
let tasks = [];
let filter = "all";
let selected = "";
let revision = 0;
let lastEvent = 0;
let reading = false;
let sessionID = "";
let observedAt = performance.now();
let detailRetryAt = 0;

byID("endpoint").textContent = window.location.host;

function updateBadge(badge, task) {
  badge.className = "badge " + task.status;
  badge.textContent = statusLabels[task.status] || task.status;
}

function duration(seconds) {
  if (seconds < 60) return seconds + "s";
  if (seconds < 3600) return Math.floor(seconds / 60) + "m " + (seconds % 60) + "s";
  return Math.floor(seconds / 3600) + "h " + Math.floor((seconds % 3600) / 60) + "m";
}

function updateTimers() {
  const drift = Math.floor((performance.now() - observedAt) / 1000);
  for (const task of tasks) {
    const node = cards.get(task.task_id);
    if (!node || node.hidden) continue;
    const seconds = task.elapsed_sec + (task.status === "running" ? drift : 0);
    node.querySelector(".task-timing").textContent = duration(seconds) + " · " + task.turns + " 步";
  }
}

function renderTasks() {
  const counts = { running: 0, idle: 0, problem: 0 };
  const ids = new Set(tasks.map((task) => task.task_id));
  for (const [id, node] of cards) {
    if (!ids.has(id)) {
      node.remove();
      cards.delete(id);
    }
  }
  if (selected && !ids.has(selected)) detail.close();
  let visible = 0;
  for (const task of tasks) {
    if (task.status === "running") counts.running++;
    if (task.status === "idle") counts.idle++;
    if (task.status === "failed" || task.status === "aborted") counts.problem++;
    let node = cards.get(task.task_id);
    if (!node) {
      node = byID("task-template").content.firstElementChild.cloneNode(true);
      node.addEventListener("click", () => openDetail(task.task_id));
      cards.set(task.task_id, node);
      const index = tasks.indexOf(task);
      const next = tasks.slice(index + 1).find((item) => cards.has(item.task_id));
      byID("tasks").insertBefore(node, next ? cards.get(next.task_id) : null);
    }
    node.hidden = filter === "active" ? !["queued", "running"].includes(task.status)
      : filter === "idle" && task.status !== "idle";
    if (!node.hidden) visible++;
    node.querySelector(".task-title").textContent = task.title;
    node.querySelector(".task-path").textContent = task.workdir;
    node.querySelector(".task-id").textContent = task.task_id;
    node.querySelector(".task-warning").hidden = !task.concurrent_workdir_warning;
    node.querySelector(".task-phase").textContent = task.current_tool || task.error_message ||
      (task.phase === "thinking" ? "思考中" : task.status === "queued" ? "等待启动" : "");
    updateBadge(node.querySelector(".badge"), task);
  }
  for (const [name, count] of Object.entries(counts)) byID(name).textContent = count;
  byID("total").textContent = tasks.length;
  byID("empty").hidden = visible > 0;
  byID("empty").textContent = tasks.length ? "没有符合条件的任务" : "暂无任务";
  updateTimers();
}

function openDetail(id) {
  const task = tasks.find((item) => item.task_id === id);
  if (!task) return;
  selected = id;
  revision = lastEvent = detailRetryAt = 0;
  copy.textContent = "复制";
  byID("copy-status").textContent = "";
  byID("event-count").textContent = "";
  events.replaceChildren();
  log.querySelector(".empty-event").hidden = false;
  showMetadata(task);
  detail.showModal();
  loadDetail();
}

function showMetadata(task) {
  updateBadge(byID("detail-badge"), task);
  byID("detail-title").textContent = task.title;
  byID("detail-path").textContent = task.workdir;
  sessionID = task.session_id || "";
  byID("session").textContent = sessionID || "尚未获取";
  copy.disabled = !sessionID;
}

const clock = new Intl.DateTimeFormat(undefined, {
  hour12: false, hour: "2-digit", minute: "2-digit", second: "2-digit",
});

async function loadDetail() {
  const id = selected;
  const current = tasks.find((item) => item.task_id === id);
  if (!id || reading || !current || current.revision <= revision || Date.now() < detailRetryAt) return;
  reading = true;
  try {
    const response = await fetch("/api/tasks/" + encodeURIComponent(id), { cache: "no-store" });
    if (!response.ok) throw new Error("Unable to load events");
    const data = await response.json();
    if (selected !== id || !detail.open) return;
    showMetadata(data.task);
    const follow = log.scrollHeight - log.scrollTop - log.clientHeight < 50;
    const first = data.events[0]?.sequence;
    while (events.firstElementChild && Number(events.firstElementChild.dataset.sequence) < first) {
      events.firstElementChild.remove();
    }
    for (const item of data.events) {
      if (item.sequence <= lastEvent) continue;
      const row = document.createElement("li");
      row.className = "event " + (item.failed ? "error" : item.kind);
      row.dataset.sequence = item.sequence;
      const time = document.createElement("time");
      time.dateTime = item.time;
      time.textContent = clock.format(new Date(item.time));
      const label = document.createElement("strong");
      label.textContent = (eventLabels[item.kind] || item.kind) + " · 轮次 " + item.round;
      const text = document.createElement("pre");
      text.textContent = item.summary;
      row.append(time, label, text);
      events.append(row);
      lastEvent = item.sequence;
    }
    revision = data.task.revision;
    byID("event-count").textContent = data.events.length + " 条";
    log.querySelector(".empty-event").hidden = data.events.length > 0;
    if (follow) log.scrollTop = log.scrollHeight;
  } catch {
    if (selected === id) {
      byID("event-count").textContent = "事件加载失败";
      detailRetryAt = Date.now() + 3000;
    }
  } finally {
    reading = false;
    if (id !== selected || tasks.some((task) => task.task_id === id && task.revision > revision)) {
      loadDetail();
    }
  }
}

detail.addEventListener("close", () => { selected = ""; });
document.querySelectorAll("[data-filter]").forEach((button) => {
  button.addEventListener("click", () => {
    filter = button.dataset.filter;
    for (const item of document.querySelectorAll("[data-filter]")) {
      item.setAttribute("aria-pressed", String(item === button));
    }
    renderTasks();
  });
});
copy.addEventListener("click", async () => {
  try {
    await navigator.clipboard.writeText(sessionID);
    copy.textContent = "已复制";
  } catch {
    copy.textContent = "复制失败";
  }
  byID("copy-status").textContent = copy.textContent;
});

function connection(state, label) {
  const node = byID("connection");
  node.className = "connection " + state;
  node.lastChild.textContent = label;
}

const source = new EventSource("/api/events");
source.addEventListener("open", () => connection("online", "实时在线"));
source.addEventListener("error", () => connection("offline", "重新连接中"));
source.addEventListener("tasks", (event) => {
  tasks = JSON.parse(event.data);
  observedAt = performance.now();
  renderTasks();
  loadDetail();
});
setInterval(() => { updateTimers(); loadDetail(); }, 1000);
