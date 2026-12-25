"use strict";

const byId = (id) => document.getElementById(id);
const overview = byId("overview"), graph = byId("graph"), modules = byId("modules");
const moduleDetail = byId("module-detail"), debtRows = byId("debt-rows"), taskDetail = byId("task-detail");
const tabs = [...document.querySelectorAll('[role="tab"]')];
const filters = [...document.querySelectorAll("[data-quadrant]")];
const active = (task) => ["running", "queued"].includes(task.status);
const states = {
  running: "运行中", queued: "排队中", idle: "已结束", failed: "失败", aborted: "已中断",
  unmerged: "待合入", submitted: "已交差", gate_passed: "通过", gate_failed: "需修复",
  merged: "已合入", conflict: "有冲突", approval_required: "待审批",
  passed: "通过", skipped: "跳过", pending: "待运行", warning: "警告",
};
const debtKinds = {
  unowned_file: "未归属", unreachable_file: "不可达", overlapping_owner: "重复归属",
  missing_anchor_file: "锚点文件缺失", missing_anchor_symbol: "锚点符号缺失", missing_dep_manifest: "依赖清单缺失",
};
let workdir = "", tab = "overview", graphData, selectedModule = "", quadrant = "all";
let offsets = [0], nextOffset = 0, snapshots = [], selectedTask = "", taskRevision = -1;
const boxes = new Map();
const requests = new Map();

function element(tag, text, className) {
  const node = document.createElement(tag);
  if (text != null) node.textContent = text;
  if (className) node.className = className;
  return node;
}

function replaceText(node, text, className = "muted") {
  node.replaceChildren(element("p", text, className));
}

function sectionList(container, title, values) {
  if (!values.length) return;
  const list = element("ul");
  for (const value of values) list.append(element("li", value));
  container.append(element("h3", title), list);
}

async function update(key, path, apply, fail) {
  requests.get(key)?.abort();
  const request = new AbortController();
  requests.set(key, request);
  try {
    const response = await fetch(path, { signal: request.signal });
    const data = await response.json();
    if (!response.ok) throw new Error(data.error || response.statusText);
    if (!request.signal.aborted) apply(data);
  } catch (error) {
    if (!request.signal.aborted) fail(error.message);
  } finally {
    if (requests.get(key) === request) requests.delete(key);
  }
}

function topologyPath(parameters = {}) {
  return "/api/topology?" + new URLSearchParams({ workdir, ...parameters });
}

function showTab(button) {
  tab = button.getAttribute("aria-controls");
  for (const candidate of tabs) {
    const selected = candidate === button;
    candidate.setAttribute("aria-selected", selected);
    candidate.tabIndex = selected ? 0 : -1;
    byId(candidate.getAttribute("aria-controls")).hidden = !selected;
  }
  byId("repository").hidden = tab === "tasks";
  if (tab === "overview") drawEdges();
  if (tab === "debt" && workdir) loadCoverage();
  if (tab === "tasks") renderTasks();
}

tabs.forEach((button, index) => {
  button.addEventListener("click", () => showTab(button));
  button.addEventListener("keydown", (event) => {
    const direction = { ArrowLeft: -1, ArrowRight: 1 }[event.key];
    if (!direction && !["Home", "End"].includes(event.key)) return;
    event.preventDefault();
    const next = tabs[direction ? (index + direction + tabs.length) % tabs.length : event.key === "Home" ? 0 : tabs.length - 1];
    showTab(next);
    next.focus();
  });
});

byId("repository").addEventListener("submit", (event) => {
  event.preventDefault();
  workdir = byId("workdir").value.trim();
  if (!workdir) return;
  const url = new URL(location.href);
  url.searchParams.set("workdir", workdir);
  history.replaceState(null, "", url);
  byId("repo-error").hidden = true;
  offsets = [0];
  selectedModule = "";
  requests.get("module")?.abort();
  requests.get("coverage")?.abort();
  replaceText(moduleDetail, "请选择模块");
  replaceText(debtRows, "正在读取账本");
  byId("pager").hidden = true;
  byId("debt-total").textContent = "";
  for (const filter of filters) filter.lastElementChild.textContent = "";
  byId("graph-scroll").hidden = true;
  byId("graph-empty").hidden = false;
  byId("graph-empty").textContent = "正在读取拓扑";
  byId("graph-count").textContent = "";
  graphData = undefined;
  update("overview", topologyPath(), renderGraph, (message) => {
    byId("graph-empty").textContent = "全景不可用";
    byId("repo-error").textContent = message;
    byId("repo-error").hidden = false;
  });
  if (tab === "debt") loadCoverage();
});

