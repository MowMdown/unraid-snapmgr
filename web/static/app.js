"use strict";

async function api(path, opts = {}) {
  const res = await fetch(path, {
    ...opts,
    headers: { "Content-Type": "application/json", ...(opts.headers || {}) },
  });
  let body = null;
  const text = await res.text();
  if (text) {
    try { body = JSON.parse(text); } catch { /* non-json response */ }
  }
  if (!res.ok) {
    const msg = (body && body.error) ? body.error : `${res.status} ${res.statusText}`;
    throw new Error(msg);
  }
  return body;
}

/* ---------------- formatting helpers ---------------- */

function formatBytes(n) {
  if (n === undefined || n === null) return "\u2013";
  const units = ["B", "KB", "MB", "GB", "TB", "PB"];
  let i = 0, v = n;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
  return `${v.toFixed(v >= 10 || i === 0 ? 0 : 1)} ${units[i]}`;
}

function formatDate(unixSeconds) {
  if (!unixSeconds) return "\u2013";
  const d = new Date(unixSeconds * 1000);
  return d.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}

function el(tag, attrs = {}, children = []) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === "class") node.className = v;
    else if (k.startsWith("on") && typeof v === "function") node.addEventListener(k.slice(2), v);
    else if (v !== undefined && v !== null) node.setAttribute(k, v);
  }
  for (const c of [].concat(children)) {
    if (c === undefined || c === null) continue;
    node.appendChild(typeof c === "string" ? document.createTextNode(c) : c);
  }
  return node;
}

function showError(container, err) {
  container.prepend(el("div", { class: "error-banner" }, `\u26a0 ${err.message || err}`));
}

/* ---------------- state ---------------- */

const state = {
  fsType: "btrfs",
  btrfs: { filesystems: [], selected: null },
  zfs: { pools: [], selected: null, datasets: [], selectedDataset: null },
};

const sidebar = document.getElementById("fs-list");
const sidebarLabel = document.getElementById("sidebar-label");
const content = document.getElementById("content");
const statusEl = document.getElementById("status");

/* ---------------- tabs ---------------- */

document.querySelectorAll("nav.tabs button").forEach((btn) => {
  btn.addEventListener("click", () => {
    document.querySelectorAll("nav.tabs button").forEach((b) => b.classList.remove("active"));
    btn.classList.add("active");
    state.fsType = btn.dataset.fs;
    document.documentElement.style.setProperty(
      "--accent-current",
      state.fsType === "btrfs" ? "var(--btrfs)" : "var(--zfs)"
    );
    refreshSidebar();
  });
});

/* ---------------- sidebar ---------------- */

async function refreshSidebar() {
  sidebar.innerHTML = "";
  content.innerHTML = `<div class="empty-state">Loading&hellip;</div>`;
  try {
    if (state.fsType === "btrfs") {
      sidebarLabel.textContent = "Btrfs filesystems";
      const fss = await api("/api/btrfs/filesystems");
      state.btrfs.filesystems = fss || [];
      renderBtrfsSidebar();
      if (state.btrfs.filesystems.length) {
        selectBtrfsFilesystem(state.btrfs.filesystems[0]);
      } else {
        content.innerHTML = `<div class="empty-state">No btrfs filesystems found on this host.</div>`;
      }
    } else {
      sidebarLabel.textContent = "ZFS pools";
      const pools = await api("/api/zfs/pools");
      state.zfs.pools = pools || [];
      renderZfsSidebar();
      if (state.zfs.pools.length) {
        selectZfsPool(state.zfs.pools[0]);
      } else {
        content.innerHTML = `<div class="empty-state">No zfs pools found on this host.</div>`;
      }
    }
  } catch (err) {
    content.innerHTML = "";
    showError(content, err);
  }
}

