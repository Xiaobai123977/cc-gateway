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
  const edgeKey = (edge) => (edge.rolled_up ? "rollup:" : "edge:") + edge.id;
  const legacyEdgeKey = (edge) => JSON.stringify([edge.from, edge.to, edge.label || ""]);
  const edgeLabel = (edge) => edge.label || graph.legend.edge_layers[edge.layer]?.label || edge.layer;
  const peerName = (key) => graph.nodes.get(key)?.name || graph.peers.get(key)?.name || (key === "external" ? "外部" : key);
  const path = id("path");
  const workbench = id("workbench");
  const lineageToggle = id("lineage");
  let graph;
  let navigation = 0;
  let visibleLayers = new Set();
  let projectedEdges = new Map();
  let workdir = "";
  let level = "";
  let selected = null;
  let taskSnapshot;
  let active = new Map();
  let currentRequest;
  let inspectorRequest;
  let searchRequest;
  let searchTimer;
  const { repoKey } = topologyStorage;
  const ui = { id, element, button, repoKey };
  const storage = createTopologyStorage(ui, {
    load, locate, coordinate, mark, renderLevel,
    get workdir() { return workdir; },
    get level() { return level; },
    get selected() { return selected; },
    closeDependencies: () => inspector.closeDependencies(),
  });
  const inspector = createTopologyInspector(ui, {
    edgeLabel, peerName, findEdge, locate, edgeCoordinate, copy: storage.copy,
    get graph() { return graph; },
    get active() { return active; },
    get selected() { return selected; },
    get taskSnapshot() { return taskSnapshot; },
    get workdir() { return workdir; },
    closeBasket: () => storage.showBasket(false),
  });
  const canvas = new TopologyCanvas(id("canvas"), id("zoom"), { select, drill, save: storage.savePositions });

  function buildGraph(data) {
    const model = { nodes: new Map(), peers: new Map(), edges: new Map(), legacy: new Map(),
      diagnostics: new Map(), details: new Map(), levels: new Map(), legend: data.legend };
    rememberLevel(model, "", data);
    return model;
  }

  function rememberLevel(model, key, data) {
    inspector.applyDependencySummary(data);
    model.levels.set(key, data);
    let parent = "";
    for (const ancestor of data.ancestors || []) {
      if (!model.nodes.has(ancestor.id)) model.nodes.set(ancestor.id, { ...ancestor, parent });
      parent = ancestor.id;
    }
    if (data.node) {
      model.nodes.set(data.node.id, { ...data.node, parent });
      model.details.set(data.node.id, data);
    }
    for (const node of data.nodes || []) model.nodes.set(node.id, { ...node, parent: key });
    for (const [id, peer] of Object.entries(data.peer_names || {})) model.peers.set(id, peer);
    const diagnostics = new Map();
    for (const warning of data.diagnostics || []) {
      const key = warning.node_id || warning.target;
      if (!diagnostics.has(key)) diagnostics.set(key, []);
      diagnostics.get(key).push(warning);
    }
    for (const [id, warnings] of diagnostics) model.diagnostics.set(id, warnings);
    const related = [...(data.related_edges || []), ...(data.edges || []).flatMap(edge => edge.underlying_edges || [edge])];
    for (const edge of related) {
      model.edges.set(edgeKey(edge), edge);
      const oldKey = legacyEdgeKey(edge);
      if (!model.legacy.has(oldKey)) model.legacy.set(oldKey, edge);
    }
  }

  async function requestLevel(nodeID, signal) {
    const query = new URLSearchParams({workdir, node_id: nodeID, depth: "1"});
    const response = await fetch("/api/topology?" + query, {signal});
    const data = await response.json();
    if (!response.ok || !data.valid) throw new Error(data.error || data.validation_errors?.join(" · ") || "无法读取当前层级");
    return data;
  }
  function graphAtLevel() {
    const projection = graph.levels.get(level);
    const layer = projection.nodes || [];
    const local = new Set(layer.map((node) => node.id));
    const nodes = layer.map((node) => ({
      key: "node:" + node.id, id: node.id, name: node.name, style: graph.legend.node_kinds?.[node.kind],
      count: node.child_count, warning: node.isolated ? "孤立节点：无任何连线" : "",
      width: 210, height: 64,
    }));
    const boundaries = new Map((projection.boundary_nodes || []).map((node) => [node.id, node]));
    const stubs = new Map();
    const peer = (key, side) => {
      if (local.has(key)) return "node:" + key;
      const boundary = boundaries.get(key);
      if (!stubs.has(key)) {
        const stubKey = "boundary:" + key;
        stubs.set(key, stubKey);
        nodes.push({
          key: stubKey, id: key, name: boundary?.name || peerName(key), side,
          style: graph.legend.node_kinds?.[boundary?.kind], selectable: key !== "external",
          width: 145, height: 36,
        });
      }
      return stubs.get(key);
    };
    const edges = (projection.edges || []).filter((edge) => visibleLayers.has(edge.layer)).map((edge) => ({
      ...edge, key: edgeKey(edge), style: graph.legend.edge_layers[edge.layer],
      caption: edge.rolled_up ? `${edgeLabel(edge)} ×${edge.count}` : edgeLabel(edge),
      source: peer(edge.from, "left"), target: peer(edge.to, "right"),
    }));
    return { nodes, edges };
  }

  function renderLayers() {
    const styles = Object.entries(graph.legend.edge_layers || {});
    id("layers").replaceChildren(...styles.map(([key, style]) => {
      const pill = button(style.label, "topology-layer");
      const swatch = element("i");
      swatch.style.borderTopStyle = style.style;
      if (CSS.supports("color", style.color)) swatch.style.borderTopColor = style.color;
      pill.prepend(swatch);
      pill.setAttribute("aria-pressed", String(visibleLayers.has(key)));
      pill.addEventListener("click", () => {
        const enabled = !visibleLayers.has(key);
        if (enabled) visibleLayers.add(key);
        else visibleLayers.delete(key);
        pill.setAttribute("aria-pressed", String(enabled));
        renderCanvas();
        if (selected?.kind === "edge" && !visibleLayers.has(findEdge(selected)?.layer)) select(null);
        else mark();
      });
      return pill;
    }));
    id("layers").hidden = styles.length === 0;
  }

  function renderCanvas() {
    const { nodes, edges } = graphAtLevel();
    canvas.render(nodes, edges, storage.readLayout());
  }

  async function load(dir, fromChip = false) {
    if (!dir.trim()) return;
    currentRequest?.abort();
    searchRequest?.abort();
    inspectorRequest?.abort();
    inspector.showDependencies(false);
    clearTimeout(searchTimer);
    id("search").value = "";
    id("search-results").hidden = true;
    const request = new AbortController();
    currentRequest = request;
    path.value = dir;
    status("正在读取拓扑…");
    try {
      const query = new URLSearchParams({ workdir: dir, depth: "1" });
      const response = await fetch("/api/topology?" + query, { signal: request.signal });
      const data = await response.json();
      if (request !== currentRequest) return;
      if (!response.ok || !data.valid) throw new Error(data.error || data.validation_errors?.join(" · ") || "无法读取拓扑");
      const sameRepo = repoKey(workdir) === repoKey(data.repo_root);
      const priorLevel = level;
      inspector.resetDependencyPanel();
      graph = buildGraph(data);
      visibleLayers = new Set(Object.entries(graph.legend.edge_layers || {})
        .filter(([, style]) => style.default_visible !== false).map(([key]) => key));
      renderLayers();
      workdir = data.repo_root;
      path.value = workdir;
      storage.loadNotes();
      workbench.hidden = false;
      storage.showBasket(false);
      updateTasks(taskSnapshot);
      await renderLevel("");
      if (request !== currentRequest) return;
      status("");
      storage.rememberRepo(workdir, data.nodes?.length === 1 ? data.nodes[0].name : "");
      if (sameRepo && priorLevel) await renderLevel(priorLevel);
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

  async function renderLevel(next, selection = null, reveal = false) {
    const request = ++navigation;
    const model = graph;
    if (!model.levels.has(next)) {
      try {
        const data = await requestLevel(next);
        if (graph !== model || request !== navigation) return false;
        rememberLevel(model, next, data);
      } catch (error) {
        if (graph === model && request === navigation) status(error.message, true);
        return false;
      }
    }
    level = next;
    projectedEdges = new Map((model.levels.get(level).edges || []).map((edge) => [edgeKey(edge), edge]));
    if (selection?.kind === "edge") {
      const source = findEdge(selection);
      const directKey = source && edgeKey(source);
      const representative = projectedEdges.get(selection.key) || projectedEdges.get(directKey) ||
        [...projectedEdges.values()].find((edge) => edge.underlying_edges?.some((underlying) => edgeKey(underlying) === directKey));
      if (reveal && representative && !visibleLayers.has(representative.layer)) {
        visibleLayers.add(representative.layer);
        renderLayers();
      }
      selection = representative ? { kind: "edge", key: edgeKey(representative) } : null;
    }
    const data = model.levels.get(level);
    const crumbs = [["", workdir], ...(data.ancestors || []).map(node => [node.id,node.name])];
    if (data.node) crumbs.push([data.node.id,data.node.name]);
    id("crumbs").replaceChildren(...crumbs.flatMap(([key, name], i) => {
      const item = i === crumbs.length - 1 ? element("span", name, "current-crumb") : button(name, "crumb-button");
      item.title = name;
      if (i === 0) item.classList.add("mono");
      if (i === crumbs.length - 1) item.setAttribute("aria-current", "location");
      else item.addEventListener("click", () => renderLevel(key));
      return i ? [element("span", "/", "crumb-divider"), item] : [item];
    }));
    renderCanvas();
    select(selection?.kind, selection?.key);
    storage.renderBasket();
    return true;
  }

  function drill(key) {
    const node = graph.nodes.get(key);
    if (node?.has_children || node?.child_count > 0) renderLevel(key);
  }

  function select(kind, key) {
    inspectorRequest?.abort();
    selected = kind ? { kind, key } : null;
    storage.showBasket(false);
    inspector.closeDependencies();
    id("annotation").value = "";
    if (kind === "node" && !graph.details.has(key)) {
      const request = new AbortController();
      const model = graph;
      inspectorRequest = request;
      id("inspector-empty").hidden = false;
      id("inspector-detail").hidden = true;
      requestLevel(key, request.signal).then(data => {
        if (request.signal.aborted || graph !== model) return;
        rememberLevel(model, key, data);
        inspector.renderInspector();
      }).catch(error => { if (!request.signal.aborted && graph === model) status(error.message,true); });
    } else inspector.renderInspector();
    mark();
  }

  function mark() {
    const counts = new Map();
    for (const note of storage.notes) {
      const target = note.kind === "edge" && findEdge(note);
      const key = note.kind + ":" + (target ? edgeKey(target) : note.key);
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
        if (!["queued", "running"].includes(task.status) || repoKey(task.repo_root || "") !== repoKey(workdir)) continue;
        for (const nodeId of (task.node_ids?.length ? task.node_ids : task.node_id ? [task.node_id] : [])) {
          if (!active.has(nodeId)) active.set(nodeId, []);
          active.get(nodeId).push(task);
        }
      }
    } else {
      for (const node of graph.nodes.values()) if (node.occupied) active.set(node.id, []);
    }
    mark();
    if (selected) inspector.renderActiveTasks();
  }

  function findEdge(target) {
    return projectedEdges.get(target.key) || graph.edges.get(target.key) || graph.legacy.get(target.key);
  }

  function coordinate(target) {
    if (target.kind === "node") {
      const name = graph.nodes.get(target.key)?.name;
      return name && `[cc-node: ${workdir} #${target.key} | ${name.replace(/\s+/g, " ")}]`;
    }
    const projection = graph.levels.get(target.level);
    const edge = findEdge(target) || projection?.edges.find((candidate) => edgeKey(candidate) === target.key);
    return edge && edgeCoordinate(edge);
  }

  function edgeCoordinate(edge) {
    const label = edge.rolled_up ? `${edgeLabel(edge)} ×${edge.count}` : edgeLabel(edge);
    const identity = edge.rolled_up
      ? "rollup=" + encodeURIComponent(edge.id.slice("rollup:".length))
      : "id=" + encodeURIComponent(edge.id);
    return `[cc-edge: ${workdir} | ${edge.from} -> ${edge.to} | ${label.replace(/\s+/g, " ")} | ${identity}]`;
  }

  async function locate(note) {
    let next = note.level ?? "";
    if (note.kind === "node") {
      if (!graph.details.has(note.key) && !graph.nodes.get(note.key)?.child_count && !graph.levels.get(next)?.nodes.some(node => node.id === note.key)) {
        const model = graph;
        const request = ++navigation;
        try {
          const data = await requestLevel(note.key);
          if (graph !== model || request !== navigation) return;
          rememberLevel(model, note.key, data);
        } catch {
          if (graph === model && request === navigation) storage.notify("当前拓扑中找不到该节点");
          return;
        }
      }
      const node = graph.nodes.get(note.key);
      if (!node) return storage.notify("当前拓扑中找不到该节点");
      next = node.parent;
    } else if (!note.key.startsWith("rollup:") && findEdge(note)) {
      const edge = findEdge(note);
      if (!edge) return storage.notify("当前拓扑中找不到该连线");
      const levels = [graph.nodes.get(edge.from)?.parent, graph.nodes.get(edge.to)?.parent];
      if (!levels.includes(next)) next = levels.find((value) => value !== undefined) ?? "";
    }
    if (await renderLevel(next, note, true)) {
      if (!selected) return storage.notify("当前拓扑中找不到该连线");
      requestAnimationFrame(() => { if (selected) canvas.centerSelection(selected); });
    }
  }

  async function searchTopology(query) {
    const request = new AbortController();
    searchRequest = request;
    const results = id("search-results");
    try {
      const params = new URLSearchParams({workdir, q: query});
      const response = await fetch("/api/topology/search?" + params, {signal:request.signal});
      const data = await response.json();
      if (request.signal.aborted) return;
      if (!response.ok) throw new Error(data.error || "搜索失败");
      results.replaceChildren(...(data.matches || []).map(match => {
        const row = button(match.node.name, "topology-search-hit");
        row.append(element("small", [match.node.kind, match.source_file, match.anchor?.path,
          ...(match.anchor?.symbols || [])].filter(Boolean).join(" · ")));
        row.addEventListener("click", async () => {
          results.hidden = true;
          const parent = match.ancestors?.at(-1)?.id || "";
          if (await renderLevel(parent, {kind:"node",key:match.node.id}, true)) {
            canvas.centerSelection({kind:"node",key:match.node.id});
          }
        });
        return row;
      }));
      if (!results.childElementCount) results.append(element("p","无匹配结果"));
      results.hidden = false;
    } catch (error) {
      if (!request.signal.aborted) {
        results.replaceChildren(element("p",error.message));
        results.hidden = false;
      }
    }
  }

  id("form").addEventListener("submit", (event) => {
    event.preventDefault();
    load(path.value.trim());
  });
  id("search").addEventListener("input", (event) => {
    clearTimeout(searchTimer);
    searchRequest?.abort();
    id("search-results").hidden = true;
    const query = event.target.value.trim();
    if (query && workdir) searchTimer = setTimeout(() => searchTopology(query), 180);
  });
  id("search").addEventListener("keydown", event => {
    if (event.key === "Escape") {
      clearTimeout(searchTimer);
      searchRequest?.abort();
      id("search-results").hidden = true;
    }
  });
  id("fit").addEventListener("click", () => canvas.fit());
  lineageToggle.addEventListener("change", mark);

  return { open: storage.renderRepos, updateTasks };
})();
