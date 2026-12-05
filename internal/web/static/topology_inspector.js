"use strict";

function createTopologyInspector(ui, page) {
  const { id, element, button, repoKey } = ui;
  const { edgeLabel, peerName, findEdge, locate, edgeCoordinate, copy } = page;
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
    const detail = page.graph.details.get(node.id);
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
    return keys.flatMap((key) => page.graph.diagnostics.get(key) || []).map((warning) => {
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

  function renderInspector() {
    const { graph, selected } = page;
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
    const { active, taskSnapshot, workdir } = page;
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
    if (!page.workdir || depsPanel.hidden) return;
    if (!reset && (dependencies.loading || !dependencies.hasMore)) return;
    depsController?.abort();
    clearTimeout(depsTimer);
    const request = ++depsRequest;
    const controller = new AbortController();
    depsController = controller;
    const offset = reset ? 0 : dependencies.offset;
    const repo = page.workdir;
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
      if (request !== depsRequest || controller.signal.aborted || repoKey(page.workdir) !== repoKey(repo)) return;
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
    page.closeBasket();
    id("inspector").hidden = true;
    depsPanel.hidden = false;
    depsToggle.setAttribute("aria-expanded", "true");
    if (!dependencies.loaded && !dependencies.loading) loadDependencies(true);
    id("deps-query").focus({ preventScroll: true });
  }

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

  return { applyDependencySummary, resetDependencyPanel, renderInspector, renderActiveTasks, closeDependencies, showDependencies };
}