function renderBtrfsSidebar() {
  sidebar.innerHTML = "";
  for (const fs of state.btrfs.filesystems) {
    const active = state.btrfs.selected && state.btrfs.selected.mountpoint === fs.mountpoint;
    const pct = fs.totalBytes ? Math.round((fs.usedBytes / fs.totalBytes) * 100) : 0;
    const card = el("button", {
      class: "fs-card" + (active ? " active" : ""),
                    style: "--accent: var(--btrfs)",
                    onclick: () => selectBtrfsFilesystem(fs),
    }, [
      el("div", { class: "name" }, fs.label || fs.mountpoint),
                    el("div", { class: "meta" }, fs.mountpoint),
                    el("div", { class: "meta" }, `${formatBytes(fs.usedBytes)} / ${formatBytes(fs.totalBytes)}`),
                    el("div", { class: "usage-bar" }, el("div", { style: `width:${pct}%` })),
    ]);
    sidebar.appendChild(card);
  }
}

function renderZfsSidebar() {
  sidebar.innerHTML = "";
  for (const pool of state.zfs.pools) {
    const active = state.zfs.selected && state.zfs.selected.name === pool.name;
    const pct = pool.size ? Math.round((pool.alloc / pool.size) * 100) : 0;
    const card = el("button", {
      class: "fs-card" + (active ? " active" : ""),
                    style: "--accent: var(--zfs)",
                    onclick: () => selectZfsPool(pool),
    }, [
      el("div", { class: "name" }, pool.name),
                    el("div", { class: "meta" }, `${pool.health} \u00b7 ${formatBytes(pool.alloc)} / ${formatBytes(pool.size)}`),
                    el("div", { class: "usage-bar" }, el("div", { style: `width:${pct}%` })),
    ]);
    sidebar.appendChild(card);
  }
}

/* ---------------- btrfs content ---------------- */

async function selectBtrfsFilesystem(fs) {
  state.btrfs.selected = fs;
  renderBtrfsSidebar();
  content.innerHTML = `<div class="empty-state">Loading subvolumes&hellip;</div>`;
  try {
    const subs = await api(`/api/btrfs/subvolumes?mount=${encodeURIComponent(fs.mountpoint)}`);
    renderBtrfsSubvolumes(fs, subs || []);
  } catch (err) {
    content.innerHTML = "";
    showError(content, err);
  }
}

function renderBtrfsSubvolumes(fs, subs) {
  content.innerHTML = "";
  const toolbar = el("div", { class: "toolbar" }, [
    el("h1", {}, fs.label || fs.mountpoint),
                     el("div", { class: "spacer" }),
                     el("button", { class: "btn", onclick: () => openPropertiesDialog({
                       kind: "btrfs", target: fs.mountpoint, label: fs.mountpoint,
                     }) }, "Filesystem properties"),
                     el("button", { class: "btn", onclick: () => openConvertDialog({
                       what: "subvolume", root: fs.mountpoint, nested: true,
                       list: (rel) => api(`/api/btrfs/folders?mount=${encodeURIComponent(fs.mountpoint)}&relPath=${encodeURIComponent(rel)}`),
                       convert: (rel) => api("/api/btrfs/convert", { method: "POST", body: JSON.stringify({ mount: fs.mountpoint, relPath: rel }) }),
                       done: () => selectBtrfsFilesystem(fs),
                     }) }, "Convert folder"),
                     el("button", { class: "btn", onclick: () => openBtrfsCreateSubvolumeDialog(fs) }, "+ New subvolume"),
  ]);
  content.appendChild(toolbar);

  if (!subs.length) {
    content.appendChild(el("div", { class: "empty-state" }, "No subvolumes found under this mountpoint."));
    return;
  }

  const table = el("table", {}, [
    el("thead", {}, el("tr", {}, [
      el("th", {}, "Path"), el("th", {}, "ID"), el("th", {}, "Type"), el("th", {}, ""),
    ])),
  ]);
  const tbody = el("tbody");

  for (const sv of subs.sort((a, b) => a.path.localeCompare(b.path))) {
    const effectiveAbsPath = sv.absPath;

    tbody.appendChild(el("tr", {}, [
      el("td", { class: "path", title: sv.visiblePath || "Not on any Unraid mount" }, "/" + sv.path),
                         el("td", {}, String(sv.id)),
                         el("td", {}, sv.isSnapshot
                         ? el("span", { class: "badge snapshot" }, "snapshot")
                         : el("span", { class: "badge" }, "subvolume")),
                         el("td", {}, el("div", { class: "row-actions" }, [
                           el("button", {
                             class: "btn small primary",
                             onclick: () => quickBtrfsSnapshot(fs, { ...sv, absPath: effectiveAbsPath })
                           }, "Snapshot"),
                           el("button", { class: "btn small", onclick: () => openPropertiesDialog({
                             kind: "btrfs", target: effectiveAbsPath, label: "/" + sv.path,
                           }) }, "Properties"),
                           el("button", { class: "btn small", onclick: async () => {
                             if (!confirm(`Set /${sv.path} (id ${sv.id}) as the default subvolume for ${fs.mountpoint}?`)) return;
                             try {
                               await api("/api/btrfs/set-default", { method: "POST", body: JSON.stringify({ mount: fs.mountpoint, id: sv.id }) });
                               selectBtrfsFilesystem(fs);
                             } catch (err) { showError(content, err); }
                           } }, "Set default"),
                           el("button", { class: "btn small", onclick: () => openRenameDialog({
                             kind: "btrfs", label: "New path (from top level)", oldValue: sv.path,
                             onConfirm: async (newRelPath) => {
                               await api("/api/btrfs/rename", { method: "POST", body: JSON.stringify({ mount: fs.mountpoint, oldRelPath: sv.path, newRelPath }) });
                               selectBtrfsFilesystem(fs);
                             },
                           }) }, "Rename"),
                           el("button", { class: "btn small danger", onclick: async () => {
                             if (!confirm(`Delete subvolume /${sv.path}? This cannot be undone.`)) return;
                             try {
                               await api("/api/btrfs/subvolumes", { method: "DELETE", body: JSON.stringify({ absPath: effectiveAbsPath }) });
                               selectBtrfsFilesystem(fs);
                             } catch (err) { showError(content, err); }
                           } }, "Delete"),
                         ])),
    ]));
  }
  table.appendChild(tbody);
  content.appendChild(table);
}

