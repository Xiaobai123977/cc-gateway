"use strict";

const topologyStorage = (() => {
  const windowsPath = (path) => /^[a-z]:|^\\\\/i.test(path);
  const repoKey = (path) => windowsPath(path) ? path.replaceAll("\\", "/").toLowerCase() : path;
  const storageKey = (type, ...parts) => "cc-gateway.topology." + type + "." + JSON.stringify(parts);
  return { repoKey, storageKey, windowsPath };
})();

function createTopologyStorage(ui, page) {
  const { id, element, button, repoKey } = ui;
  const { load, locate, coordinate, mark, renderLevel, closeDependencies } = page;
  const { storageKey, windowsPath } = topologyStorage;
  const basket = id("basket");
  const basketToggle = id("basket-toggle");
  const feedback = id("feedback");
  const recentKey = storageKey("recent");
  let notes = [];
  let feedbackTimer;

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

  function layoutKey() {
    return storageKey("layout", repoKey(page.workdir), page.level);
  }

  function readLayout() {
    return readStorage(layoutKey(), {});
  }

  function savePositions(positions) {
    writeStorage(layoutKey(), positions);
  }

  function loadNotes() {
    const saved = readStorage(storageKey("notes", repoKey(page.workdir)), []);
    notes = Array.isArray(saved) ? saved : [];
  }

  function recentRepos() {
    const saved = readStorage(recentKey, []);
    return Array.isArray(saved) ? saved.filter(repo =>
      typeof repo?.workdir === "string" && typeof repo.name === "string") : [];
  }

  function rememberRepo(workdir, name) {
    const repoPath = repoKey(workdir);
    const pathParts = windowsPath(workdir) ? workdir.split(/[\\/]/) : workdir.split("/");
    const label = name?.trim() || pathParts.filter(Boolean).at(-1) || workdir;
    const list = recentRepos().filter(repo => repoKey(repo.workdir) !== repoPath);
    if (writeStorage(recentKey, [{ workdir, name: label, last_opened_at: new Date().toISOString() }, ...list])) {
      renderRepos();
    }
  }

  function renderRepos() {
    const container = id("repos");
    const list = recentRepos();
    container.replaceChildren(...list.map(repo => {
      const chip = element("div", undefined, "repo-chip");
      const open = button(repo.name, "repo-open");
      open.title = repo.workdir;
      open.addEventListener("click", () => load(repo.workdir, true));
      const remove = button("×", "repo-remove");
      remove.setAttribute("aria-label", "移除 " + repo.name);
      remove.title = "从最近仓库移除";
      remove.addEventListener("click", () => {
        const remaining = recentRepos().filter(entry => repoKey(entry.workdir) !== repoKey(repo.workdir));
        if (writeStorage(recentKey, remaining)) renderRepos();
      });
      chip.append(open, remove);
      return chip;
    }));
    container.hidden = list.length === 0;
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
    if (!writeStorage(storageKey("notes", repoKey(page.workdir)), next)) return false;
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
    const { selected, level } = page;
    if (text && selected && updateNotes([...notes, { ...selected, level, text, coordinate: coordinate(selected) }])) {
      input.value = "";
      notify("已加入批注篮");
    }
  });
  id("reset").addEventListener("click", () => {
    if (writeStorage(layoutKey(), null)) renderLevel(page.level, page.selected);
  });
  id("copy").addEventListener("click", () => copy(coordinate(page.selected)));

  return { readLayout, savePositions, loadNotes, rememberRepo, renderRepos, renderBasket, showBasket, notify, copy,
    get notes() { return notes; },
  };
}