function renderGraph(data) {
  graphData = data;
  boxes.clear();
  modules.replaceChildren();
  const children = new Map();
  const roots = data.nodes.filter((node) => !node.parent_id);
  for (const node of roots) children.set(node.id, []);
  for (const node of data.nodes) children.get(node.parent_id)?.push(node);
  const card = (node) => {
    const button = element("button", null, "module");
    button.setAttribute("aria-pressed", false);
    const counts = [node.owned_files + " 个归属文件"];
    if (node.probes?.length) counts.push(node.probes.length + " 条实测记录");
    button.append(element("strong", node.name), element("span", counts.join(" · "), "muted"));
    button.addEventListener("click", () => selectModule(node));
    boxes.set(node.id, button);
    return button;
  };
  for (const root of roots) {
    const group = element("div", null, "module-group");
    const branch = element("div", null, "module-children");
    for (const child of children.get(root.id)) branch.append(card(child));
    group.append(card(root), branch);
    modules.append(group);
  }
  byId("graph-scroll").hidden = !roots.length;
  byId("graph-empty").hidden = Boolean(roots.length);
  byId("graph-empty").textContent = "没有一二级模块";
  byId("graph-count").textContent = [data.nodes.length + " 个模块", data.edges.length + " 组连线",
    data.probe_count + " 条实测记录"].join(" · ");
  drawEdges();
}

function drawEdges() {
  if (!graphData || overview.hidden || !graph.clientWidth) return;
  const canvas = byId("edges"), bounds = graph.getBoundingClientRect();
  const ratio = Math.min(window.devicePixelRatio || 1, 2, 8192 / Math.max(bounds.width, bounds.height));
  canvas.width = Math.ceil(bounds.width * ratio);
  canvas.height = Math.ceil(bounds.height * ratio);
  const ctx = canvas.getContext("2d");
  ctx.scale(ratio, ratio);
  const center = (id) => {
    const rect = boxes.get(id).getBoundingClientRect();
    return { x: rect.left + rect.width / 2 - bounds.left, top: rect.top - bounds.top, bottom: rect.bottom - bounds.top };
  };
  const arrow = (point, angle) => {
    ctx.moveTo(point.x - 7 * Math.cos(angle - .48), point.y - 7 * Math.sin(angle - .48));
    ctx.lineTo(point.x, point.y);
    ctx.lineTo(point.x - 7 * Math.cos(angle + .48), point.y - 7 * Math.sin(angle + .48));
  };
  for (const edge of graphData.edges) {
    if (!boxes.has(edge.from) || !boxes.has(edge.to)) continue;
    const highlighted = edge.from === selectedModule || edge.to === selectedModule;
    ctx.strokeStyle = highlighted ? "#176652" : "#98aaa1";
    ctx.lineWidth = highlighted ? 2 : 1;
    ctx.setLineDash(edge.layer === "control" ? [4, 3] : []);
    const from = center(edge.from), to = center(edge.to);
    const down = from.top < to.top - 8;
    const across = Math.abs(from.top - to.top) <= 8;
    const start = { x: from.x, y: down ? from.bottom + 2 : from.top - 2 };
    const end = { x: to.x, y: down || across ? to.top - 2 : to.bottom + 2 };
    const bend = across ? Math.min(start.y, end.y) - 25 : (start.y + end.y) / 2;
    ctx.beginPath();
    ctx.moveTo(start.x, start.y);
    ctx.bezierCurveTo(start.x, bend, end.x, bend, end.x, end.y);
    arrow(end, bend < end.y ? Math.PI / 2 : -Math.PI / 2);
    if (edge.direction === "roundtrip") arrow(start, bend < start.y ? Math.PI / 2 : -Math.PI / 2);
    ctx.stroke();
  }
}
new ResizeObserver(drawEdges).observe(graph);