function openBtrfsCreateSubvolumeDialog(fs) {
  const dlg = document.getElementById("dlg-create");
  const body = document.getElementById("dlg-create-body");
  document.getElementById("dlg-create-title").textContent = `New subvolume on ${fs.mountpoint}`;
  document.getElementById("dlg-create-confirm").textContent = "Create";
  body.innerHTML = "";

  const relInput = el("input", { type: "text", placeholder: "data/newvolume" });
  body.appendChild(el("div", { class: "field" }, [el("label", {}, "Path (from top level)"), relInput]));
  body.appendChild(el("div", { class: "hint" }, `Created at the top level of ${fs.mountpoint}'s filesystem`));

  dlg.showModal();
  const form = dlg.querySelector("form");
  const onSubmit = async (e) => {
    e.preventDefault();
    if (!relInput.value.trim()) { relInput.focus(); return; }
    try {
      await api("/api/btrfs/subvolumes", {
        method: "POST",
        body: JSON.stringify({ mount: fs.mountpoint, relPath: relInput.value.trim() }),
      });
      dlg.close();
      form.removeEventListener("submit", onSubmit);
      selectBtrfsFilesystem(fs);
    } catch (err) {
      showError(body, err);
    }
  };
  form.addEventListener("submit", onSubmit);
  dlg.querySelector("[data-close]").onclick = () => { dlg.close(); form.removeEventListener("submit", onSubmit); };
}

// btrfsSnapshotDestPath builds a destination path (relative to the
// filesystem's mountpoint) that sits right next to the source subvolume --
// i.e. it's a *sibling* of sv, not nested inside it. This is computed
// entirely from sv.path (already relative to the mountpoint), so it never
// touches the mountpoint/absPath and can never accidentally produce
// something that looks like an absolute path or a ".." escape:
//   "data"          -> "data-2026-07-02-15-30-00"
//   "appdata/plex"  -> "appdata/plex-2026-07-02-15-30-00"
function btrfsSnapshotDestPath(sv, stamp) {
  const cleanPath = sv.path.replace(/^\/+|\/+$/g, "");

  if (!cleanPath) return `@-${stamp}`;

  const parts = cleanPath.split("/");
  const base = parts.pop();
  const dir = parts.join("/");
  const name = `${base}-${stamp}`;
  return dir ? `${dir}/${name}` : name;
}

