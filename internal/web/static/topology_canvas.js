"use strict";

const TopologyCanvas = (() => {
  const ns = "http://www.w3.org/2000/svg";
  const clamp = (value, min, max) => Math.min(max, Math.max(min, value));

  function svg(tag, attributes = {}, text) {
    const item = document.createElementNS(ns, tag);
    for (const [name, value] of Object.entries(attributes)) item.setAttribute(name, value);
    if (text !== undefined) item.textContent = text;
    return item;
  }

  function icon(id, x, y, size, className) {
    const item = svg("svg", { x, y, width: size, height: size, class: className, "aria-hidden": "true" });
    item.append(svg("use", { href: "#" + id }));
    return item;
  }

  function shorten(text, max) {
    const characters = Array.from(text.replace(/\s+/g, " ").trim());
    let width = 0;
    for (const [i, char] of characters.entries()) {
      width += char.codePointAt(0) > 255 ? 2 : 1;
      if (width > max) return characters.slice(0, Math.max(1, i - 1)).join("") + "…";
    }
    return characters.join("");
  }

  function distribute(items, positions, column) {
    const height = items.reduce((sum, node) => sum + node.height + 42, -42);
    let y = -height / 2;
    for (const node of items) {
      positions.set(node.key, { x: column * 314, y });
      y += node.height + 42;
    }
  }

  function layout(nodes, edges) {
    const processes = nodes.filter((node) => node.type === "process");
    const stores = nodes.filter((node) => node.type === "store");
    const ranks = new Map(processes.map((node) => [node.key, 0]));
    const indegree = new Map(ranks);
    const graph = new Map(processes.map((node) => [node.key, new Set()]));
    for (const { source, target } of edges) {
      if (source === target || !graph.has(source) || !graph.has(target) || graph.get(source).has(target)) continue;
      graph.get(source).add(target);
      indegree.set(target, indegree.get(target) + 1);
    }
    // Break cycles in declaration order. Their return edges route around the forward lanes.
    const remaining = new Set(ranks.keys());
    const ready = processes.filter((node) => indegree.get(node.key) === 0).map((node) => node.key);
    for (let head = 0; remaining.size; head++) {
      const key = ready[head] ?? remaining.values().next().value;
      if (ready[head] === undefined) ready.push(key);
      if (!remaining.delete(key)) continue;
      for (const target of graph.get(key)) {
        if (!remaining.has(target)) continue;
        ranks.set(target, Math.max(ranks.get(target), ranks.get(key) + 1));
        const count = indegree.get(target) - 1;
        indegree.set(target, count);
        if (count === 0) ready.push(target);
      }
    }
    const last = Math.max(-1, ...ranks.values()) + 1;
    const bands = new Map([[last, stores]]);
    for (const node of processes) {
      const rank = ranks.get(node.key);
      if (!bands.has(rank)) bands.set(rank, []);
      bands.get(rank).push(node);
    }
    const positions = new Map();
    for (const [column, band] of bands) distribute(band, positions, column);
    return positions;
  }

  function geometry(a, b, fromOffset, toOffset, lane, detour) {
    const y1 = a.y + a.height / 2 + fromOffset;
    const y2 = b.y + b.height / 2 + toOffset;
    const x1 = a.x + a.width;
    const forward = b.x > x1 + 30;
    const x2 = forward ? b.x - 5 : b.x + b.width + 5;
    if (detour !== undefined) {
      const t1 = x1 + 31;
      const t2 = x2 + (forward ? -31 : 31);
      const middle = (t1 + t2) / 2;
      return {
        path: `M ${x1} ${y1} C ${t1} ${y1} ${t1} ${detour} ${t1} ${detour} H ${t2} C ${t2} ${detour} ${t2} ${y2} ${x2} ${y2}`,
        x: middle, y: detour,
      };
    }
    if (forward) {
      const middle = (x1 + x2) / 2;
      const y = (y1 + y2) / 2 + lane;
      const third = (x2 - x1) / 3;
      return {
        path: `M ${x1} ${y1} C ${x1 + third} ${y1} ${middle - 12} ${y} ${middle} ${y} S ${x2 - third} ${y2} ${x2} ${y2}`,
        x: middle, y,
      };
    }
    const turn = Math.max(x1, x2) + 65 + lane * 1.4;
    return {
      path: `M ${x1} ${y1} C ${turn} ${y1 - 38} ${turn} ${y2 + 38} ${x2} ${y2}`,
      x: (x1 + x2 + 6 * turn) / 8, y: (y1 + y2) / 2,
    };
  }

  function lineage(start, edges, incoming) {
    const arcs = new Map();
    for (const edge of edges) {
      const key = incoming ? edge.target : edge.source;
      if (!arcs.has(key)) arcs.set(key, []);
      arcs.get(key).push(edge);
    }
    const nodes = new Set([start]);
    const flows = new Set();
    const queue = [start];
    for (const node of queue) {
      for (const edge of arcs.get(node) || []) {
        flows.add(edge.key);
        const next = incoming ? edge.source : edge.target;
        if (nodes.has(next)) continue;
        nodes.add(next);
        queue.push(next);
      }
    }
    return { nodes, flows };
  }

  function noteMark(x, y) {
    const mark = svg("g", { class: "graph-note", transform: `translate(${x} ${y})` });
    mark.append(svg("circle", { r: 10 }), svg("text", { y: 3.5, "text-anchor": "middle" }));
    return mark;
  }

  class Canvas {
    constructor(element, zoom, callbacks) {
      this.element = element;
      this.zoom = zoom;
      this.callbacks = callbacks;
      this.camera = { x: 0, y: 0, scale: 1 };
      this.nodes = new Map();
      this.edges = new Map();
      const defs = svg("defs");
      const marker = svg("marker", { id: "graph-arrow", viewBox: "0 0 8 8", markerWidth: 8, markerHeight: 8, refX: 7, refY: 4, orient: "auto", markerUnits: "userSpaceOnUse" });
      marker.append(svg("path", { d: "M0 0L8 4 0 8Z", fill: "context-stroke" }));
      defs.append(marker);
      this.scene = svg("g");
      this.flows = svg("g");
      this.cards = svg("g");
      this.scene.append(this.flows, this.cards);
      element.append(defs, this.scene);
      element.addEventListener("pointerdown", (event) => this.startDrag(event));
      element.addEventListener("pointermove", (event) => this.moveDrag(event));
      element.addEventListener("pointerup", (event) => this.endDrag(event));
      element.addEventListener("pointercancel", (event) => this.endDrag(event));
      element.addEventListener("wheel", (event) => this.wheel(event), { passive: false });
      new ResizeObserver(() => {
        if (this.autoFit && this.nodes.size) this.fit();
      }).observe(element);
    }

    render(nodes, edges, positions) {
      this.drag = null;
      this.element.classList.remove("is-dragging");
      this.nodes = new Map(nodes.map((node) => [node.key, node]));
      this.edges = new Map(edges.map((edge) => [edge.key, edge]));
      const defaults = layout(nodes, edges.filter((edge) => edge.kind !== "wiring"));
      this.positions = Object.create(null);
      for (const node of nodes) {
        if (node.side) continue;
        const saved = positions?.[node.key];
        const point = Number.isFinite(saved?.x) && Number.isFinite(saved?.y) ? saved : defaults.get(node.key);
        Object.assign(node, point);
        if (point === saved) this.positions[node.key] = point;
      }
      this.flows.replaceChildren(...edges.map((edge) => this.drawEdge(edge)));
      this.cards.replaceChildren(...nodes.map((node) => this.drawNode(node)));
      this.placeBoundaries();
      this.route();
      this.fit();
    }

    placeBoundaries() {
      const inside = [...this.nodes.values()].filter((node) => !node.side);
      const left = Math.min(...inside.map((node) => node.x));
      const right = Math.max(...inside.map((node) => node.x + node.width));
      const center = (Math.min(...inside.map((node) => node.y)) + Math.max(...inside.map((node) => node.y + node.height))) / 2;
      for (const [side, x] of [["left", left - 250], ["right", right + 130]]) {
        const group = [...this.nodes.values()].filter((node) => node.side === side);
        let y = center - (group.length - 1) * 31 - 17;
        for (const node of group) {
          Object.assign(node, { x, y });
          this.moveNode(node);
          y += 62;
        }
      }
    }

    drawNode(node) {
      const boundary = Boolean(node.side);
      const group = svg("g", { class: "graph-node graph-" + node.type, "data-graph-node": node.key });
      node.element = group;
      this.moveNode(node);
      group.append(svg("rect", { class: "graph-card", width: node.width, height: node.height, rx: boundary ? 17 : 7 }));
      const label = svg("title", {}, node.name);
      group.append(label);
      if (boundary) {
        group.append(svg("text", { x: 12, y: 21, class: "graph-boundary-label" }, shorten(node.name, 17)));
        return group;
      }
      const store = node.type === "store";
      group.setAttribute("role", "button");
      group.setAttribute("tabindex", "0");
      group.setAttribute("aria-label", node.name + " · " + node.id);
      const inset = store ? 41 : 13;
      if (store) group.append(icon("database", 12, 12, 19, "graph-store-icon"));
      group.append(
        svg("text", { x: inset, y: 23, class: "graph-node-title" }, shorten(node.name, store ? 21 : 25)),
        svg("text", { x: inset, y: 46, class: "graph-node-id" }, shorten(node.id, node.count || node.verify ? 15 : 23)),
      );
      if (node.verify) {
        const check = icon("check", 117, 35, 15, "graph-verify");
        check.append(svg("title", {}, "已配置局部验收"));
        group.append(check);
      }
      node.activeMark = svg("circle", { cx: 195, cy: 19, r: 4, class: "graph-active" });
      node.noteMark = noteMark(204, 0);
      group.append(node.activeMark, node.noteMark);
      if (node.warning) {
        const warning = icon("alert-triangle", 173, 12, 13, "graph-warning");
        warning.insertBefore(svg("title", {}, node.warning), warning.firstChild);
        group.append(warning);
      }
      if (node.count) {
        const drill = svg("g", { class: "graph-drill", transform: "translate(137 32)", "data-drill": "", role: "button", tabindex: 0, "aria-label": "下钻 " + node.name });
        drill.append(svg("rect", { width: 62, height: 20, rx: 4 }), svg("text", { x: 31, y: 14, "text-anchor": "middle" }, `下钻 (${node.count})`));
        this.bindActivation(drill, () => this.callbacks.drill(node.id));
        group.append(drill);
        group.addEventListener("dblclick", (event) => {
          if (!event.target.closest("[data-drill]")) this.callbacks.drill(node.id);
        });
      }
      this.bindActivation(group, () => this.callbacks.select("node", node.id));
      return group;
    }

    drawEdge(edge) {
      const wiring = edge.kind === "wiring";
      const group = svg("g", { class: wiring ? "graph-edge graph-wiring" : "graph-edge", "data-graph-edge": edge.key, role: "button", tabindex: 0, "aria-label": edge.from + " → " + edge.to + " · " + edge.schema + (wiring ? " · 装配" : "") });
      edge.element = group;
      edge.line = svg("path", { class: "graph-wire", "marker-end": "url(#graph-arrow)" });
      edge.hit = svg("path", { class: "graph-hit" });
      edge.label = svg("g", { class: "graph-edge-label" });
      const caption = shorten(edge.schema, 21);
      const width = Math.min(132, Math.max(34, [...caption].reduce((sum, ch) => sum + (ch.codePointAt(0) > 255 ? 10 : 5.7), 12)));
      edge.label.append(svg("rect", { x: -width / 2, y: -9, width, height: 18, rx: 4 }), svg("text", { y: 3.5, "text-anchor": "middle" }, caption));
      edge.noteMark = noteMark(width / 2 + 7, -6);
      edge.label.append(edge.noteMark);
      group.append(svg("title", {}, edge.schema), edge.line, edge.hit, edge.label);
      this.bindActivation(group, () => this.callbacks.select("edge", edge.key));
      return group;
    }

    bindActivation(element, callback) {
      element.addEventListener("click", (event) => {
        event.stopPropagation();
        if (!this.suppressClick) callback();
      });
      element.addEventListener("keydown", (event) => {
        if (event.key !== "Enter" && event.key !== " ") return;
        event.preventDefault();
        event.stopPropagation();
        callback();
      });
    }

    route() {
      const ports = new Map();
      const add = (groups, key, entry) => {
        if (!groups.has(key)) groups.set(key, []);
        groups.get(key).push(entry);
      };
      const pairs = new Map();
      const columns = [...this.nodes.values()].filter((node) => !node.side).sort((a, b) => a.x - b.x);
      const top = Math.min(...columns.map((node) => node.y));
      const bottom = Math.max(...columns.map((node) => node.y + node.height));
      const detours = { top: [], bottom: [] };
      for (const edge of this.edges.values()) {
        const a = this.nodes.get(edge.source);
        const b = this.nodes.get(edge.target);
        edge.outPort = a.key + ":right";
        edge.inPort = b.key + (b.x > a.x + a.width + 30 ? ":left" : ":right");
        add(ports, edge.outPort, { edge, field: "fromOffset", y: b.y, order: 0 });
        add(ports, edge.inPort, { edge, field: "toOffset", y: a.y, order: 1 });
        const pair = JSON.stringify([a.key, b.key]);
        add(pairs, pair, edge);
        edge.detour = undefined;
        const forward = b.x > a.x + a.width + 30;
        const crossesColumn = forward && columns.some((node) => a.x + a.width < node.x && node.x + node.width < b.x);
        if (crossesColumn || (!forward && Math.abs(a.x + a.width - b.x - b.width) >= 28)) {
          const lanes = forward ? detours.bottom : detours.top;
          const start = Math.min(a.x + a.width, forward ? b.x : b.x + b.width) - 22;
          const end = Math.max(a.x + a.width, forward ? b.x : b.x + b.width) + 22;
          let index = lanes.findIndex((lane) => lane.every(([left, right]) => right < start || left > end));
          if (index === -1) index = lanes.push([]) - 1;
          lanes[index].push([start, end]);
          edge.detour = forward ? bottom + 30 + index * 25 : top - 30 - index * 25;
        }
      }
      for (const port of ports.values()) {
        port.sort((a, b) => a.y - b.y || a.order - b.order);
        const spread = Math.min(15, 29 / Math.max(1, port.length - 1));
        port.forEach(({ edge, field }, i) => { edge[field] = (i - (port.length - 1) / 2) * spread; });
      }
      for (const siblings of pairs.values()) siblings.forEach((edge, i) => {
        edge.lane = (i - (siblings.length - 1) / 2) * 22;
      });
      for (const edge of this.edges.values()) {
        const p = geometry(this.nodes.get(edge.source), this.nodes.get(edge.target), edge.fromOffset, edge.toOffset, edge.lane, edge.detour);
        edge.line.setAttribute("d", p.path);
        edge.hit.setAttribute("d", p.path);
        edge.label.setAttribute("transform", `translate(${p.x} ${p.y})`);
      }
    }

    mark(selection, highlighted, counts, active) {
      const nodeId = selection?.kind === "node" ? selection.key : null;
      const edgeId = selection?.kind === "edge" ? selection.key : null;
      const dataEdges = nodeId && highlighted ? [...this.edges.values()].filter((edge) => edge.kind !== "wiring") : null;
      const upstream = dataEdges ? lineage(nodeId, dataEdges, true) : null;
      const downstream = dataEdges ? lineage(nodeId, dataEdges, false) : null;
      const paint = (item, selected, groups, count) => {
        const up = upstream?.[groups].has(item.key);
        const down = downstream?.[groups].has(item.key);
        item.element.classList.toggle("is-selected", selected);
        item.element.classList.toggle("is-upstream", Boolean(up && !selected));
        item.element.classList.toggle("is-downstream", Boolean(down && !selected));
        item.element.classList.toggle("is-dimmed", Boolean(upstream && !up && !down));
        if (!item.noteMark) return;
        item.element.setAttribute("aria-pressed", String(selected));
        item.noteMark.classList.toggle("is-visible", count > 0);
        item.noteMark.lastChild.textContent = count > 99 ? "99+" : count;
      };
      for (const node of this.nodes.values()) {
        paint(node, node.key === nodeId, "nodes", counts.get("node:" + node.key));
        node.activeMark?.classList.toggle("is-visible", active.has(node.id));
      }
      for (const edge of this.edges.values()) paint(edge, edge.key === edgeId, "flows", counts.get("edge:" + edge.key));
    }

    moveNode(node) {
      node.element.setAttribute("transform", `translate(${node.x} ${node.y})`);
    }

    startDrag(event) {
      if (event.button !== 0 || event.target.closest("[data-drill], [data-graph-edge]")) return;
      this.suppressClick = false;
      const key = event.target.closest("[data-graph-node]")?.dataset.graphNode;
      const node = this.nodes.get(key);
      if (node?.side) return;
      this.drag = { id: event.pointerId, node, x: event.clientX, y: event.clientY, originX: node?.x ?? this.camera.x, originY: node?.y ?? this.camera.y, moved: false };
    }

    moveDrag(event) {
      const drag = this.drag;
      if (!drag || drag.id !== event.pointerId) return;
      const dx = event.clientX - drag.x;
      const dy = event.clientY - drag.y;
      if (!drag.moved) {
        if (Math.hypot(dx, dy) < 4) return;
        this.element.setPointerCapture(event.pointerId);
        this.element.classList.add("is-dragging");
        drag.moved = true;
      }
      this.autoFit = false;
      if (drag.node) {
        drag.node.x = drag.originX + dx / this.camera.scale;
        drag.node.y = drag.originY + dy / this.camera.scale;
        this.moveNode(drag.node);
        this.placeBoundaries();
        this.route();
      } else {
        this.camera.x = drag.originX + dx;
        this.camera.y = drag.originY + dy;
        this.updateCamera();
      }
    }

    endDrag(event) {
      const drag = this.drag;
      if (!drag || drag.id !== event.pointerId) return;
      this.drag = null;
      this.element.classList.remove("is-dragging");
      if (!drag.moved) {
        if (!drag.node && event.type === "pointerup") this.callbacks.select(null);
        return;
      }
      this.suppressClick = true;
      setTimeout(() => { this.suppressClick = false; }, 0);
      if (drag.node) {
        this.positions[drag.node.key] = { x: drag.node.x, y: drag.node.y };
        this.callbacks.save(this.positions);
      }
    }

    wheel(event) {
      event.preventDefault();
      this.autoFit = false;
      const rect = this.element.getBoundingClientRect();
      const x = event.clientX - rect.left;
      const y = event.clientY - rect.top;
      const { scale } = this.camera;
      const delta = event.deltaY * (event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? rect.height : 1);
      const next = clamp(scale * Math.exp(-delta * .0015), Math.min(scale, .12), 4);
      this.camera = { x: x - (x - this.camera.x) * next / scale, y: y - (y - this.camera.y) * next / scale, scale: next };
      this.updateCamera();
    }

    updateCamera() {
      const { x, y, scale } = this.camera;
      this.scene.setAttribute("transform", `translate(${x} ${y}) scale(${scale})`);
      this.zoom.value = Math.round(scale * 100) + "%";
    }

    fit() {
      const rect = this.element.getBoundingClientRect();
      this.autoFit = true;
      if (!rect.width || !rect.height || !this.nodes.size) return;
      const box = this.scene.getBBox();
      const pad = Math.min(88, rect.width * .20);
      const scale = Math.min(1.28, (rect.width - pad) / box.width, (rect.height - 66) / box.height);
      this.camera = { x: (rect.width - box.width * scale) / 2 - box.x * scale, y: (rect.height - box.height * scale) / 2 - box.y * scale, scale };
      this.updateCamera();
    }

    centerSelection(selection) {
      const target = selection.kind === "node" ? this.nodes.get(selection.key)?.element : this.edges.get(selection.key)?.label;
      if (!target) return;
      const container = this.element.getBoundingClientRect();
      const rect = target.getBoundingClientRect();
      this.autoFit = false;
      this.camera.x += container.left + container.width / 2 - (rect.left + rect.width / 2);
      this.camera.y += container.top + container.height / 2 - (rect.top + rect.height / 2);
      this.updateCamera();
      target.closest("[role=button]")?.focus({ preventScroll: true });
    }
  }

  return Canvas;
})();
