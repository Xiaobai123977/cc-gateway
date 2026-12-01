"use strict";

const topologyPage = (() => {
  const id = (name) => document.getElementById("topology-" + name);
  const element = (tag, text, className) => {
    const node = document.createElement(tag);
    if (text !== undefined) node.textContent = text;
    if (className) node.className = className;
    return node;
  };
  const button = (text, className = "control-button") => {
    const item = element("button", text, className);
    item.type = "button";
    return item;
  };
  const windowsPath = (path) => /^[a-z]:|^\\\\/i.test(path);
  const repoKey = (path) => windowsPath(path) ? path.replaceAll("\\", "/").toLowerCase() : path;
  const edgeKey = (from, to, schema, kind) => JSON.stringify(kind === "wiring" ? [from, to, schema, kind] : [from, to, schema]);
  const noteKey = ({ kind, key }) => kind + ":" + key;
  const storageKey = (type, ...parts) => "cc-gateway.topology." + type + "." + JSON.stringify(parts);
  const path = id("path");
  const workbench = id("workbench");
  const basket = id("basket");
  const basketToggle = id("basket-toggle");
  const feedback = id("feedback");
  const lineageToggle = id("lineage");
  const wiringToggle = id("wiring");
  const labelForStatus = { queued: "排队", running: "运行中" };
  const lintGroups = [
    ["数据流", ["hierarchy-edge-missing", "hierarchy-edge-phantom", "edge-asymmetry", "dead-end-process"]],
    ["锚点与验收", ["noisy-anchor", "missing-local-verify"]],
    ["文案", ["historical-drift-copy", "non_as_is_history", "implementation_trivia"]],
  ];
  let graph;
  let workdir = "";
  let level = "";
  let selected = null;
  let notes = [];
  let taskSnapshot;
  let active = new Map();
  let currentRequest;
  let reposRequest = 0;
  let feedbackTimer;
  const canvas = new TopologyCanvas(id("canvas"), id("zoom"), { select, drill, save: savePositions });

  function buildGraph(roots, lintWarnings = []) {
    const nodes = new Map();
    const edges = new Map();
    const incident = new Map();
    const writers = new Map();
    const index = (items, parent) => {
      for (const node of items) {
        nodes.set(node.id, { ...node, parent, children: node.children || [], warnings: [], lintWarnings: [] });
        index(node.children || [], node.id);
      }
    };
    index(roots, "");
    for (const warning of lintWarnings) {
      for (const key of new Set([warning.node_id, warning.edge?.from, warning.edge?.to, warning.derived_from?.from, warning.derived_from?.to])) {
        nodes.get(key)?.lintWarnings.push(warning);
      }
    }
    const addFlow = (from, to, flow) => {
      const kind = flow.kind || "data";
      const key = edgeKey(from, to, flow.schema, kind);
      if (!edges.has(key)) {
        edges.set(key, { key, from, to, schema: flow.schema, kind, descriptions: new Set() });
        for (const endpoint of new Set([from, to])) {
          if (!incident.has(endpoint)) incident.set(endpoint, []);
          incident.get(endpoint).push(key);
        }
      }
      edges.get(key).descriptions.add(flow.description);
    };
    for (const node of nodes.values()) {
      for (const flow of node.inputs || []) addFlow(flow.from, node.id, flow);
      for (const flow of node.outputs || []) {
        addFlow(node.id, flow.to, flow);
        if (flow.kind !== "wiring" && node.type === "process" && nodes.get(flow.to)?.type === "store") {
          if (!writers.has(flow.to)) writers.set(flow.to, new Set());
          writers.get(flow.to).add(node.id);
        }
      }
    }
    for (const node of nodes.values()) {
      if (writers.get(node.id)?.size >= 2) node.warnings.push("多模块并发写入同一共享状态，注意锁与数据一致性");
      if (node.type === "process" && !node.children.length && new Set((node.code_anchors || []).map((anchor) => anchor.path)).size > 5) {
        node.warnings.push("绑定文件过多，职责可能过重，建议考虑下钻拆分");
      }
      if (!node.inputs?.length && !node.outputs?.length) node.warnings.push("无数据流入流出，可能为废弃模块或拓扑遗漏连线");
    }
    return { roots, nodes, edges, incident };
  }

  function graphAtLevel() {
    const layer = level ? graph.nodes.get(level).children : graph.roots;
    const local = new Set(layer.map((node) => node.id));
    const nodes = layer.map((node) => ({
      key: node.id, id: node.id, name: node.name, type: node.type, count: node.children?.length || 0,
      warning: graph.nodes.get(node.id).warnings.join("；"), verify: Boolean(node.verify?.steps?.length), width: 210, height: 64,
    }));
    const known = new Set(local);
    const peer = (key, side) => {
      if (local.has(key)) return key;
      const boundary = side + ":" + key;
      if (!known.has(boundary)) {
        const name = key === "external" ? (side === "left" ? "外部输入" : "外部输出") : graph.nodes.get(key)?.name || key;
        nodes.push({ key: boundary, id: key, name, side, type: "boundary", width: 120, height: 34 });
        known.add(boundary);
      }
      return boundary;
    };
    const keys = new Set(layer.flatMap((node) => graph.incident.get(node.id) || []));
    const edges = [...keys].map((key) => graph.edges.get(key)).filter((flow) => wiringToggle.checked || flow.kind !== "wiring").map((flow) => {
      return { ...flow, source: peer(flow.from, "left"), target: peer(flow.to, "right") };
    });
    return { nodes, edges };
  }

  async function refreshRepos() {
    const request = ++reposRequest;
    const container = id("repos");
    try {
      const response = await fetch("/api/topology/repos");
      if (!response.ok) throw new Error("无法读取最近仓库");
      const list = await response.json();
      if (request !== reposRequest) return;
      container.replaceChildren(...list.map((repo) => {
        const chip = element("div", undefined, "repo-chip");
        const open = button(repo.name, "repo-open");
        open.title = repo.workdir;
        open.addEventListener("click", () => load(repo.workdir, true));
        const remove = button("×", "repo-remove");
        remove.setAttribute("aria-label", "移除 " + repo.name);
        remove.title = "从最近仓库移除";
        remove.addEventListener("click", async () => {
          remove.disabled = true;
          try {
            const query = new URLSearchParams({ workdir: repo.workdir });
            const deleted = await fetch("/api/topology/repos?" + query, { method: "DELETE" });
            if (!deleted.ok) throw new Error("无法移除最近仓库");
            await refreshRepos();
          } catch (error) {
            status(error.message, true);
          } finally {
            remove.disabled = false;
          }
        });
        chip.append(open, remove);
        return chip;
      }));
      container.hidden = list.length === 0;
    } catch {
      if (request === reposRequest && id("status").hidden) status("无法读取最近仓库", true);
    }
  }

  async function load(dir, fromChip = false) {
    if (!dir.trim()) return;
    currentRequest?.abort();
    const request = new AbortController();
    currentRequest = request;
    path.value = dir;
    status("正在读取拓扑…");
    try {
      const query = new URLSearchParams({ workdir: dir, full: "1" });
      const response = await fetch("/api/topology?" + query, { signal: request.signal });
      const data = await response.json();
      if (request !== currentRequest) return;
      if (!response.ok || !data.valid) throw new Error(data.error || data.validation_errors?.join(" · ") || "无法读取拓扑");
      const sameRepo = repoKey(workdir) === repoKey(data.repo_root);
      graph = buildGraph(data.nodes, data.lint_warnings);
      workdir = data.repo_root;
      path.value = workdir;
      notes = readStorage(storageKey("notes", repoKey(workdir)), []);
      if (!Array.isArray(notes)) notes = [];
      const previousEdgeKeys = new Map();
      for (const edge of graph.edges.values()) {
        if (edge.kind !== "wiring") continue;
        const previous = edgeKey(edge.from, edge.to, edge.schema);
        if (!graph.edges.has(previous)) previousEdgeKeys.set(previous, edge.key);
      }
      notes = notes.map((note) => note.kind === "edge" && previousEdgeKeys.has(note.key) ?
        { ...note, key: previousEdgeKeys.get(note.key) } : note);
      workbench.hidden = false;
      showBasket(false);
      updateTasks(taskSnapshot);
      renderLevel(sameRepo && graph.nodes.get(level)?.children.length ? level : "");
      status(response.headers.get("X-CC-Recent-Repos") ? "已加载拓扑，最近仓库保存失败" : "");
      await refreshRepos();
    } catch (error) {
      if (request !== currentRequest) return;
      const hint = fromChip ? "。若仓库已移动或删除，可点标签旁的 × 移除记录。" : "";
      status("无法加载拓扑 · " + error.message + hint, true);
      if (workdir) path.value = workdir;
    }
  }

  function status(message, error = false) {
    const line = id("status");
    line.textContent = message;
    line.hidden = !message;
    line.classList.toggle("is-error", error);
  }

  function readStorage(key, fallback) {
    try {
      return JSON.parse(localStorage.getItem(key)) ?? fallback;
    } catch {
      return fallback;
    }
  }

  function writeStorage(key, value) {
    try {
      if (value === null) localStorage.removeItem(key);
      else localStorage.setItem(key, JSON.stringify(value));
      return true;
    } catch {
      notify("无法保存到浏览器存储");
      return false;
    }
  }

  function savePositions(positions) {
    writeStorage(storageKey("layout", repoKey(workdir), level), positions);
  }

  function renderLevel(next, selection = null) {
    level = next;
    const crumbs = [];
    for (let node = graph.nodes.get(level); node; node = graph.nodes.get(node.parent)) crumbs.unshift([node.id, node.name]);
    crumbs.unshift(["", workdir]);
    id("crumbs").replaceChildren(...crumbs.flatMap(([key, name], i) => {
      const item = i === crumbs.length - 1 ? element("span", name, "current-crumb") : button(name, "crumb-button");
      item.title = name;
      if (i === 0) item.classList.add("mono");
      if (i === crumbs.length - 1) item.setAttribute("aria-current", "location");
      else item.addEventListener("click", () => renderLevel(key));
      return i ? [element("span", "/", "crumb-divider"), item] : [item];
    }));
    const { nodes, edges } = graphAtLevel();
    canvas.render(nodes, edges, readStorage(storageKey("layout", repoKey(workdir), level), {}));
    select(selection?.kind, selection?.key);
    renderBasket();
  }

  function drill(key) {
    if (graph.nodes.get(key)?.children.length) renderLevel(key);
  }

  function select(kind, key) {
    selected = kind ? { kind, key } : null;
    showBasket(false);
    id("annotation").value = "";
    renderInspector();
    mark();
  }

  function mark() {
    const counts = new Map();
    for (const note of notes) {
      const key = noteKey(note);
      counts.set(key, (counts.get(key) || 0) + 1);
    }
    canvas.mark(selected, lineageToggle.checked, counts, active);
  }

  function updateTasks(snapshot) {
    taskSnapshot = snapshot;
    if (!graph) return;
    active = new Map();
    if (snapshot) {
      for (const task of snapshot) {
        if (!task.node_id || !Object.hasOwn(labelForStatus, task.status) || repoKey(task.repo_root || "") !== repoKey(workdir)) continue;
        if (!active.has(task.node_id)) active.set(task.node_id, []);
        active.get(task.node_id).push(task);
      }
    } else {
      for (const node of graph.nodes.values()) if (node.occupied) active.set(node.id, []);
    }
    mark();
    if (selected) renderActiveTasks();
  }

  function contractSection(title, content) {
    if (!content.length) return null;
    const section = element("section", undefined, "topology-contract-section");
    section.append(element("h4", title));
    section.append(...content);
    return section;
  }

  function contractText(text) {
    return element("p", text);
  }

  function flowContract(heading, body) {
    const item = element("div", undefined, "topology-contract-item");
    item.append(element("strong", heading), ...body.map(contractText));
    return item;
  }

  const direction = (edge) => edge.from + " → " + edge.to;
  const flowHeading = (peer, flow) => peer + " · " + flow.schema + (flow.kind === "wiring" ? " · 装配" : "");

  function lintDiagnostics(warnings) {
    const item = (warning) => {
      const heading = warning.code === "hierarchy-edge-missing" ? "建议补边 " + direction(warning.edge) :
        [...new Set([warning.field, warning.edge && direction(warning.edge), warning.excerpt])].filter(Boolean).join(" · ");
      const box = element("div", undefined, "topology-contract-item");
      const label = element("strong", heading, "topology-warning-text");
      label.title = warning.code;
      box.append(label, contractText(warning.message));
      if (warning.derived_from) box.append(contractText("依据 " + direction(warning.derived_from)));
      if (warning.code === "hierarchy-edge-missing") {
        const copyEdge = button("复制补边建议", "control-button topology-copy-diagnostic");
        copyEdge.addEventListener("click", () => {
          const source = graph.nodes.get(warning.edge.from);
          copy(`${coordinate({kind: "node", key: source.id})} 建议补写数据边 ${direction(warning.edge)}。依据 ${direction(warning.derived_from)}。`);
        });
        box.append(copyEdge);
      }
      return box;
    };
    return lintGroups.map(([name, codes]) => contractSection(name + "诊断", warnings.filter((warning) => codes.includes(warning.code)).map(item)));
  }

  function nodeContract(node) {
    const { inputs = [], outputs = [], code_anchors: anchors = [], transform, warnings } = node;
    const tasks = element("div", undefined, "topology-active-tasks");
    tasks.dataset.nodeId = node.id;
    return [
      contractSection("说明", [contractText(node.description)]),
      contractSection("诊断", warnings.map((message) => element("p", message, "topology-warning-text"))),
      ...lintDiagnostics(node.lintWarnings),
      contractSection("输入", inputs.map((flow) => flowContract(flowHeading(flow.from, flow), [flow.description]))),
      contractSection("转换", transform ? [contractText(transform.summary)] : []),
      contractSection("约束", (transform?.constraints || []).map(contractText)),
      contractSection("输出", outputs.map((flow) => flowContract(flowHeading(flow.to, flow), [flow.description]))),
      contractSection("局部验收", (node.verify?.steps || []).map((step) => contractText(step.name))),
      contractSection("代码锚点", anchors.map((anchor) => flowContract(anchor.path, [...(anchor.symbols || []), ...(anchor.note ? [anchor.note] : [])]))),
      tasks,
    ].filter(Boolean);
  }

  function renderInspector() {
    id("inspector-empty").hidden = Boolean(selected);
    id("inspector-detail").hidden = !selected;
    if (!selected) return;
    const isNode = selected.kind === "node";
    const node = isNode ? graph.nodes.get(selected.key) : null;
    const edge = isNode ? null : graph.edges.get(selected.key);
    id("selection-kind").textContent = node ? (node.type === "store" ? "数据存储" : "模块") : (edge.kind === "wiring" ? "启动装配" : "数据流");
    id("selection-name").textContent = node?.name ?? edge.schema;
    id("selection-id").textContent = node?.id ?? (edge.from + " → " + edge.to);
    id("lineage-row").hidden = !isNode;
    let sections;
    if (node) {
      sections = nodeContract(node);
    } else {
      const participants = [edge.from, edge.to].map((nodeId) => {
        const peer = graph.nodes.get(nodeId);
        return peer ? `${peer.name} (${peer.id})` : "外部 (external)";
      });
      const contracts = [...new Set([edge.from, edge.to])].map((nodeId) => graph.nodes.get(nodeId)).filter(Boolean).map((peer) => {
        const details = element("details", undefined, "topology-peer");
        details.append(element("summary", peer.name + " · " + peer.id), ...nodeContract(peer));
        return details;
      });
      sections = [
        contractSection("流向", [contractText(participants.join(" → "))]),
        contractSection("数据契约", [...edge.descriptions].map(contractText)),
        contractSection("两端节点", contracts),
      ].filter(Boolean);
    }
    id("contract").replaceChildren(...sections);
    renderActiveTasks();
  }

  function renderActiveTasks() {
    for (const holder of id("contract").querySelectorAll(".topology-active-tasks")) {
      const tasks = active.get(holder.dataset.nodeId);
      const current = (tasks || []).map((task) => flowContract(task.title, [labelForStatus[task.status] + " · " + task.task_id, ...(task.current_tool ? [task.current_tool] : [])]));
      if (tasks && !tasks.length) current.push(contractText("当前节点有活跃任务"));
      if (!tasks) current.push(contractText("暂无活跃任务"));
      holder.replaceChildren(contractSection("绑定任务", current));
    }
  }

  function coordinate(target) {
    if (target.kind === "node") {
      const name = graph.nodes.get(target.key)?.name;
      return name && `[cc-node: ${workdir} #${target.key} | ${name.replace(/\s+/g, " ")}]`;
    }
    const edge = graph.edges.get(target.key);
    return edge && `[cc-edge: ${workdir} | ${edge.from} -> ${edge.to} | ${edge.schema.replace(/\s+/g, " ")}]`;
  }

  function notify(message) {
    clearTimeout(feedbackTimer);
    feedback.textContent = message;
    feedbackTimer = setTimeout(() => { feedback.textContent = ""; }, 2200);
  }

  async function copy(text) {
    try {
      await navigator.clipboard.writeText(text);
      notify("已复制");
    } catch {
      notify("无法访问剪贴板");
    }
  }

  function updateNotes(next) {
    if (!writeStorage(storageKey("notes", repoKey(workdir)), next)) return false;
    notes = next;
    renderBasket();
    mark();
    return true;
  }

  function showBasket(open) {
    basket.hidden = !open;
    basketToggle.setAttribute("aria-expanded", String(open));
    id("inspector").hidden = open;
  }

  function locate(note) {
    if (note.kind === "node") {
      const node = graph.nodes.get(note.key);
      if (!node) return notify("当前拓扑中找不到该节点");
      renderLevel(node.parent, note);
    } else {
      const edge = graph.edges.get(note.key);
      if (!edge) return notify("当前拓扑中找不到该数据流");
      if (edge.kind === "wiring") wiringToggle.checked = true;
      const levels = [graph.nodes.get(edge.from)?.parent, graph.nodes.get(edge.to)?.parent];
      renderLevel(levels.includes(note.level) ? note.level : levels.find((value) => value !== undefined), note);
    }
    requestAnimationFrame(() => canvas.centerSelection(note));
  }

  function renderBasket() {
    basketToggle.lastElementChild.textContent = `批注篮 (${notes.length})`;
    id("basket-empty").hidden = notes.length > 0;
    id("copy-all").disabled = id("clear-notes").disabled = notes.length === 0;
    id("notes").replaceChildren(...notes.map((note, i) => {
      const row = element("li");
      const open = button(note.text, "topology-note-link");
      const label = element("span", coordinate(note) || note.coordinate, "mono");
      open.append(label);
      open.addEventListener("click", () => locate(note));
      const remove = button("×", "topology-note-remove");
      remove.setAttribute("aria-label", "删除第 " + (i + 1) + " 条批注");
      remove.addEventListener("click", () => updateNotes(notes.filter((_, index) => i !== index)));
      row.append(open, remove);
      return row;
    }));
  }

  id("form").addEventListener("submit", (event) => {
    event.preventDefault();
    load(path.value.trim());
  });
  id("fit").addEventListener("click", () => canvas.fit());
  id("reset").addEventListener("click", () => {
    if (writeStorage(storageKey("layout", repoKey(workdir), level), null)) renderLevel(level, selected);
  });
  lineageToggle.addEventListener("change", mark);
  wiringToggle.addEventListener("change", () => {
    const hideSelection = selected?.kind === "edge" && graph.edges.get(selected.key)?.kind === "wiring" && !wiringToggle.checked;
    renderLevel(level, hideSelection ? null : selected);
  });
  id("copy").addEventListener("click", () => copy(coordinate(selected)));
  basketToggle.addEventListener("click", () => showBasket(basket.hidden));
  id("basket-close").addEventListener("click", () => {
    showBasket(false);
    basketToggle.focus();
  });
  id("copy-all").addEventListener("click", () => {
    copy(notes.map((note, i) => `${i + 1}. ${coordinate(note) || note.coordinate}：${note.text}`).join("\n"));
  });
  id("clear-notes").addEventListener("click", () => {
    if (updateNotes([])) notify("已清空批注篮");
  });
  id("annotation-form").addEventListener("submit", (event) => {
    event.preventDefault();
    const input = id("annotation");
    const text = input.value.trim();
    if (text && selected && updateNotes([...notes, { ...selected, level, text, coordinate: coordinate(selected) }])) {
      input.value = "";
      notify("已加入批注篮");
    }
  });

  return { open: refreshRepos, updateTasks };
})();