// quickBtrfsSnapshot creates a read-only snapshot of sv right next to it,
// named with the current date/time -- no dialog, mirroring the
// auto-named-default feel of the zfs "New snapshot" flow but skipping the
// prompt entirely since there's nothing left for the user to choose.
async function quickBtrfsSnapshot(fs, sv) {
  const stamp = new Date().toISOString().slice(0, 19).replace(/[:T]/g, "-");
  const destRelPath = btrfsSnapshotDestPath(sv, stamp);

  try {
    await api("/api/btrfs/snapshots", {
      method: "POST",
      body: JSON.stringify({
        mount: fs.mountpoint,
        sourceAbsPath: sv.absPath,
        destRelPath: destRelPath,
        readOnly: true,
      }),
    });
    selectBtrfsFilesystem(fs);
  } catch (err) {
    showError(content, err);
  }
}

/* ---------------- zfs content ---------------- */

async function selectZfsPool(pool) {
  state.zfs.selected = pool;
  state.zfs.selectedDataset = null;
  renderZfsSidebar();
  content.innerHTML = `<div class="empty-state">Loading datasets&hellip;</div>`;
  try {
    const all = await api("/api/zfs/datasets");
    state.zfs.datasets = (all || []).filter((d) => d.pool === pool.name);
    renderZfsDatasets(pool);
  } catch (err) {
    content.innerHTML = "";
    showError(content, err);
  }
}

function renderZfsDatasets(pool) {
  content.innerHTML = "";
  const toolbar = el("div", { class: "toolbar" }, [
    el("h1", {}, pool.name),
                     el("div", { class: "spacer" }),
                     el("button", { class: "btn", onclick: () => openPropertiesDialog({
                       kind: "zpool", target: pool.name, label: `pool ${pool.name}`,
                     }) }, "Pool properties"),
                     el("button", { class: "btn", onclick: () => openZfsCreateDatasetDialog(pool) }, "+ New dataset"),
                     el("button", { class: "btn primary", onclick: () => openZfsSnapshotDialog(null) }, "+ New snapshot"),
  ]);
  content.appendChild(toolbar);

  if (!state.zfs.datasets.length) {
    content.appendChild(el("div", { class: "empty-state" }, "No datasets found in this pool."));
    return;
  }

  const table = el("table", {}, [
    el("thead", {}, el("tr", {}, [
      el("th", {}, "Dataset"), el("th", {}, "Used"), el("th", {}, "Referenced"), el("th", {}, "Mountpoint"), el("th", {}, ""),
    ])),
  ]);
  const tbody = el("tbody");
  for (const ds of state.zfs.datasets) {
    tbody.appendChild(el("tr", {}, [
      el("td", { class: "path" }, ds.name),
                         el("td", {}, formatBytes(ds.used)),
                         el("td", {}, formatBytes(ds.refer)),
                         el("td", { class: "path" }, ds.mountpoint),
                         el("td", {}, el("div", { class: "row-actions" }, [
                           el("button", { class: "btn small", onclick: () => selectZfsDataset(ds) }, "View snapshots"),
                                         el("button", { class: "btn small", onclick: () => openZfsSnapshotDialog(ds) }, "Snapshot"),
                                         el("button", { class: "btn small", onclick: () => openConvertDialog({
                                           what: "dataset", root: ds.mountpoint, nested: false,
                                           list: () => api(`/api/zfs/folders?dataset=${encodeURIComponent(ds.name)}`),
                                           convert: (rel) => api("/api/zfs/convert", { method: "POST", body: JSON.stringify({ dataset: ds.name, folder: rel }) }),
                                           done: () => selectZfsPool(pool),
                                         }) }, "Convert folder"),
                                         el("button", { class: "btn small", onclick: () => openPropertiesDialog({
                                           kind: "zfs", target: ds.name, label: ds.name,
                                         }) }, "Properties"),
                                         el("button", { class: "btn small", onclick: () => openRenameDialog({
                                           kind: "zfs-dataset", label: ds.name, oldValue: ds.name,
                                           onConfirm: async (newName) => {
                                             await api("/api/zfs/datasets/rename", { method: "POST", body: JSON.stringify({ oldName: ds.name, newName }) });
                                             selectZfsPool(pool);
                                           },
                                         }) }, "Rename"),
                                         el("button", { class: "btn small danger", onclick: async () => {
                                           if (!confirm(`Destroy dataset ${ds.name}? This fails if it has child datasets or snapshots, but succeeds immediately otherwise -- this cannot be undone.`)) return;
                                           try {
                                             await api("/api/zfs/datasets", { method: "DELETE", body: JSON.stringify({ name: ds.name }) });
                                             selectZfsPool(pool);
                                           } catch (err) { showError(content, err); }
                                         } }, "Delete"),
                         ])),
    ]));
  }
  table.appendChild(tbody);
  content.appendChild(table);
}