function selectModule(node) {
  boxes.get(selectedModule)?.setAttribute("aria-pressed", false);
  selectedModule = node.id;
  boxes.get(node.id).setAttribute("aria-pressed", true);
  drawEdges();
  replaceText(moduleDetail, "正在读取模块");
  update("module", topologyPath({ mode: "node", node_id: node.id, limit: 50 }), ({ node: detail }) => {
    moduleDetail.replaceChildren(element("h3", node.name), element("p", detail.summary || node.summary || "暂无职责说明"),
      element("p", node.owned_files + " 个归属文件", "detail-line muted"));
    sectionList(moduleDetail, "约束", detail.constraints || []);
    const probes = (node.probes || []).map((probe) =>
      [probe.name, probe.status === "probed" ? "已实测" : "受限", probe.note].join(" · "));
    sectionList(moduleDetail, "实测台账", probes.length ? probes : ["暂无实测记录"]);
    sectionList(moduleDetail, "外部依赖", (detail.dependencies || []).map((dep) => [dep.name, dep.version, dep.note].filter(Boolean).join(" · ")));
    const names = new Map(graphData.nodes.map((item) => [item.id, item.name]));
    sectionList(moduleDetail, "模块连线", graphData.edges.filter((edge) => edge.from === node.id || edge.to === node.id)
      .map((edge) => names.get(edge.from) + (edge.direction === "roundtrip" ? " ↔ " : " → ") + names.get(edge.to) + " · " + edge.layer));
  }, (message) => replaceText(moduleDetail, message, "error"));
}

function loadCoverage() {
  const offset = offsets.at(-1);
  byId("pager").hidden = true;
  replaceText(debtRows, "正在读取账本");
  update("coverage", topologyPath({ mode: "coverage", quadrant: quadrant, offset, limit: 24 }), ({ coverage }) => {
    for (const filter of filters) {
      const key = filter.dataset.quadrant;
      filter.lastElementChild.textContent = key === "all" ? coverage.debt_count : coverage.quadrants[key];
    }
    byId("debt-total").textContent = coverage.debt_count + " 项债务";
    const rows = new Map((coverage.files || []).map((file) => [file.path, []]));
    for (const debt of coverage.gaps) {
      if (!rows.has(debt.path)) rows.set(debt.path, []);
      rows.get(debt.path).push([debtKinds[debt.kind] || debt.kind, debt.message].join(" · "));
    }
    debtRows.replaceChildren();
    for (const [path, reasons] of rows) {
      const row = element("div", null, "debt-row");
      const file = element("code", path);
      const details = element("ul");
      for (const reason of reasons) details.append(element("li", reason));
      row.append(file, reasons.length ? details : element("span", "已归属 · 活跃", "muted"));
      debtRows.append(row);
    }
    if (!rows.size) replaceText(debtRows, "此筛选没有记录", "empty");
    nextOffset = coverage.next_offset || 0;
    byId("pager").hidden = coverage.total === 0;
    byId("previous").disabled = offsets.length < 2;
    byId("next").disabled = !nextOffset;
    byId("page-count").textContent = offset + 1 + "–" + (nextOffset || coverage.total) + " / " + coverage.total;
  }, (message) => replaceText(debtRows, message, "error"));
}
filters.forEach((button) => button.addEventListener("click", () => {
  quadrant = button.dataset.quadrant;
  for (const filter of filters) filter.setAttribute("aria-pressed", filter === button);
  offsets = [0];
  if (workdir) loadCoverage();
}));
byId("previous").addEventListener("click", () => { offsets.pop(); loadCoverage(); });
byId("next").addEventListener("click", () => { offsets.push(nextOffset); loadCoverage(); });

