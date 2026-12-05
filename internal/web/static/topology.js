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
  const edgeKey = (edge) => (edge.rolled_up ? "rollup:" : "edge:") + edge.id;
  const legacyEdgeKey = (edge) => JSON.stringify([edge.from, edge.to, edge.label || ""]);
  const edgeLabel = (edge) => edge.label || graph.legend.edge_layers[edge.layer]?.label || edge.layer;
  const peerName = (key) => graph.nodes.get(key)?.name || graph.peers.get(key)?.name || (key === "external" ? "外部" : key);
  const noteKey = ({ kind, key }) => kind + ":" + key;
  const storageKey = (type, ...parts) => "cc-gateway.topology." + type + "." + JSON.stringify(parts);
  const path = id("path");
  const workbench = id("workbench");
  const basket = id("basket");
  const basketToggle = id("basket-toggle");
  const feedback = id("feedback");
  const lineageToggle = id("lineage");
  const labelForStatus = { queued: "排队", running: "运行中" };
  const dependencyKinds = [
    ["runtime", "运行时"],
    ["native_lib", "系统动态库"],
    ["library", "第三方库"],
    ["cli", "外部命令"],
    ["service", "外部服务"],
    ["env", "环境变量"],
  ];
  const dependencyKindLabels = Object.fromEntries(dependencyKinds);
  const probeabilityLabels = {
    local: "可本机实测",
    platform_only: "仅特定平台",
    external_required: "需外部环境",
    mock_only: "仅 Mock",
  };
  const phaseLabels = { build: "构建阶段", dev: "开发阶段", both: "运行时与构建" };
  const dependencyLimit = 50;
  const diagnosticLabels = {
    flow_dead_end: "链路断头",
    unclaimed_sibling_file: "配套文件漏管",
    invalid_probe: "动态探测说明不完整",
    vague_summary: "职责说明不完整",
    isolated_node: "孤立节点",
    unmatched_anchor: "锚点无匹配文件",
    unowned_file: "未归属文件",
    unowned_lines: "未归属代码段",
    coarse_leaf_file: "叶子粒度过粗",
    multiple_topology_files: "存在多份拓扑文件",
    legacy_probe_file: "存在旧版台账文件",
    untracked_dependency: "未登记外部依赖",
    dependency_version_drift: "依赖版本漂移",
    stale_dependency: "已失效依赖声明",
    missing_dependency_manifest: "依赖清单文件缺失",
    multiple_dependencies_files: "存在多份依赖清单",
  };
  const emptyDependencies = () => ({ items: [], total: 0, byKind: {}, offset: 0, loaded: false, loading: false, hasMore: false, error: "" });
  let graph;
  let navigation = 0;
  let visibleLayers = new Set();
  let projectedEdges = new Map();
  let workdir = "";
  let level = "";
  let selected = null;
  let notes = [];
  let taskSnapshot;
  let active = new Map();
  let currentRequest;
  let reposRequest = 0;
  let feedbackTimer;
  let inspectorRequest;
  let searchRequest;
  let searchTimer;
  let dependencies = emptyDependencies();
  let dependencyKind = "";
  let dependencyQuery = "";
  let dependencyCount = null;
  let depsFile = "";
  let depsRequest = 0;
  let depsController;
  let depsTimer;
  const depsPanel = id("dependencies");
  const depsToggle = id("deps-toggle");
  const canvas = new TopologyCanvas(id("canvas"), id("zoom"), { select, drill, save: savePositions });

  function buildGraph(data) {
    const model = { nodes: new Map(), peers: new Map(), edges: new Map(), legacy: new Map(),
      diagnostics: new Map(), details: new Map(), levels: new Map(), legend: data.legend };
    rememberLevel(model, "", data);
    return model;
  }

  function rememberLevel(model, key, data) {
    applyDependencySummary(data);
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
    canvas.render(nodes, edges, readStorage(storageKey("layout", repoKey(workdir), level), {}));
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
    searchRequest?.abort();
    inspectorRequest?.abort();
    showDependencies(false);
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
      resetDependencyPanel();
      graph = buildGraph(data);
      visibleLayers = new Set(Object.entries(graph.legend.edge_layers || {})
        .filter(([, style]) => style.default_visible !== false).map(([key]) => key));
      renderLayers();
      workdir = data.repo_root;
      path.value = workdir;
      notes = readStorage(storageKey("notes", repoKey(workdir)), []);
      if (!Array.isArray(notes)) notes = [];
      workbench.hidden = false;
      showBasket(false);
      updateTasks(taskSnapshot);
      await renderLevel("");
      if (request !== currentRequest) return;
      status(response.headers.get("X-CC-Recent-Repos") ? "已加载拓扑，最近仓库保存失败" : "");
      if (sameRepo && priorLevel) await renderLevel(priorLevel);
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
    renderBasket();
    return true;
  }

  function drill(key) {
    const node = graph.nodes.get(key);
    if (node?.has_children || node?.child_count > 0) renderLevel(key);
  }

  function select(kind, key) {
    inspectorRequest?.abort();
    selected = kind ? { kind, key } : null;
    showBasket(false);
    closeDependencies();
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
        renderInspector();
      }).catch(error => { if (!request.signal.aborted && graph === model) status(error.message,true); });
    } else renderInspector();
    mark();
  }

  function mark() {
    const counts = new Map();
    for (const note of notes) {
      const target = note.kind === "edge" && findEdge(note);
      const key = noteKey(target ? { kind: note.kind, key: edgeKey(target) } : note);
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
        if (!Object.hasOwn(labelForStatus, task.status) || repoKey(task.repo_root || "") !== repoKey(workdir)) continue;
        for (const nodeId of (task.node_ids?.length ? task.node_ids : task.node_id ? [task.node_id] : [])) {
          if (!active.has(nodeId)) active.set(nodeId, []);
          active.get(nodeId).push(task);
        }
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

  function metaSection(meta) {
    return contractSection("自定义属性", Object.entries(meta || {}).map(([key, value]) => {
      const row = element("div", undefined, "topology-contract-item");
      row.append(element("strong", key), element("pre", typeof value === "string" ? value : JSON.stringify(value, null, 2), "topology-meta-value"));
      return row;
    }));
  }

  function flowDetails(edge) {
    return [
      edge.response && "返回 · " + edge.response,
      edge.description,
    ].filter(Boolean);
  }

  function edgeItem(edge) {
    const row = flowContract(edgeLabel(edge), [
      peerName(edge.from) + (edge.direction === "roundtrip" ? " ⇄ " : " → ") + peerName(edge.to),
      ...flowDetails(edge),
    ]);
    const copyButton = button("复制坐标", "topology-inline-copy");
    copyButton.addEventListener("click", () => copy(edgeCoordinate(edge)));
    row.append(copyButton);
    return row;
  }

  function probeSection(probe) {
    const probed = probe?.status === "probed";
    if ((!probed && probe?.status !== "unprobeable") || !probe.note?.trim()) return null;
    const row = element("div", undefined, "topology-probe");
    const status = element("span", probed ? "已实测" : "未实测", "topology-probe-status");
    status.dataset.status = probe.status;
    row.append(status, contractText(probe.note));
    return contractSection("动态探测", [row]);
  }

  function nodeContract(node) {
    const { code_anchors: anchors = [], verify } = node;
    const tasks = element("div", undefined, "topology-active-tasks");
    tasks.dataset.nodeId = node.id;
    const reviews = element("div", undefined, "topology-task-reviews");
    reviews.dataset.nodeId = node.id;
    const detail = graph.details.get(node.id);
    const related = detail?.related_edges || [];
    const inside = detail?.related_inside || {};
    const inbound = [], outbound = [], roundtrip = [], internal = [];
    for (const edge of related) {
      if (edge.direction === "roundtrip") roundtrip.push(edgeItem(edge));
      else if (Object.hasOwn(inside, edge.from) && Object.hasOwn(inside, edge.to)) internal.push(edgeItem(edge));
      else if (Object.hasOwn(inside, edge.to)) inbound.push(edgeItem(edge));
      else outbound.push(edgeItem(edge));
    }
    const diagnostics = diagnosticItems([node.id]);
    return [
      contractSection("说明", [...new Set([node.summary, node.description].filter(Boolean))].map(contractText)),
      dependencySection(detail?.dependencies),
      probeSection(node.probe),
      contractSection("约束", (node.constraints || []).map(contractText)),
      metaSection(node.meta),
      contractSection("入向连线", inbound),
      contractSection("出向连线", outbound),
      contractSection("往返连线", roundtrip),
      contractSection("内部连线", internal),
      contractSection("诊断", diagnostics),
      contractSection("所属文件", node.source_file ? [contractText(node.source_file)] : []),
      contractSection("挂载分片", node.has_children ? (node.shards || []).map(contractText) : []),
      contractSection("代码锚点", anchors.map((anchor) => flowContract(anchor.path, [...(anchor.symbols || []),
        ...(anchor.lines || []).map(([start,end]) => start === end ? `L${start}` : `L${start}-${end}`), ...(anchor.note ? [anchor.note] : [])]))),
      contractSection("验收步骤", (verify?.steps || []).map((step) => flowContract(step.name, [
        step.command || JSON.stringify(step.argv),
        [step.workdir_rel || ".", (step.timeout_sec ?? 60) + " 秒", step.required === false ? "可选" : "必需"].join(" · "),
      ]))),
      tasks,
      reviews,
    ].filter(Boolean);
  }

  function diagnosticItems(keys) {
    return keys.flatMap((key) => graph.diagnostics.get(key) || []).map((warning) => {
      const item = element("div", undefined, "topology-contract-item");
      item.append(element("p", "待处理 · " + (diagnosticLabels[warning.code] || warning.code), "topology-warning-text"));
      item.append(contractText(warning.message));
      if (warning.paths?.length) {
        const paths = element("ul", undefined, "topology-diagnostic-paths mono");
        paths.append(...warning.paths.map((path) => element("li", path)));
        item.append(paths);
      }
      return item;
    });
  }

  function findEdge(target) {
    return projectedEdges.get(target.key) || graph.edges.get(target.key) || graph.legacy.get(target.key);
  }

  function renderInspector() {
    id("inspector-empty").hidden = Boolean(selected);
    id("inspector-detail").hidden = !selected;
    if (!selected) return;
    const node = selected.kind === "node" ? graph.nodes.get(selected.key) : null;
    const edge = node ? null : findEdge(selected);
    if (!node && !edge) return;
    const kind = id("selection-kind");
    const style = node ? graph.legend.node_kinds?.[node.kind] : graph.legend.edge_layers[edge.layer];
    kind.textContent = style?.label || (node ? "节点" : "连线");
    kind.style.color = CSS.supports("color", style?.color || "") ? style.color : "";
    id("selection-name").textContent = node?.name ?? (edge.rolled_up ? `${edgeLabel(edge)} ×${edge.count}` : edgeLabel(edge));
    id("selection-id").textContent = node?.id ?? (edge.from + (edge.direction === "roundtrip" ? " ⇄ " : " → ") + edge.to);
    id("lineage-row").hidden = !node;
    const sections = node ? nodeContract(node) : [
      contractSection("流向", [contractText(peerName(edge.from) + (edge.direction === "roundtrip" ? " ⇄ " : " → ") + peerName(edge.to))]),
      contractSection("说明", flowDetails(edge).map(contractText)),
      metaSection(edge.meta),
      contractSection("底层连线", (edge.underlying_edges || []).map(edgeItem)),
      contractSection("诊断", diagnosticItems([edge.id, ...(edge.underlying_edges || []).map((item) => item.id)])),
    ].filter(Boolean);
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
    for (const holder of id("contract").querySelectorAll(".topology-task-reviews")) {
      const tasks = (taskSnapshot || []).filter((task) => task.node_id === holder.dataset.nodeId &&
        repoKey(task.repo_root || "") === repoKey(workdir) && task.pr_status && task.pr_status !== "unmerged").slice(0, 5);
      const key = tasks.map((task) => task.task_id + ":" + task.revision).join(",");
      if (holder.dataset.reviewKey === key) continue;
      holder.dataset.reviewKey = key;
      const open = new Set([...holder.querySelectorAll("details[open]")].map((entry) => entry.dataset.task));
      const entries = tasks.map((task) => {
        const details = element("details");
        const output = element("div");
        details.dataset.task = task.task_id;
        details.append(element("summary", task.title), output);
        details.addEventListener("toggle", async () => {
          if (!details.open || output.dataset.loaded) return;
          output.dataset.loaded = "true";
          output.textContent = "正在读取告警";
          try {
            const response = await fetch("/api/tasks/" + encodeURIComponent(task.task_id), {cache: "no-store"});
            if (!response.ok) throw new Error("读取任务失败");
            const data = await response.json();
            const warnings = data.gate_report?.warnings || [];
            const list = element("ul");
            list.append(...warnings.map(renderWarning));
            output.replaceChildren(warnings.length ? list : contractText("无告警"));
          } catch {
            delete output.dataset.loaded;
            output.textContent = "读取告警失败";
          }
        });
        details.open = open.has(task.task_id);
        return details;
      });
      const section = contractSection("任务告警", entries);
      holder.replaceChildren(...(section ? [section] : []));
    }
  }

  function applyDependencySummary(data) {
    if (typeof data?.dependency_count === "number" && Number.isFinite(data.dependency_count)) {
      dependencyCount = data.dependency_count;
      depsToggle.hidden = false;
    }
    if (typeof data?.deps_file === "string" && data.deps_file) depsFile = data.deps_file;
    renderDependencySummary();
  }

  function renderDependencySummary() {
    depsToggle.lastElementChild.textContent = `外部依赖 (${dependencyCount === null ? 0 : dependencyCount})`;
    const source = id("deps-source");
    source.textContent = depsFile ? "来源 · " + depsFile : "";
    source.hidden = !depsFile;
  }

  function resetDependencyPanel() {
    abortDependencies();
    dependencies = emptyDependencies();
    dependencyKind = "";
    dependencyQuery = "";
    dependencyCount = null;
    depsFile = "";
    depsToggle.hidden = true;
    id("deps-query").value = "";
    id("deps-list").replaceChildren();
    id("deps-empty").hidden = true;
    id("deps-more").hidden = true;
    id("deps-progress").textContent = "";
    setDependenciesStatus("");
    renderDependencyFilters();
    renderDependencySummary();
  }

  function abortDependencies() {
    depsController?.abort();
    depsController = undefined;
    depsRequest++;
    dependencies.loading = false;
    clearTimeout(depsTimer);
  }

  function dependencyList(list, consumers = false) {
    const group = element("ul", undefined, "topology-deps-list");
    group.append(...list.filter((dependency) => dependency && typeof dependency === "object")
      .map((dependency) => dependencyCard(dependency, consumers)));
    return group;
  }

  function dependencyTag(text, probeability) {
    const tag = element("span", text, "topology-dependency-tag");
    if (probeability) tag.dataset.probeability = probeability;
    return tag;
  }

  function dependencyCard(dependency, consumers = false) {
    const item = element("li", undefined, "topology-dependency");
    if (typeof dependency.kind === "string" && dependency.kind) item.dataset.kind = dependency.kind;
    const head = element("div", undefined, "topology-dependency-head");
    head.append(element("span", dependencyKindLabels[dependency.kind] || dependency.kind || "其他", "topology-dependency-kind"));
    const title = element("div", undefined, "topology-dependency-title");
    title.append(element("strong", typeof dependency.name === "string" && dependency.name ? dependency.name : dependency.id || "未命名依赖", "topology-dependency-name mono"));
    if (dependency.version) title.append(element("code", String(dependency.version), "topology-dependency-version mono"));
    head.append(title);
    item.append(head);
    const tags = [];
    if (dependency.probeability) tags.push(dependencyTag(probeabilityLabels[dependency.probeability] || String(dependency.probeability), dependency.probeability));
    for (const platform of Array.isArray(dependency.platforms) ? dependency.platforms : []) {
      if (typeof platform === "string" && platform) tags.push(dependencyTag(platform));
    }
    if (dependency.optional) tags.push(dependencyTag("可选"));
    if (dependency.phase && phaseLabels[dependency.phase]) tags.push(dependencyTag(phaseLabels[dependency.phase]));
    if (tags.length) {
      const meta = element("div", undefined, "topology-dependency-meta");
      meta.append(...tags);
      item.append(meta);
    }
    if (typeof dependency.note === "string" && dependency.note.trim()) item.append(element("p", dependency.note, "topology-dependency-note"));
    if (typeof dependency.manifest === "string" && dependency.manifest) item.append(element("p", "清单 · " + dependency.manifest, "topology-dependency-manifest mono"));
    if (!consumers || !Array.isArray(dependency.consumer_nodes)) return item;
    const row = element("div", undefined, "topology-dependency-consumers");
    row.append(element("span", "消费者", "topology-dependency-consumer-label"));
    for (const consumer of dependency.consumer_nodes) {
      if (!consumer || typeof consumer.id !== "string" || !consumer.id) continue;
      const chip = button(typeof consumer.name === "string" && consumer.name ? consumer.name : consumer.id, "topology-dependency-consumer");
      chip.title = consumer.kind ? consumer.id + " · " + consumer.kind : consumer.id;
      chip.addEventListener("click", () => {
        closeDependencies();
        locate({ kind: "node", key: consumer.id });
      });
      row.append(chip);
    }
    if (row.childElementCount > 1) item.append(row);
    return item;
  }

  function dependencySection(list) {
    if (!Array.isArray(list)) return null;
    return contractSection("外部依赖与运行环境", list.length ? [dependencyList(list)] : [contractText("暂无外部依赖")]);
  }

  function setDependenciesStatus(message, error = false) {
    const line = id("deps-status");
    line.textContent = message;
    line.hidden = !message;
    line.classList.toggle("is-error", error);
  }

  function renderDependencyFilters() {
    const container = id("deps-kinds");
    if (!container.childElementCount) {
      container.append(...[["", "全部"], ...dependencyKinds].map(([key]) => {
        const pill = button("", "topology-deps-kind");
        pill.dataset.kind = key;
        pill.addEventListener("click", () => {
          if (key === dependencyKind) return;
          dependencyKind = key;
          renderDependencyFilters();
          loadDependencies(true);
        });
        return pill;
      }));
    }
    const counts = dependencies.byKind || {};
    const known = dependencyKinds.map(([key]) => counts[key]).filter((value) => typeof value === "number");
    const all = known.length ? known.reduce((sum, value) => sum + value, 0) : dependencies.total;
    for (const pill of container.children) {
      const key = pill.dataset.kind;
      const count = key ? (typeof counts[key] === "number" ? counts[key] : 0) : all;
      pill.textContent = `${key ? dependencyKindLabels[key] : "全部"} (${count})`;
      pill.setAttribute("aria-pressed", String(key === dependencyKind));
    }
  }

  function renderDependencies() {
    renderDependencyFilters();
    id("deps-list").replaceChildren(...dependencies.items.filter((dependency) => dependency && typeof dependency === "object")
      .map((dependency) => dependencyCard(dependency, true)));
    const empty = id("deps-empty");
    empty.textContent = dependencyKind || dependencyQuery ? "没有符合条件的依赖" : "暂无外部依赖";
    empty.hidden = dependencies.loading || Boolean(dependencies.error) || dependencies.items.length > 0;
    setDependenciesStatus(dependencies.error || (dependencies.loading
      ? (dependencies.items.length ? "正在加载更多…" : "正在加载外部依赖…") : ""), Boolean(dependencies.error));
    const more = id("deps-more");
    more.hidden = !dependencies.hasMore || dependencies.loading;
    more.disabled = dependencies.loading;
    id("deps-progress").textContent = dependencies.items.length ? `已加载 ${dependencies.items.length} / ${dependencies.total}` : "";
    depsPanel.setAttribute("aria-busy", String(dependencies.loading));
  }

  async function loadDependencies(reset) {
    if (!workdir || depsPanel.hidden) return;
    if (!reset && (dependencies.loading || !dependencies.hasMore)) return;
    depsController?.abort();
    clearTimeout(depsTimer);
    const request = ++depsRequest;
    const controller = new AbortController();
    depsController = controller;
    const offset = reset ? 0 : dependencies.offset;
    const repo = workdir;
    if (reset) dependencies.items = [];
    dependencies.loading = true;
    dependencies.error = "";
    renderDependencies();
    const params = new URLSearchParams({ workdir: repo, limit: String(dependencyLimit), offset: String(offset) });
    if (dependencyKind) params.set("kind", dependencyKind);
    if (dependencyQuery) params.set("q", dependencyQuery);
    try {
      const response = await fetch("/api/topology/dependencies?" + params, { signal: controller.signal, cache: "no-store" });
      let data = {};
      try {
        data = await response.json();
      } catch {
        if (response.ok) throw new Error("外部依赖响应格式无效");
      }
      if (request !== depsRequest || controller.signal.aborted || repoKey(workdir) !== repoKey(repo)) return;
      if (!response.ok) throw new Error(typeof data?.error === "string" && data.error ? data.error : "无法读取外部依赖");
      const raw = data?.dependencies;
      if (raw !== undefined && raw !== null && !Array.isArray(raw)) throw new Error("外部依赖响应格式无效");
      const received = Array.isArray(raw) ? raw : [];
      dependencies.items = reset ? received : [...dependencies.items, ...received];
      dependencies.total = typeof data.total === "number" ? data.total : dependencies.items.length;
      dependencies.offset = (typeof data.offset === "number" ? data.offset : offset) + received.length;
      if (data.deps_by_kind && typeof data.deps_by_kind === "object" && !Array.isArray(data.deps_by_kind)) dependencies.byKind = data.deps_by_kind;
      dependencies.hasMore = received.length > 0 && dependencies.offset < dependencies.total;
      dependencies.loaded = true;
    } catch (error) {
      if (request !== depsRequest || controller.signal.aborted) return;
      dependencies.error = error?.message || "无法读取外部依赖";
      dependencies.hasMore = false;
    } finally {
      if (request === depsRequest) {
        dependencies.loading = false;
        depsController = undefined;
        renderDependencies();
      }
    }
  }

  function closeDependencies() {
    depsPanel.hidden = true;
    depsToggle.setAttribute("aria-expanded", "false");
    abortDependencies();
  }

  function showDependencies(open) {
    if (!open) {
      closeDependencies();
      id("inspector").hidden = false;
      return;
    }
    basket.hidden = true;
    basketToggle.setAttribute("aria-expanded", "false");
    id("inspector").hidden = true;
    depsPanel.hidden = false;
    depsToggle.setAttribute("aria-expanded", "true");
    if (!dependencies.loaded && !dependencies.loading) loadDependencies(true);
    id("deps-query").focus({ preventScroll: true });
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
    if (open) closeDependencies();
    basket.hidden = !open;
    basketToggle.setAttribute("aria-expanded", String(open));
    id("inspector").hidden = open;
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
          if (graph === model && request === navigation) notify("当前拓扑中找不到该节点");
          return;
        }
      }
      const node = graph.nodes.get(note.key);
      if (!node) return notify("当前拓扑中找不到该节点");
      next = node.parent;
    } else if (!note.key.startsWith("rollup:") && findEdge(note)) {
      const edge = findEdge(note);
      if (!edge) return notify("当前拓扑中找不到该连线");
      const levels = [graph.nodes.get(edge.from)?.parent, graph.nodes.get(edge.to)?.parent];
      if (!levels.includes(next)) next = levels.find((value) => value !== undefined) ?? "";
    }
    if (await renderLevel(next, note, true)) {
      if (!selected) return notify("当前拓扑中找不到该连线");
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
  id("reset").addEventListener("click", () => {
    if (writeStorage(storageKey("layout", repoKey(workdir), level), null)) renderLevel(level, selected);
  });
  lineageToggle.addEventListener("change", mark);
  id("copy").addEventListener("click", () => copy(coordinate(selected)));
  depsToggle.addEventListener("click", () => showDependencies(depsPanel.hidden));
  id("deps-close").addEventListener("click", () => {
    showDependencies(false);
    depsToggle.focus();
  });
  id("deps-more").addEventListener("click", () => loadDependencies(false));
  id("deps-query").addEventListener("input", (event) => {
    dependencyQuery = event.target.value.trim();
    clearTimeout(depsTimer);
    depsTimer = setTimeout(() => {
      if (!depsPanel.hidden) loadDependencies(true);
    }, 180);
  });
  id("deps-kinds").addEventListener("keydown", (event) => {
    if (!["ArrowLeft", "ArrowRight", "Home", "End"].includes(event.key)) return;
    const pills = [...event.currentTarget.querySelectorAll("button")];
    const index = pills.indexOf(document.activeElement);
    if (index === -1) return;
    event.preventDefault();
    const next = event.key === "Home" ? 0
      : event.key === "End" ? pills.length - 1
      : (index + (event.key === "ArrowRight" ? 1 : -1) + pills.length) % pills.length;
    pills[next].focus();
  });
  document.addEventListener("keydown", (event) => {
    if (event.key !== "Escape" || depsPanel.hidden) return;
    if (event.target === id("deps-query") && event.target.value) {
      event.target.value = "";
      dependencyQuery = "";
      loadDependencies(true);
      return;
    }
    if (!depsPanel.contains(event.target) && event.target !== depsToggle) return;
    showDependencies(false);
    depsToggle.focus();
  });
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