function openZfsCreateDatasetDialog(pool) {
  const dlg = document.getElementById("dlg-create");
  const body = document.getElementById("dlg-create-body");
  document.getElementById("dlg-create-title").textContent = `New dataset in ${pool.name}`;
  document.getElementById("dlg-create-confirm").textContent = "Create";
  body.innerHTML = "";

  const nameInput = el("input", { type: "text", placeholder: `${pool.name}/newdataset` , value: `${pool.name}/`});
  const propsInput = el("textarea", { rows: "4", placeholder: "compression=zstd\nquota=10G" });
  propsInput.style.cssText = "width:100%;background:var(--bg);border:1px solid var(--border);color:var(--text);padding:8px 10px;border-radius:6px;font-family:var(--mono);font-size:12.5px;resize:vertical;";

  body.appendChild(el("div", { class: "field" }, [el("label", {}, "Dataset name (full path)"), nameInput]));
  body.appendChild(el("div", { class: "field" }, [el("label", {}, "Initial properties (optional, one key=value per line)"), propsInput]));

  dlg.showModal();
  const form = dlg.querySelector("form");
  const onSubmit = async (e) => {
    e.preventDefault();
    if (!nameInput.value.trim()) { nameInput.focus(); return; }
    const properties = {};
    for (const line of propsInput.value.split("\n")) {
      const trimmed = line.trim();
      if (!trimmed) continue;
      const idx = trimmed.indexOf("=");
      if (idx === -1) { showError(body, new Error(`Invalid property line (expected key=value): ${trimmed}`)); return; }
      properties[trimmed.slice(0, idx).trim()] = trimmed.slice(idx + 1).trim();
    }
    try {
      await api("/api/zfs/datasets", {
        method: "POST",
        body: JSON.stringify({ name: nameInput.value.trim(), properties }),
      });
      dlg.close();
      form.removeEventListener("submit", onSubmit);
      selectZfsPool(pool);
    } catch (err) {
      showError(body, err);
    }
  };
  form.addEventListener("submit", onSubmit);
  dlg.querySelector("[data-close]").onclick = () => { dlg.close(); form.removeEventListener("submit", onSubmit); };
}

async function selectZfsDataset(ds) {
  state.zfs.selectedDataset = ds;
  content.innerHTML = `<div class="empty-state">Loading snapshots&hellip;</div>`;
  try {
    const snaps = await api(`/api/zfs/snapshots?dataset=${encodeURIComponent(ds.name)}`);
    renderZfsSnapshots(ds, snaps || []);
  } catch (err) {
    content.innerHTML = "";
    showError(content, err);
  }
}