function renderTasks() {
  const list = byId("task-list"), filter = byId("task-filter").value;
  const rows = snapshots.filter((task) => filter === "all" || active(task) === (filter === "active"));
  const buttons = [];
  for (const task of rows) {
    const button = element("button", null, "task-row");
    const status = task.pr_status && !active(task) ? task.pr_status : task.status;
    const badge = element("span", states[status] || status, "state");
    badge.dataset.status = status;
    button.setAttribute("aria-pressed", selectedTask === task.task_id);
    const activity = [task.model, task.thought_level, (task.files_read || 0) + " 个读取文件", (task.touched_modules || []).join("、")];
    button.append(element("strong", task.title || task.task_id), badge, element("small", activity.filter(Boolean).join(" · ")));
    button.addEventListener("click", () => { selectedTask = task.task_id; taskRevision = -1; renderTasks(); });
    buttons.push(button);
  }
  if (buttons.length) list.replaceChildren(...buttons);
  else replaceText(list, "暂无任务", "empty");
  const task = snapshots.find((item) => item.task_id === selectedTask);
  if (task && task.revision !== taskRevision) {
    taskRevision = task.revision;
    update("task", "/api/tasks/" + encodeURIComponent(task.task_id), renderTaskDetail,
      (message) => { taskRevision = -1; replaceText(taskDetail, message, "error"); });
  }
}

function renderTaskDetail(data) {
  const { task, verification, gate_report: report, events } = data;
  const current = verification || report;
  const logs = new Map([...taskDetail.querySelectorAll("details[data-log]")].map((item) => [item.dataset.log, item]));
  taskDetail.replaceChildren(element("h3", task.title || task.task_id),
    element("p", [states[task.status] || task.status, task.model, task.thought_level, task.mode, task.files_read + " 个读取文件", task.current_tool].filter(Boolean).join(" · "), "detail-line"),
    element("p", task.worktree_path || task.workdir, "detail-line muted"));
  sectionList(taskDetail, "改动模块", current?.touched_modules || task.touched_modules || []);
  if (task.error_message || task.final_result) taskDetail.append(element("p", task.error_message || task.final_result, "detail-line"));
  if (current) {
    taskDetail.append(element("h3", "验收"));
    sectionList(taskDetail, "阻断项", [...(current.hard_errors || []),
      ...(current.blocking_debt || []).map((item) => item.path + " · " + item.message)]);
    for (const [index, step] of (current.verify_steps || []).entries()) {
      const label = step.name + " · " + (states[step.status] || step.status);
      if (!current.log_run || ["pending", "skipped"].includes(step.status)) {
        taskDetail.append(element("p", label, "detail-line"));
        continue;
      }
      const url = "/api/tasks/" + encodeURIComponent(task.task_id) + "/verify-log?" + new URLSearchParams({ run: current.log_run, step: index });
      const old = logs.get(url);
      if (old && old.dataset.status === step.status) { taskDetail.append(old); continue; }
      const details = element("details"), log = element("pre", "", "step-log"), link = element("a", "打开完整日志");
      details.dataset.log = url;
      details.dataset.status = step.status;
      link.href = url;
      details.append(element("summary", label), link, log);
      details.addEventListener("toggle", async () => {
        if (!details.open || log.dataset.loaded) return;
        log.dataset.loaded = "true";
        log.textContent = "正在读取日志";
        try {
          const response = await fetch(url);
          if (!response.ok) throw new Error(response.statusText);
          log.textContent = await response.text();
        } catch (error) {
          delete log.dataset.loaded;
          log.textContent = error.message;
        }
      });
      details.open = old?.open || false;
      taskDetail.append(details);
    }
  }
  const eventText = events.filter((event) => event.summary).map((event) => event.summary).join("\n");
  if (eventText) taskDetail.append(element("h3", "近期事件"), element("pre", eventText, "task-events"));
}
byId("task-filter").addEventListener("change", renderTasks);

const stream = new EventSource("/api/events");
const connection = byId("connection");
stream.addEventListener("tasks", (event) => {
  snapshots = JSON.parse(event.data);
  connection.textContent = "实时连接";
  connection.dataset.live = "true";
  if (tab === "tasks") renderTasks();
});
stream.onerror = () => {
  connection.textContent = "正在重连";
  connection.dataset.live = "false";
};
const initialDir = new URL(location.href).searchParams.get("workdir");
if (initialDir) {
  byId("workdir").value = initialDir;
  byId("repository").requestSubmit();
}
