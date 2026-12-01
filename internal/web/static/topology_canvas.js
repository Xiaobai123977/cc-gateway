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
    const cards = nodes.filter((node) => !node.side);
    const ranks = new Map(cards.map((node) => [node.key, 0]));
    const indegree = new Map(ranks);
    const graph = new Map(cards.map((node) => [node.key, new Set()]));
    for (const { source, target } of edges) {
      if (source === target || !graph.has(source) || !graph.has(target) || graph.get(source).has(target)) continue;
      graph.get(source).add(target);
      indegree.set(target, indegree.get(target) + 1);
    }
    // Break cycles in declaration order. Their return edges route around the forward lanes.
    const remaining = new Set(ranks.keys());
    const ready = cards.filter((node) => indegree.get(node.key) === 0).map((node) => node.key);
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
    const bands = new Map();
    for (const node of cards) {
      const rank = ranks.get(node.key);
      if (!bands.has(rank)) bands.set(rank, []);
      bands.get(rank).push(node);
    }
    const positions = new Map();
    for (const [column, band] of bands) distribute(band, positions, column);
    return positions;
  }

  function geometry(a, b, fromOffset, toOffset, lane, detour, roundtrip) {
    const y1 = a.y + a.height / 2 + fromOffset;
    const y2 = b.y + b.height / 2 + toOffset;
    const x1 = a.x + a.width + (roundtrip ? 5 : 0);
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
      const marker = svg("marker", { id: "graph-arrow", viewBox: "0 0 8 8", markerWidth: 8, markerHeight: 8, refX: 7, refY: 4, orient: "auto-start-reverse", markerUnits: "userSpaceOnUse" });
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
      const defaults = layout(nodes, edges);
      this.positions = Object.create(null);
      for (const node of nodes) {
        if (node.side) continue;
        const saved = positions?.[node.id];
        const point = Number.isFinite(saved?.x) && Number.isFinite(saved?.y) ? saved : defaults.get(node.key);
        Object.assign(node, point);
        if (point === saved) this.positions[node.id] = point;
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
      const { color, shape, label } = node.style || {};
      const group = svg("g", { class: boundary ? "graph-node graph-boundary" : "graph-node", "data-graph-node": node.key });
      if (CSS.supports("color", color || "")) group.style.setProperty("--kind-color", color);
      node.element = group;
      this.moveNode(node);
      const { width, height } = node;
      if (shape === "cylinder") {
        const cap = boundary ? 5 : 8;
        group.append(
          svg("path", { class: "graph-card", d: `M0 ${cap} A${width / 2} ${cap} 0 0 1 ${width} ${cap} V${height - cap} A${width / 2} ${cap} 0 0 1 0 ${height - cap}Z` }),
          svg("path", { class: "graph-cap", d: `M0 ${cap} A${width / 2} ${cap} 0 0 0 ${width} ${cap}` }),
        );
      } else {
        const rx = shape === "pill" || shape === "dashed" ? height / 2 : 7;
        group.append(svg("rect", { class: "graph-card", width, height, rx, "stroke-dasharray": shape === "dashed" ? "5 3" : "none" }));
      }
      group.append(svg("title", {}, [node.name, label, node.id].filter(Boolean).join(" · ")));
      if (!boundary || node.selectable) {
        group.setAttribute("role", "button");
        group.setAttribute("tabindex", "0");
        group.setAttribute("aria-label", node.name + " · " + node.id);
        this.bindActivation(group, () => this.callbacks.select("node", node.id));
      }
      if (boundary) {
        group.append(svg("text", { x: 13, y: 22, class: "graph-boundary-label" }, shorten(node.name, 21)));
        return group;
      }
      const inset = shape === "pill" || shape === "dashed" ? 22 : 13;
      group.append(svg("text", { x: inset, y: 28, class: "graph-node-title" }, shorten(node.name, 23)));
      if (label) group.append(svg("text", { x: inset, y: 48, class: "graph-kind" }, shorten(label, node.count ? 16 : 24)));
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
      return group;
    }

    drawEdge(edge) {
      const group = svg("g", {
        class: edge.rolled_up ? "graph-edge is-rolled-up" : "graph-edge",
        "data-graph-edge": edge.key, role: "button", tabindex: 0,
        "aria-label": edge.from + (edge.direction === "roundtrip" ? " ⇄ " : " → ") + edge.to + " · " + edge.caption,
      });
      if (CSS.supports("color", edge.style.color)) group.style.setProperty("--layer-color", edge.style.color);
      edge.element = group;
      edge.line = svg("path", { class: "graph-wire", "marker-end": "url(#graph-arrow)" });
      if (edge.direction === "roundtrip") edge.line.setAttribute("marker-start", "url(#graph-arrow)");
      if (edge.style.style === "dashed") edge.line.setAttribute("stroke-dasharray", "6 4");
      if (edge.style.style === "dotted") {
        edge.line.setAttribute("stroke-dasharray", "1 4");
        edge.line.setAttribute("stroke-linecap", "round");
      }
      edge.hit = svg("path", { class: "graph-hit" });
      edge.label = svg("g", { class: "graph-edge-label" });
      const suffix = edge.rolled_up ? ` ×${edge.count}` : "";
      const caption = shorten(edge.rolled_up ? edge.caption.slice(0, -suffix.length) : edge.caption, 24 - suffix.length) + suffix;
      const width = Math.min(156, Math.max(34, [...caption].reduce((sum, ch) => sum + (ch.codePointAt(0) > 255 ? 10 : 5.7), 12)));
      edge.label.append(svg("rect", { x: -width / 2, y: -9, width, height: 18, rx: 4 }), svg("text", { y: 3.5, "text-anchor": "middle" }, caption));
      edge.noteMark = noteMark(width / 2 + 7, -6);
      edge.label.append(edge.noteMark);
      const responses = [...new Set([edge.response, ...(edge.underlying_edges || []).map((item) => item.response)].filter(Boolean))];
      group.append(svg("title", {}, [edge.caption, ...responses.map((response) => "返回 · " + response)].join("\n")), edge.line, edge.hit, edge.label);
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
        const p = geometry(this.nodes.get(edge.source), this.nodes.get(edge.target), edge.fromOffset, edge.toOffset, edge.lane, edge.detour, edge.direction === "roundtrip");
        edge.line.setAttribute("d", p.path);
        edge.hit.setAttribute("d", p.path);
        edge.label.setAttribute("transform", `translate(${p.x} ${p.y})`);
      }
    }

    mark(selection, highlighted, counts, active) {
      const nodeId = selection?.kind === "node" ? selection.key : null;
      const edgeId = selection?.kind === "edge" ? selection.key : null;
      const start = nodeId && [...this.nodes.values()].find((node) => node.id === nodeId)?.key;
      const upstream = start && highlighted ? lineage(start, this.edges.values(), true) : null;
      const downstream = upstream ? lineage(start, this.edges.values(), false) : null;
      const paint = (item, selected, groups, count) => {
        const up = upstream?.[groups].has(item.key);
        const down = downstream?.[groups].has(item.key);
        item.element.classList.toggle("is-selected", selected);
        item.element.classList.toggle("is-upstream", Boolean(up && !selected));
        item.element.classList.toggle("is-downstream", Boolean(down && !selected));
        item.element.classList.toggle("is-dimmed", Boolean(upstream && !up && !down));
        if (item.element.hasAttribute("role")) item.element.setAttribute("aria-pressed", String(selected));
        if (!item.noteMark) return;
        item.noteMark.classList.toggle("is-visible", count > 0);
        item.noteMark.lastChild.textContent = count > 99 ? "99+" : count;
      };
      for (const node of this.nodes.values()) {
        paint(node, node.id === nodeId, "nodes", counts.get("node:" + node.id));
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
        this.positions[drag.node.id] = { x: drag.node.x, y: drag.node.y };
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
      if (!rect.width || rect.height <= 66 || !this.nodes.size) return;
      const box = this.scene.getBBox();
      const pad = Math.min(88, rect.width * .20);
      const scale = Math.min(1.28, (rect.width - pad) / box.width, (rect.height - 66) / box.height);
      this.camera = { x: (rect.width - box.width * scale) / 2 - box.x * scale, y: (rect.height - box.height * scale) / 2 - box.y * scale, scale };
      this.updateCamera();
    }

    centerSelection(selection) {
      const target = selection.kind === "node" ? (this.nodes.get("node:" + selection.key) || this.nodes.get("boundary:" + selection.key))?.element : this.edges.get(selection.key)?.label;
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