function renderZfsSnapshots(ds, snaps) {
  content.innerHTML = "";
  const toolbar = el("div", { class: "toolbar" }, [
    el("button", { class: "btn small", onclick: () => renderZfsDatasets(state.zfs.selected) }, "\u2190 Datasets"),
                     el("h1", {}, ds.name),
                     el("div", { class: "spacer" }),
                     el("button", { class: "btn primary", onclick: () => openZfsSnapshotDialog(ds) }, "+ New snapshot"),
  ]);
  content.appendChild(toolbar);

  if (!snaps.length) {
    content.appendChild(el("div", { class: "empty-state" }, "No snapshots yet for this dataset."));
    return;
  }

  const table = el("table", {}, [
    el("thead", {}, el("tr", {}, [
      el("th", {}, "Snapshot"), el("th", {}, "Used"), el("th", {}, "Referenced"), el("th", {}, "Created"), el("th", {}, ""),
    ])),
  ]);
  const tbody = el("tbody");
  for (const s of snaps.sort((a, b) => b.creation - a.creation)) {
    tbody.appendChild(el("tr", {}, [
      el("td", { class: "path" }, "@" + s.snap),
                         el("td", {}, formatBytes(s.used)),
                         el("td", {}, formatBytes(s.refer)),
                         el("td", {}, formatDate(s.creation)),
                         el("td", {}, el("div", { class: "row-actions" }, [
                           el("button", { class: "btn small", onclick: () => openRenameDialog({
                             kind: "zfs-snapshot", label: s.name, oldValue: s.snap,
                             onConfirm: async (newSnapName) => {
                               await api("/api/zfs/snapshots/rename", { method: "POST", body: JSON.stringify({ oldName: s.name, newName: `${s.dataset}@${newSnapName}` }) });
                               selectZfsDataset(ds);
                             },
                           }) }, "Rename"),
                           el("button", { class: "btn small danger", onclick: async () => {
                             if (!confirm(`Destroy snapshot ${s.name}? This cannot be undone.`)) return;
                             try {
                               await api("/api/zfs/snapshots", { method: "DELETE", body: JSON.stringify({ name: s.name }) });
                               selectZfsDataset(ds);
                             } catch (err) { showError(content, err); }
                           } }, "Delete"),
                         ])),
    ]));
  }
  table.appendChild(tbody);
  content.appendChild(table);
}

function openZfsSnapshotDialog(preselectedDataset) {
  const dlg = document.getElementById("dlg-snapshot");
  const body = document.getElementById("dlg-snapshot-body");
  document.getElementById("dlg-snapshot-title").textContent = "New ZFS snapshot";
  body.innerHTML = "";

  const dsSelect = el("select");
  dsSelect.style.cssText = "width:100%;background:var(--bg);border:1px solid var(--border);color:var(--text);padding:8px 10px;border-radius:6px;font-family:var(--mono);font-size:12.5px;";
  for (const ds of state.zfs.datasets) dsSelect.appendChild(el("option", { value: ds.name }, ds.name));
  if (preselectedDataset) dsSelect.value = preselectedDataset.name;

  const now = new Date();
  const defaultName = `manual-${now.toISOString().slice(0, 19).replace(/[:T]/g, "-")}`;
  const nameInput = el("input", { type: "text", value: defaultName });
  const recCheckbox = el("input", { type: "checkbox", id: "rec-check" });

  body.appendChild(el("div", { class: "field" }, [el("label", {}, "Dataset"), dsSelect]));
  body.appendChild(el("div", { class: "field" }, [el("label", {}, "Snapshot name"), nameInput]));
  body.appendChild(el("div", { class: "field checkbox" }, [recCheckbox, el("label", { for: "rec-check" }, "Recursive (include child datasets)")]));

  dlg.showModal();
  const form = dlg.querySelector("form");
  const onSubmit = async (e) => {
    e.preventDefault();
    if (!nameInput.value.trim()) { nameInput.focus(); return; }
    try {
      await api("/api/zfs/snapshots", {
        method: "POST",
        body: JSON.stringify({ dataset: dsSelect.value, name: nameInput.value.trim(), recursive: recCheckbox.checked }),
      });
      dlg.close();
      form.removeEventListener("submit", onSubmit);
      const ds = state.zfs.datasets.find((d) => d.name === dsSelect.value);
      if (state.zfs.selectedDataset) selectZfsDataset(state.zfs.selectedDataset);
      else renderZfsDatasets(state.zfs.selected);
    } catch (err) {
      showError(body, err);
    }
  };
  form.addEventListener("submit", onSubmit);
  dlg.querySelector("[data-close]").onclick = () => { dlg.close(); form.removeEventListener("submit", onSubmit); };
}

/* ---------------- shared rename dialog ---------------- */

function openRenameDialog({ label, oldValue, onConfirm }) {
  const dlg = document.getElementById("dlg-rename");
  const body = document.getElementById("dlg-rename-body");
  body.innerHTML = "";
  const input = el("input", { type: "text", value: oldValue });
  body.appendChild(el("div", { class: "field" }, [el("label", {}, label), input]));

  dlg.showModal();
  const form = dlg.querySelector("form");
  const onSubmit = async (e) => {
    e.preventDefault();
    try {
      await onConfirm(input.value.trim());
      dlg.close();
      form.removeEventListener("submit", onSubmit);
    } catch (err) {
      showError(body, err);
    }
  };
  form.addEventListener("submit", onSubmit);
  dlg.querySelector("[data-close]").onclick = () => { dlg.close(); form.removeEventListener("submit", onSubmit); };
}

/* ---------------- convert folder dialog ---------------- */
// Browse folders under root and turn one into a subvolume/dataset.
// nested=false (zfs) only offers folders directly in root.

function openConvertDialog({ what, root, nested, list, convert, done }) {
  const dlg = document.getElementById("dlg-convert");
  const body = document.getElementById("dlg-convert-body");
  document.getElementById("dlg-convert-title").textContent = `Convert folder to ${what}`;
  dlg.querySelector("[data-close]").onclick = () => dlg.close();
  dlg.showModal();
  let busy = false;

  async function show(rel) {
    body.innerHTML = `<div class="empty-state">Loading&hellip;</div>`;
    let folders;
    try { folders = await list(rel); } catch (err) { body.innerHTML = ""; showError(body, err); return; }
    body.innerHTML = "";
    body.appendChild(el("div", { class: "hint" },
      `Copies the folder into a new ${what} of the same name, then removes the old folder. ` +
      `Stop Docker containers, VMs and shares using it first.`));
    const crumbs = el("div", { class: "path" }, root + (rel ? "/" + rel : ""));
    body.appendChild(crumbs);
    const rows = el("tbody");
    if (rel) {
      rows.appendChild(el("tr", {}, [el("td", {}, el("button", { class: "btn small", onclick: () => show(rel.split("/").slice(0, -1).join("/")) }, "\u2191 Up")), el("td")]));
    }
    for (const f of folders || []) {
      const sub = rel ? `${rel}/${f.name}` : f.name;
      rows.appendChild(el("tr", {}, [
        el("td", { class: "path" }, nested
          ? el("a", { href: "#", onclick: (e) => { e.preventDefault(); show(sub); } }, f.name + "/")
          : f.name + "/"),
        el("td", {}, f.mount
          ? el("span", { class: "badge" }, `already a ${what}`)
          : el("button", { class: "btn small primary", onclick: async (e) => {
              if (busy) return;
              if (!confirm(`Convert ${root}/${sub} to a ${what}?\n\nThe data is copied into the new ${what}, then the old folder is deleted. Make sure nothing is using it.`)) return;
              busy = true;
              e.target.textContent = "Converting\u2026";
              try {
                await convert(sub);
                busy = false;
                dlg.close();
                done();
              } catch (err) {
                busy = false;
                e.target.textContent = "Convert";
                showError(body, err);
              }
            } }, "Convert")),
      ]));
    }
    if (!(folders || []).length) rows.appendChild(el("tr", {}, el("td", { class: "empty-state" }, "No folders here.")));
    body.appendChild(el("table", {}, rows));
  }
  show("");
}

/* ---------------- shared properties dialog ---------------- */
// kind is "btrfs" (target = absolute subvolume path) or "zfs"
// (target = full dataset name). Both back ends expose the same three
// verbs -- list, set, and (zfs only) inherit -- just under different
// endpoints and payload shapes, so this one function drives both.

async function openPropertiesDialog({ kind, target, label }) {
  const dlg = document.getElementById("dlg-properties");
  const listEl = document.getElementById("dlg-properties-list");
  const filterEl = document.getElementById("dlg-properties-filter");
  document.getElementById("dlg-properties-title").textContent = `Properties \u2014 ${label}`;
  filterEl.value = "";
  listEl.innerHTML = `<div class="empty-state">Loading&hellip;</div>`;
  dlg.showModal();
  dlg.querySelector("[data-close]").onclick = () => dlg.close();

  let props = [];
  async function reload() {
    props = kind === "btrfs" ? await api(`/api/btrfs/properties?path=${encodeURIComponent(target)}`)
      : kind === "zpool" ? await api(`/api/zfs/pool-properties?pool=${encodeURIComponent(target)}`)
      : await api(`/api/zfs/properties?name=${encodeURIComponent(target)}`);
    render();
  }

  function render() {
    const q = filterEl.value.trim().toLowerCase();
    const filtered = (props || []).filter((p) => !q || p.name.toLowerCase().includes(q));
    listEl.innerHTML = "";
    if (!filtered.length) {
      listEl.appendChild(el("div", { class: "empty-state" }, "No properties match."));
      return;
    }
    for (const p of filtered) {
      listEl.appendChild(renderPropRow(p));
    }
  }

  function renderPropRow(p) {
    const editable = kind === "btrfs" ? true : !!p.editable;
    const row = el("div", { class: "prop-row" }, [
      el("div", { class: "prop-name" }, [
        p.name,
         p.description ? el("span", { class: "desc" }, `${p.description} (${p.type})`) : null,
      ]),
      el("div", { class: "prop-value" }, p.value || "\u2013"),
                   el("div", { class: "prop-actions" }),
    ]);
    // zfs rows get a third column's worth of context (source); btrfs rows
    // don't have the concept, so we fold it into the value column via CSS
    // grid instead of adding an empty column everywhere.
    if (kind !== "btrfs") {
      row.children[1].appendChild(el("span", { class: "prop-source" }, ` (${p.source})`));
    }
    const actions = row.querySelector(".prop-actions");
    if (editable) {
      actions.appendChild(el("button", { class: "btn small", onclick: () => startEdit(row, p) }, "Edit"));
    }
    if (kind === "zfs" && p.source === "local") {
      actions.appendChild(el("button", { class: "btn small", onclick: async () => {
        try {
          await api("/api/zfs/properties/inherit", { method: "POST", body: JSON.stringify({ name: target, property: p.name, recursive: false }) });
          await reload();
        } catch (err) { showError(listEl, err); }
      } }, "Reset"));
    }
    return row;
  }

  function startEdit(row, p) {
    const valueCell = row.children[1];
    const current = p.value === "-" ? "" : p.value;
    let input = el("input", { type: "text", class: "prop-edit-input", value: current });
    valueCell.innerHTML = "";
    if (p.choices && p.choices.length) {
      // Dropdown of common values; "custom…" switches to free text.
      const opts = [...new Set([current, ...p.choices])];
      const sel = el("select", { class: "prop-edit-input" },
        [...opts.map((c) => el("option", { value: c }, c === "" ? "(unset)" : c)), el("option", { value: "\u0000" }, "custom\u2026")]);
      sel.value = current;
      sel.onchange = () => {
        if (sel.value !== "\u0000") return;
        sel.replaceWith(input);
        input.focus();
      };
      valueCell.appendChild(sel);
      const textInput = input;
      input = { get value() { return sel.isConnected ? sel.value : textInput.value; } };
      sel.focus();
    } else {
      valueCell.appendChild(input);
      input.focus();
    }
    const actions = row.querySelector(".prop-actions");
    actions.innerHTML = "";
    actions.appendChild(el("button", { class: "btn small primary", onclick: async () => {
      try {
        if (kind === "btrfs") {
          await api("/api/btrfs/properties", { method: "POST", body: JSON.stringify({ path: target, type: p.type, name: p.name, value: input.value }) });
        } else if (kind === "zpool") {
          await api("/api/zfs/pool-properties", { method: "POST", body: JSON.stringify({ pool: target, property: p.name, value: input.value }) });
        } else {
          await api("/api/zfs/properties", { method: "POST", body: JSON.stringify({ name: target, property: p.name, value: input.value }) });
        }
        await reload();
      } catch (err) { showError(listEl, err); }
    } }, "Save"));
    actions.appendChild(el("button", { class: "btn small", onclick: () => render() }, "Cancel"));
  }

  filterEl.oninput = render;
  await reload();
}

/* ---------------- boot ---------------- */

(async function boot() {
  try {
    await api("/api/healthz");
    statusEl.textContent = "connected";
  } catch {
    statusEl.textContent = "not connected";
  }
  refreshSidebar();
})();
