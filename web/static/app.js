"use strict";

// Inside Unraid (ui.php) calls go through Unraid's login via api.php,
// with Unraid's csrf token; on the LAN port they go straight to snapmgr.
const PROXY = document.querySelector('meta[name="snapmgr-proxy"]')?.content;
const CSRF = document.querySelector('meta[name="snapmgr-csrf"]')?.content || "";
// Inside Unraid the page already has a title: drop our header.
if (PROXY) document.querySelector("header.topbar")?.remove();

async function api(path, opts = {}) {
  const method = (opts.method || "GET").toUpperCase();
  const res = !PROXY
    ? await fetch(path, { ...opts, headers: { "Content-Type": "application/json", ...(opts.headers || {}) } })
    : method === "GET"
      ? await fetch(PROXY + "?path=" + encodeURIComponent(path), { headers: { "X-Snapmgr-Csrf": CSRF } })
      : await fetch(PROXY, { method: "POST", headers: { "X-Snapmgr-Csrf": CSRF },
          body: new URLSearchParams({ csrf_token: CSRF, method, path, body: opts.body || "" }) });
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

// ask shows our own confirm window and resolves true (OK) or false.
// opts: title, ok (button label), danger (red OK, Cancel focused), cancel
// (label, or null for a message with just OK).
function ask(message, { title = "Are you sure?", ok = "OK", danger = false, cancel = "Cancel" } = {}) {
  return new Promise((resolve) => {
    const dlg = document.getElementById("dlg-ask");
    const okBtn = document.getElementById("dlg-ask-ok");
    const cancelBtn = document.getElementById("dlg-ask-cancel");
    document.getElementById("dlg-ask-title").textContent = title;
    document.getElementById("dlg-ask-body").textContent = message;
    okBtn.textContent = ok;
    okBtn.className = "btn " + (danger ? "danger" : "primary");
    cancelBtn.textContent = cancel || "";
    cancelBtn.hidden = !cancel;
    const done = (v) => { dlg.close(); resolve(v); };
    okBtn.onclick = () => done(true);
    cancelBtn.onclick = () => done(false);
    dlg.oncancel = (e) => { e.preventDefault(); done(false); }; // Esc
    dlg.showModal();
    (danger && cancel ? cancelBtn : okBtn).focus();
  });
}

// note shows a short message at the bottom of the page for a few seconds
// (no popup: only destructive actions ask first).
function note(message, seconds = 5) {
  const t = el("div", { class: "toast" }, message);
  document.body.appendChild(t);
  setTimeout(() => t.classList.add("gone"), seconds * 1000);
  setTimeout(() => t.remove(), seconds * 1000 + 400);
}

function showError(container, err) {
  container.prepend(el("div", { class: "error-banner" }, `\u26a0 ${err.message || err}`));
}

/* ---------------- state ---------------- */

const state = {
  fsType: "btrfs",
  btrfs: { filesystems: [], selected: null },
  zfs: { pools: [], selected: null, datasets: [], snaps: new Map() },
};

const sidebar = document.getElementById("fs-list");
const sidebarLabel = document.getElementById("sidebar-label");
const content = document.getElementById("content");
const statusEl = document.getElementById("status") || document.createElement("div"); // gone inside Unraid

/* ---------------- tabs ---------------- */

document.querySelectorAll("nav.tabs button").forEach((btn) => {
  btn.addEventListener("click", () => {
    document.querySelectorAll("nav.tabs button").forEach((b) => b.classList.remove("active"));
    btn.classList.add("active");
    state.fsType = btn.dataset.fs;
    document.documentElement.style.setProperty(
      "--accent-current",
      state.fsType === "zfs" ? "var(--zfs)" : "var(--btrfs)"
    );
    refreshSidebar();
  });
});

/* ---------------- sidebar ---------------- */

async function refreshSidebar() {
  sidebar.innerHTML = "";
  content.innerHTML = `<div class="empty-state">Loading&hellip;</div>`;
  try {
    if (state.fsType === "settings") {
      sidebarLabel.textContent = "Settings";
      sidebar.appendChild(el("div", { class: "hint" },
        "Back up to a buddy's server, or let buddies back up to yours. Both sides run snapmgr."));
      await renderSettings();
    } else if (state.fsType === "buddies") {
      sidebarLabel.textContent = "Backups at buddies";
      const resp = await api("/api/settings");
      const dests = resp.settings.destinations || [];
      renderBuddySidebar(dests);
      if (dests.length) selectBuddy(dests[0], dests);
      else content.innerHTML = `<div class="empty-state">No buddies to send to yet. Add one in the Settings tab.</div>`;
    } else if (state.fsType === "jobs") {
      sidebarLabel.textContent = "Schedules";
      sidebar.appendChild(el("div", { class: "hint" },
        "Scheduled snapshots run every 15 minutes from cron, also when this web UI is stopped. " +
        "Only autosnap_* snapshots are ever pruned."));
      await renderJobs();
    } else if (state.fsType === "btrfs") {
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

/* ---------------- send one snapshot by hand ---------------- */

// SNAP_RE matches what can be sent (as the server checks it).
const SNAP_RE = /^(autosnap_\d{4}-\d\d-\d\d_\d\d[-:]\d\d[-:]\d\d_(frequent|hourly|daily|weekly|monthly|yearly)|manual_[A-Za-z0-9_:-]{1,100})$/;

// openSendDialog: src = { kind, mount, path, dataset, snap, label }.
async function openSendDialog(src) {
  const dlg = document.getElementById("dlg-send");
  const body = document.getElementById("dlg-send-body");
  const form = dlg.querySelector("form");
  document.getElementById("dlg-send-title").textContent = `Send ${src.snap}`;
  body.innerHTML = "";
  let dests = [];
  try { dests = (await api("/api/settings")).settings.destinations || []; } catch (err) { showError(body, err); }
  body.appendChild(el("div", { class: "hint" }, `From ${src.label}. It goes next to what schedules send there, and schedules never prune it.`));
  const dest = el("select", {}, [
    ...dests.map((d) => el("option", { value: d.name }, `Buddy: ${d.name} (${d.host})`)),
    el("option", { value: "" }, "A pool or disk on this server"),
  ]);
  const target = el("input", { type: "text", placeholder: src.kind === "zfs"
    ? "backup/" + src.dataset.split("/").pop() : "/mnt/disk2/backups/" + src.path.split("/").pop() });
  const targetRow = el("div", { class: "field" }, [el("label", {}, src.kind === "zfs" ? "Target dataset" : "Target folder (on btrfs)"), target]);
  const showTarget = () => { targetRow.style.display = dest.value ? "none" : ""; };
  dest.onchange = showTarget;
  body.appendChild(el("div", { class: "field" }, [el("label", {}, "Send to"), dest]));
  body.appendChild(targetRow);
  const output = el("pre", { class: "log" });
  output.style.display = "none";
  body.appendChild(output);
  showTarget();

  const request = (dryRun) => ({ kind: src.kind, mount: src.mount || "", path: src.path || "", dataset: src.dataset || "",
    snap: src.snap, dest: dest.value, target: dest.value ? "" : target.value.trim(), dryRun });
  document.getElementById("dlg-send-dry").onclick = async () => {
    output.style.display = "";
    output.textContent = "Checking\u2026";
    try { output.textContent = (await api("/api/send", { method: "POST", body: JSON.stringify(request(true)) })).output || "(no output)"; }
    catch (err) { output.textContent = String(err.message || err); }
  };
  const close = () => { dlg.close(); form.removeEventListener("submit", onSubmit); };
  const onSubmit = async (e) => {
    e.preventDefault();
    try {
      await api("/api/send", { method: "POST", body: JSON.stringify(request(false)) });
      close();
      note("Sending. Watch the log in the Schedules tab.");
    } catch (err) { showError(body, err); }
  };
  form.addEventListener("submit", onSubmit);
  dlg.querySelector("[data-close]").onclick = close;
  dlg.showModal();
}

// openRestoreElsewhere: the backup's original isn't on this server (e.g. a
// replaced disk). Pick a btrfs disk/pool + folder, or a zfs pool + dataset;
// the copy is named restore_... there and nothing existing is touched.
async function openRestoreElsewhere(d, backup, snap) {
  const dlg = document.getElementById("dlg-restore");
  const body = document.getElementById("dlg-restore-body");
  const form = dlg.querySelector("form");
  document.getElementById("dlg-restore-title").textContent = `Restore ${snap}`;
  body.innerHTML = "";
  let fss = [], pools = [];
  try {
    [fss, pools] = await Promise.all([api("/api/btrfs/filesystems"), api("/api/zfs/pools")]);
  } catch (err) { showError(body, err); }
  fss = (fss || []).filter((f) => !String(f.device || "").startsWith("/dev/loop"));
  pools = pools || [];
  const restoreName = "restore_" + snap.replace(/^(autosnap|manual)_/, "");
  const [first, ...rest] = backup.split("/");
  const where = el("select", {}, [
    ...fss.map((f) => el("option", { value: "btrfs:" + f.mountpoint }, `${f.mountpoint} (btrfs)`)),
    ...pools.map((p) => el("option", { value: "zfs:" + p.name }, `${p.name} (zfs)`)),
  ]);
  const same = fss.find((f) => f.mountpoint.split("/").pop() === first);
  if (same) where.value = "btrfs:" + same.mountpoint;
  else if (pools.some((p) => p.name === first)) where.value = "zfs:" + first;
  const name = el("input", { type: "text", value: rest.join("/") || first });
  const nameLabel = el("label", {});
  const result = el("div", { class: "hint" });
  const update = () => {
    const [kind, place] = where.value.split(/:(.*)/s);
    const n = name.value.trim().replace(/^\/+|\/+$/g, "");
    nameLabel.textContent = kind === "zfs" ? "Dataset" : "In folder";
    result.textContent = kind === "zfs"
      ? `Result: ${place}/${n}_${restoreName} (new dataset)`
      : `Result: ${place}/.snapshots/${n}/${restoreName}`;
  };
  where.onchange = update;
  name.oninput = update;
  body.appendChild(el("div", { class: "hint" }, `${backup} isn't on this server any more. Pick where the copy goes; nothing there is changed.`));
  if (!where.options.length) body.appendChild(el("div", { class: "hint" }, "No btrfs disks or zfs pools found here."));
  body.appendChild(el("div", { class: "field" }, [el("label", {}, "Put it on"), where]));
  body.appendChild(el("div", { class: "field" }, [nameLabel, name]));
  body.appendChild(result);
  update();

  const close = () => { dlg.close(); form.removeEventListener("submit", onSubmit); };
  const onSubmit = async (e) => {
    e.preventDefault();
    const [kind, place] = where.value.split(/:(.*)/s);
    const n = name.value.trim().replace(/^\/+|\/+$/g, "");
    if (!n) { name.focus(); return; }
    const req = { dest: d.name, kind, snap, name: backup, mount: "", path: "", dataset: "" };
    if (kind === "zfs") req.dataset = `${place}/${n}`; else { req.mount = place; req.path = n; }
    try {
      await api("/api/restore", { method: "POST", body: JSON.stringify(req) });
      close();
      note("Restoring. Watch the log in the Schedules tab.");
    } catch (err) { showError(body, err); }
  };
  form.addEventListener("submit", onSubmit);
  dlg.querySelector("[data-close]").onclick = close;
  dlg.showModal();
}

/* ---------------- buddies: what they store for us ---------------- */

let selectedBuddy = "";

function renderBuddySidebar(dests) {
  sidebar.innerHTML = "";
  for (const d of dests) {
    sidebar.appendChild(el("button", {
      class: "fs-card" + (d.name === selectedBuddy ? " active" : ""),
      onclick: () => selectBuddy(d, dests),
    }, [
      el("div", { class: "name" }, d.name),
      el("div", { class: "meta" }, d.host + (d.port ? `:${d.port}` : "")),
    ]));
  }
}

async function selectBuddy(d, dests) {
  selectedBuddy = d.name;
  renderBuddySidebar(dests);
  content.innerHTML = `<div class="empty-state">Asking ${d.name}&hellip;</div>`;
  let inv;
  try {
    inv = await api(`/api/buddies/inventory?dest=${encodeURIComponent(d.name)}`);
  } catch (err) {
    content.innerHTML = "";
    content.appendChild(el("div", { class: "toolbar" }, [el("h1", {}, d.name), el("div", { class: "spacer" }),
      el("button", { class: "btn", onclick: () => selectBuddy(d, dests) }, "Refresh")]));
    showError(content, err);
    return;
  }
  if (selectedBuddy !== d.name) return; // clicked another one meanwhile
  renderBuddyInventory(d, dests, inv);
}

function renderBuddyInventory(d, dests, inv) {
  content.innerHTML = "";
  const storeName = { zfs: "zfs datasets", btrfs: "btrfs snapshots", folder: "rsync folders (hardlinks)" }[inv.store] || inv.store;
  const quota = inv.quotaBytes ? `${formatBytes(inv.usedBytes)} of ${formatBytes(inv.quotaBytes)}` : `${formatBytes(inv.usedBytes)}, no quota`;
  content.appendChild(el("div", { class: "toolbar" }, [
    el("h1", {}, d.name), el("div", { class: "spacer" }),
    el("button", { class: "btn", onclick: () => selectBuddy(d, dests) }, "Refresh"),
  ]));
  const pct = inv.quotaBytes ? Math.min(100, Math.round((inv.usedBytes / inv.quotaBytes) * 100)) : 0;
  content.appendChild(el("div", { class: "hint" }, `Stored as ${storeName} \u00b7 ${quota}`));
  if (inv.quotaBytes) content.appendChild(el("div", { class: "usage-bar wide" }, el("div", { style: `width:${pct}%` })));
  if (!inv.items.length) {
    content.appendChild(el("div", { class: "empty-state" }, `Nothing stored at ${d.name} yet.`));
    return;
  }

  // One row per backup, by its full name (recon/test), A-Z.
  const root = { children: [...inv.items].sort((a, b) => a.name.localeCompare(b.name))
    .map((it) => ({ name: it.name, path: it.name, children: [], item: it })) };

  const open = treeState("buddy:" + d.name);
  const tbody = el("tbody");
  const restoreName = (snap) => "restore_" + snap.replace(/^(autosnap|manual)_/, "");
  const restore = async (src, snap) => {
    const to = src.kind === "zfs"
      ? `a new dataset ${src.dataset}_${restoreName(snap)}`
      : `${src.mount}/.snapshots/${src.path}/${restoreName(snap)}`;
    try {
      await api("/api/restore", { method: "POST", body: JSON.stringify({ dest: d.name, kind: src.kind,
        mount: src.mount || "", path: src.path || "", dataset: src.dataset || "", snap }) });
      note(`Restoring to ${to}. Watch the log in the Schedules tab.`, 8);
    } catch (err) { showError(content, err); }
  };
  const remove = async (name, snap) => {
    const what = snap ? `snapshot ${snap} of ${name}` : `the whole backup ${name} (all its snapshots)`;
    if (!await ask(`Delete ${what} on ${d.name}? This can't be undone.\n\n` +
      "If a schedule still sends it here, it comes back on the next run.", { title: "Delete at buddy", ok: "Delete", danger: true })) return;
    try {
      await api("/api/buddies/delete", { method: "POST", body: JSON.stringify({ dest: d.name, store: inv.store, name, snap: snap || "" }) });
      selectBuddy(d, dests);
    } catch (err) { showError(content, err); }
  };
  // autosnap_2026-12-14_14-42-12_daily -> "2026-12-14 14:42:12"
  const when = (snap) => {
    const m = snap.match(/^(?:autosnap|manual)_(\d{4}-\d\d-\d\d)_(\d\d)[-:](\d\d)[-:](\d\d)/);
    return m ? `${m[1]} ${m[2]}:${m[3]}:${m[4]}` : "";
  };
  const walk = (node, depth, parent) => {
    for (const child of node.children) {
      const it = child.item;
      const snaps = it ? [...it.snaps].sort((a, b) => when(b.name).localeCompare(when(a.name)) || b.name.localeCompare(a.name)) : [];
      const key = "n:" + child.path;
      const defOpen = false;
      const isOpen = open.get(key, defOpen);
      const count = el("span", { class: "tree-count" }, it ? `${snaps.length} snapshot${snaps.length === 1 ? "" : "s"}` : "");
      count.hidden = isOpen;
      const tr = treeRow({
        parent, depth, name: [child.name, count], muted: !it, title: child.path,
        expandable: child.children.length > 0 || snaps.length > 0, isOpen,
        onToggle: (row) => { open.flip(key, defOpen); setTreeOpen(row, !row._open); count.hidden = row._open; },
        cells: [it ? el("span", { class: "badge" }, "backup") : el("span", { class: "badge ro" }, "folder"), "", ""],
        actions: it ? el("div", { class: "row-actions" }, el("button", { class: "btn small danger", onclick: () => remove(child.path) }, "Delete backup")) : null,
      });
      tbody.appendChild(tr);
      walk(child, depth + 1, tr);
      const src = (inv.sources || {})[child.path];
      for (const sn of snaps) {
        tbody.appendChild(treeRow({
          parent: tr, depth: depth + 1, name: sn.name, title: `${child.path}/${sn.name}`,
          cells: [el("span", { class: "badge snapshot" }, "snapshot"), sn.used ? formatBytes(sn.used) : "\u2013", when(sn.name)],
          actions: el("div", { class: "row-actions" }, [
            el("button", { class: "btn small",
              title: src ? `Copy it back to ${src.label}` : "Original isn't on this server; you'll pick where it goes",
              onclick: () => (src ? restore(src, sn.name) : openRestoreElsewhere(d, child.path, sn.name)) }, "Restore"),
            el("button", { class: "btn small danger", onclick: () => remove(child.path, sn.name) }, "Delete"),
          ]),
        }));
      }
    }
  };
  walk(root, 0, null);
  content.appendChild(el("table", { class: "tree" }, [
    el("thead", {}, el("tr", {}, ["Name", "Type", "Used", "Taken", ""].map((h) => el("th", {}, h)))),
    tbody,
  ]));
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

// buildBtrfsTree nests subvolumes by their path from the top level, as
// they are on disk. Folders between subvolumes get their own rows.
function buildBtrfsTree(subs) {
  const root = { name: "", path: "", children: [], sv: null };
  const nodes = new Map([["", root]]);
  const nodeFor = (path) => {
    if (nodes.has(path)) return nodes.get(path);
    const parts = path.split("/");
    const parent = nodeFor(parts.slice(0, -1).join("/"));
    const n = { name: parts[parts.length - 1], path, children: [], sv: null };
    parent.children.push(n);
    nodes.set(path, n);
    return n;
  };
  for (const sv of subs) {
    // A received backup is a snapshot too, even a full one (no parent UUID).
    sv.isSnapshot = sv.isSnapshot || sv.received;
    nodeFor(sv.path).sv = sv;
  }
  // Snapshots newest first, everything else A-Z.
  const sortTree = (n) => {
    n.children.sort((a, b) => (a.sv?.isSnapshot && b.sv?.isSnapshot ? b.name.localeCompare(a.name) : a.name.localeCompare(b.name)));
    n.children.forEach(sortTree);
  };
  sortTree(root);
  // Below the top level, folders are listed by their path, not nested:
  // every folder that holds a snapshot or subvolume is one row
  // (recon/test/, recon/test2/), folders holding only folders get none.
  const flatten = (n) => {
    const out = [];
    const visit = (f, prefix) => {
      for (const k of f.children) {
        if (k.sv) {
          continue;
        }
        const name = prefix + k.name;
        if (k.children.some((c) => c.sv)) {
          out.push({ ...k, name, children: k.children.filter((c) => c.sv) });
        }
        visit(k, name + "/");
      }
    };
    visit(n, "");
    n.children = [...n.children.filter((c) => c.sv), ...out.sort((a, b) => a.name.localeCompare(b.name))];
    n.children.filter((c) => c.sv).forEach(flatten);
    out.forEach(flatten);
  };
  root.children.forEach(flatten);
  return root;
}

// treeState remembers which tree rows are open, per view, in the
// browser (localStorage), so it survives reloads. Rows start closed.
const TREE_KEY = "snapmgr.tree";
let treeOpen = {};
try { treeOpen = JSON.parse(localStorage.getItem(TREE_KEY) || "{}") || {}; } catch { treeOpen = {}; }
function treeState(view) {
  const m = (treeOpen[view] ||= {});
  const save = () => { try { localStorage.setItem(TREE_KEY, JSON.stringify(treeOpen)); } catch { /* private mode */ } };
  return {
    get: (key, def) => (key in m ? m[key] : def),
    flip: (key, def) => { m[key] = !(key in m ? m[key] : def); save(); },
    set: (key, v) => { m[key] = v; save(); },
  };
}

// treeRow is one row of a tree table: indented name with a +/- box, then
// extra cells, then actions. Rows are all built up front and hidden or
// shown in place, so the +/- can animate. A row registers with its parent
// row; onToggle(tr) runs on click and usually calls setTreeOpen.
function treeRow({ parent, depth, name, title, expandable, isOpen, onToggle, muted, cells, actions }) {
  const fold = expandable
    ? el("button", { type: "button", class: "fold", "aria-expanded": String(!!isOpen), title: "Show or hide" }, el("span", { class: "ch" }))
    : el("span", { class: "fold" });
  const nameEl = el("span", { class: "tree-name" + (muted ? " muted" : ""), title: title || "" }, name);
  const tr = el("tr", {}, [
    el("td", { class: "path" }, el("div", { class: "tree-cell", style: `padding-left:${depth * 20}px` }, [fold, nameEl])),
    ...(cells || []).map((c) => el("td", {}, c)),
    el("td", {}, actions || ""),
  ]);
  tr._kids = [];
  tr._open = !!isOpen;
  if (parent) {
    parent._kids.push(tr);
    tr.hidden = parent.hidden || !parent._open;
  }
  if (expandable) {
    const go = () => onToggle(tr);
    fold.onclick = go;
    nameEl.style.cursor = "pointer";
    nameEl.onclick = go;
  }
  return tr;
}

function setTreeOpen(tr, open) {
  tr._open = open;
  tr.querySelector(".fold").setAttribute("aria-expanded", String(open));
  const vis = (r) => r._kids.forEach((k) => { k.hidden = r.hidden || !r._open; vis(k); });
  vis(tr);
}

// sendButtonBtrfs: "Send to..." for our own snapshots in .snapshots/<path>/<snap>.
function sendButtonBtrfs(fs, sv) {
  if (!sv.isSnapshot || sv.received || !sv.path.startsWith(".snapshots/")) return null;
  const parts = sv.path.split("/");
  const snap = parts.pop();
  const path = parts.slice(1).join("/");
  if (!path) return null;
  const ok = SNAP_RE.test(snap);
  return el("button", { class: "btn small", disabled: ok ? null : "", title: ok ? "" : "Only autosnap_ and manual_ snapshots can be sent",
    onclick: () => openSendDialog({ kind: "btrfs", mount: fs.mountpoint, path, snap, label: `${fs.mountpoint} : /${path}` }) }, "Send to\u2026");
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

  const reload = () => selectBtrfsFilesystem(fs);
  const tree = buildBtrfsTree(subs);
  const tbody = el("tbody");
  const open = treeState("btrfs:" + fs.mountpoint);

  const svActions = (sv) => el("div", { class: "row-actions" }, [
    sv.isSnapshot || sv.path === ".snapshots" ? null : el("button", { class: "btn small primary", onclick: () => quickBtrfsSnapshot(fs, sv) }, "Snapshot"),
    sendButtonBtrfs(fs, sv),
    sv.isSnapshot && sv.path.startsWith(".snapshots/") && sv.path.split("/").length >= 3
      ? el("button", { class: "btn small", title: "Make a writable copy next to the original (nothing is replaced)", onclick: async () => {
        try {
          const r = await api("/api/restore-local", { method: "POST", body: JSON.stringify({ kind: "btrfs", mount: fs.mountpoint, snapPath: sv.path }) });
          note(`Restored to ${r.to} (writable).`, 8);
          reload();
        } catch (err) { showError(content, err); }
      } }, "Restore") : null,
    el("button", { class: "btn small", onclick: () => openPropertiesDialog({ kind: "btrfs", target: sv.absPath, label: "/" + sv.path }) }, "Properties"),
    sv.isSnapshot || sv.path === ".snapshots" ? null : el("button", { class: "btn small", onclick: async () => {
      try {
        await api("/api/btrfs/set-default", { method: "POST", body: JSON.stringify({ mount: fs.mountpoint, id: sv.id }) });
        reload();
      } catch (err) { showError(content, err); }
    } }, "Set default"),
    el("button", { class: "btn small", onclick: () => openRenameDialog({
      kind: "btrfs", label: "New path (from top level)", oldValue: sv.path,
      onConfirm: async (newRelPath) => {
        await api("/api/btrfs/rename", { method: "POST", body: JSON.stringify({ mount: fs.mountpoint, oldRelPath: sv.path, newRelPath }) });
        reload();
      },
    }) }, "Rename"),
    el("button", { class: "btn small danger", onclick: async () => {
      if (!await ask(`Delete ${sv.isSnapshot ? "snapshot" : "subvolume"} /${sv.path}? This can't be undone.`, { title: "Delete", ok: "Delete", danger: true })) return;
      try {
        await api("/api/btrfs/subvolumes", { method: "DELETE", body: JSON.stringify({ absPath: sv.absPath }) });
        reload();
      } catch (err) { showError(content, err); }
    } }, "Delete"),
  ]);

  // Count snapshots below a node, shown on collapsed rows.
  const countSnaps = (n) => n.children.reduce((c, k) => c + (k.sv?.isSnapshot ? 1 : 0) + countSnaps(k), 0);
  const walk = (node, depth, parent) => {
    for (const child of node.children) {
      const sv = child.sv;
      const expandable = child.children.length > 0;
      const key = "n:" + child.path;
      // Starts closed; what you open is remembered (treeState).
      const defOpen = false;
      const isOpen = open.get(key, defOpen);
      const n = expandable ? countSnaps(child) : 0;
      // The snapshot count shows while the row is closed.
      const count = el("span", { class: "tree-count" }, n ? `${n} snapshot${n === 1 ? "" : "s"}` : "");
      count.hidden = isOpen;
      const badge = !sv ? el("span", { class: "badge ro" }, "folder")
        : sv.isSnapshot ? el("span", { class: "badge snapshot", title: sv.received ? "Received from another server" : "" }, sv.received ? "received" : "snapshot")
        : el("span", { class: "badge" }, "subvolume");
      const tr = treeRow({
        parent, depth, name: [child.name, count],
        title: sv ? (sv.visiblePath || "/" + sv.path) : "/" + child.path,
        expandable, isOpen, onToggle: (row) => {
          open.flip(key, defOpen);
          setTreeOpen(row, !row._open);
          count.hidden = row._open;
        },
        muted: !sv,
        cells: [sv ? String(sv.id) : "", badge],
        actions: sv ? svActions(sv) : null,
      });
      tbody.appendChild(tr);
      walk(child, depth + 1, tr);
    }
  };
  walk(tree, 0, null);

  content.appendChild(el("table", { class: "tree" }, [
    el("thead", {}, el("tr", {}, [el("th", {}, "Name"), el("th", {}, "ID"), el("th", {}, "Type"), el("th", {}, "")])),
    tbody,
  ]));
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

// quickBtrfsSnapshot takes a read-only snapshot of sv into
// .snapshots/<path>/<timestamp> at the filesystem's top level.
async function quickBtrfsSnapshot(fs, sv) {
  try {
    await api("/api/btrfs/snapshots", {
      method: "POST",
      body: JSON.stringify({ mount: fs.mountpoint, sourceRelPath: sv.path, readOnly: true }),
    });
    selectBtrfsFilesystem(fs);
  } catch (err) {
    showError(content, err);
  }
}

/* ---------------- zfs content ---------------- */

async function selectZfsPool(pool) {
  state.zfs.selected = pool;
  state.zfs.snaps.clear();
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

  const reload = () => renderZfsDatasets(pool);
  const open = treeState("zfs:" + pool.name);
  const tbody = el("tbody");
  const datasets = [...state.zfs.datasets].sort((a, b) => a.name.localeCompare(b.name));

  const dsActions = (ds) => el("div", { class: "row-actions" }, [
    el("button", { class: "btn small primary", onclick: () => openZfsSnapshotDialog(ds) }, "Snapshot"),
    el("button", { class: "btn small", onclick: () => openConvertDialog({
      what: "dataset", root: ds.mountpoint, nested: false,
      list: () => api(`/api/zfs/folders?dataset=${encodeURIComponent(ds.name)}`),
      convert: (rel) => api("/api/zfs/convert", { method: "POST", body: JSON.stringify({ dataset: ds.name, folder: rel }) }),
      done: () => selectZfsPool(pool),
    }) }, "Convert folder"),
    el("button", { class: "btn small", onclick: () => openPropertiesDialog({ kind: "zfs", target: ds.name, label: ds.name }) }, "Properties"),
    el("button", { class: "btn small", onclick: () => openRenameDialog({
      kind: "zfs-dataset", label: ds.name, oldValue: ds.name,
      onConfirm: async (newName) => {
        await api("/api/zfs/datasets/rename", { method: "POST", body: JSON.stringify({ oldName: ds.name, newName }) });
        selectZfsPool(pool);
      },
    }) }, "Rename"),
    el("button", { class: "btn small danger", onclick: async () => {
      if (!await ask(`Destroy dataset ${ds.name}? This can't be undone.\n\nIt fails if the dataset has child datasets or snapshots.`, { title: "Destroy dataset", ok: "Destroy", danger: true })) return;
      try {
        await api("/api/zfs/datasets", { method: "DELETE", body: JSON.stringify({ name: ds.name }) });
        selectZfsPool(pool);
      } catch (err) { showError(content, err); }
    } }, "Delete"),
  ]);

  const snapActions = (ds, sn) => el("div", { class: "row-actions" }, [
    el("button", { class: "btn small", title: "Make a writable copy next to the dataset (a zfs clone; nothing is replaced)", onclick: async () => {
      try {
        const r = await api("/api/restore-local", { method: "POST", body: JSON.stringify({ kind: "zfs", snapshot: sn.name }) });
        note(`Restored to ${r.to} (writable clone). While it exists, ${sn.snap} can't be pruned.`, 10);
        selectZfsPool(pool);
      } catch (err) { showError(content, err); }
    } }, "Restore"),
    el("button", { class: "btn small", disabled: SNAP_RE.test(sn.snap) ? null : "",
      title: SNAP_RE.test(sn.snap) ? "" : "Only autosnap_ and manual_ snapshots can be sent (rename it first)",
      onclick: () => openSendDialog({ kind: "zfs", dataset: ds.name, snap: sn.snap, label: ds.name }) }, "Send to\u2026"),
    el("button", { class: "btn small", onclick: () => openRenameDialog({
      kind: "zfs-snapshot", label: sn.name, oldValue: sn.snap,
      onConfirm: async (newSnapName) => {
        await api("/api/zfs/snapshots/rename", { method: "POST", body: JSON.stringify({ oldName: sn.name, newName: `${sn.dataset}@${newSnapName}` }) });
        state.zfs.snaps.delete(ds.name);
        reload();
      },
    }) }, "Rename"),
    el("button", { class: "btn small danger", onclick: async () => {
      if (!await ask(`Destroy snapshot ${sn.name}? This can't be undone.`, { title: "Destroy snapshot", ok: "Destroy", danger: true })) return;
      try {
        await api("/api/zfs/snapshots", { method: "DELETE", body: JSON.stringify({ name: sn.name }) });
        state.zfs.snaps.delete(ds.name);
        reload();
      } catch (err) { showError(content, err); }
    } }, "Delete"),
  ]);

  // Each dataset is its own top-level row (cache, cache/data, ...).
  // Opening it shows its snapshots, loaded the first time.
  const addSnapRows = (row, ds) => {
    const snaps = state.zfs.snaps.get(ds.name);
    let after = row;
    const add = (r) => { after.after(r); after = r; };
    if (!snaps.length) add(treeRow({ parent: row, depth: 1, name: "no snapshots", muted: true, cells: ["", "", ""] }));
    for (const sn of snaps) {
      add(treeRow({ parent: row, depth: 1, name: "@" + sn.snap, title: sn.name,
        cells: [formatBytes(sn.used), formatBytes(sn.refer), formatDate(sn.creation)], actions: snapActions(ds, sn) }));
    }
  };
  for (const ds of datasets) {
    const key = "d:" + ds.name;
    const tr = treeRow({
      parent: null, depth: 0, name: ds.name, title: ds.mountpoint,
      expandable: true, isOpen: open.get(key, false),
      onToggle: async (row) => {
        const opening = !row._open;
        if (opening && !state.zfs.snaps.has(ds.name)) {
          try {
            const list = await api(`/api/zfs/snapshots?dataset=${encodeURIComponent(ds.name)}`);
            state.zfs.snaps.set(ds.name, (list || []).sort((a, b) => b.creation - a.creation));
          } catch (err) { showError(content, err); return; }
        }
        if (opening && !row._kids.length) {
          row._open = true; // so the new rows are built visible
          addSnapRows(row, ds);
        }
        open.set(key, opening);
        setTreeOpen(row, opening);
      },
      cells: [formatBytes(ds.used), formatBytes(ds.refer), el("span", { class: "path" }, ds.mountpoint)],
      actions: dsActions(ds),
    });
    tbody.appendChild(tr);
    if (state.zfs.snaps.has(ds.name)) addSnapRows(tr, ds);
    else if (tr._open) {
      // Open but not loaded yet: load it now.
      setTreeOpen(tr, false);
      tr.querySelector(".fold").click();
    }
  }

  content.appendChild(el("table", { class: "tree" }, [
    el("thead", {}, el("tr", {}, ["Dataset", "Used", "Referenced", "Mountpoint / created", ""].map((h) => el("th", {}, h)))),
    tbody,
  ]));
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
  // Local time, same style as btrfs manual snapshots: manual_2026-12-14_12-42-35
  const pad = (n) => String(n).padStart(2, "0");
  const defaultName = `manual_${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}_` +
    `${pad(now.getHours())}-${pad(now.getMinutes())}-${pad(now.getSeconds())}`;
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
      // Forget cached snapshot lists (a recursive snapshot touches children too).
      state.zfs.snaps.clear();
      renderZfsDatasets(state.zfs.selected);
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

/* ---------------- schedules (autosnap jobs) ---------------- */

/* ---------------- settings: destinations and buddies ---------------- */

async function renderSettings() {
  content.innerHTML = `<div class="empty-state">Loading&hellip;</div>`;
  let resp;
  try { resp = await api("/api/settings"); } catch (err) { content.innerHTML = ""; showError(content, err); return; }
  const s = resp.settings;
  content.innerHTML = "";
  content.appendChild(el("div", { class: "toolbar" }, [
    el("h1", {}, "Settings"),
    el("div", { class: "spacer" }),
    el("button", { class: "btn primary", onclick: () => save() }, "Save"),
  ]));
  const msg = el("div");
  content.appendChild(msg);

  // This server's key
  content.appendChild(el("div", { class: "settings-section" }, [
    el("h2", { class: "section" }, "This server's key"),
    el("div", { class: "hint" }, "Give this to a buddy so they can add you on their server."),
    el("pre", { class: "log key-box" }, resp.publicKey || resp.publicKeyError || ""),
    el("button", { class: "btn small", onclick: () => navigator.clipboard.writeText(resp.publicKey || "") }, "Copy"),
  ]));

  // Destinations: buddies we send to
  const destBody = el("tbody");
  const destRow = (d) => {
    const name = el("input", { type: "text", value: d.name || "", placeholder: "bob" });
    const host = el("input", { type: "text", value: d.host || "", placeholder: "bob.example.com or 100.64.0.5" });
    const port = el("input", { type: "number", value: d.port ? String(d.port) : "", placeholder: "22" });
    const result = el("div", { class: "hint" });
    const tr = el("tr", {}, [
      el("td", {}, name), el("td", {}, host), el("td", {}, port),
      el("td", {}, [el("div", { class: "row-actions" }, [
        el("button", { class: "btn small", onclick: async () => {
          result.textContent = "Testing\u2026 (save first if you changed anything)";
          try {
            const i = await api("/api/settings/test-destination", { method: "POST", body: JSON.stringify({ name: name.value.trim() }) });
            const offers = ["zfs", "btrfs", "folder"].filter((k) => i[k]).join(", ") || "nothing";
            const quota = i.quotaBytes ? formatBytes(i.quotaBytes) : "no limit";
            result.textContent = `OK. Offers: ${offers}. You use ${formatBytes(i.usedBytes)} of ${quota}.`;
          } catch (err) { result.textContent = String(err.message || err); }
        } }, "Test"),
        el("button", { class: "btn small danger", onclick: () => tr.remove() }, "Remove"),
      ]), result]),
    ]);
    tr.read = () => ({ name: name.value.trim(), host: host.value.trim(), port: parseInt(port.value, 10) || 0 });
    return tr;
  };
  for (const d of s.destinations) destBody.appendChild(destRow(d));
  content.appendChild(el("div", { class: "settings-section" }, [
    el("h2", { class: "section" }, "Send to (your buddies' servers)"),
    el("div", { class: "hint" }, "We log in as root with this server's key. The buddy must add that key on their side first."),
    el("table", {}, [el("thead", {}, el("tr", {}, ["Name", "Host", "SSH port", ""].map((h) => el("th", {}, h)))), destBody]),
    el("button", { class: "btn small", onclick: () => destBody.appendChild(destRow({})) }, "+ Add destination"),
  ]));

  // Receive: buddies that send to us
  const rcv = s.receive;
  const enabled = el("input", { type: "checkbox" });
  enabled.checked = !!rcv.enabled;
  const buddyBody = el("tbody");
  const buddyRow = (b) => {
    const name = el("input", { type: "text", value: b.name || "", placeholder: "alice" });
    const key = el("textarea", { placeholder: "ssh-ed25519 AAAA\u2026 snapmgr@theirserver" });
    key.value = b.key || "";
    const quota = el("input", { type: "number", min: "0", value: String(b.quotaGB || 0) });
    const type = el("select", {}, [
      el("option", { value: "zfs" }, "zfs"),
      el("option", { value: "btrfs" }, "btrfs"),
      el("option", { value: "rsync" }, "rsync"),
    ]);
    type.value = b.type || "zfs";
    const location = el("input", { type: "text", value: b.location || "" });
    const typeHint = el("div", { class: "hint" });
    const placeholders = {
      zfs: ["tank/backups/NAME", "Dataset. Native zfs sends; others rsync in + zfs snapshots."],
      btrfs: ["/mnt/cache/backups/NAME", "Folder on btrfs. Native btrfs sends; others rsync in + btrfs snapshots."],
      rsync: ["/mnt/disk3/backups/NAME", "Folder on any filesystem. rsync with hardlink copies."],
    };
    const updateType = () => {
      const [ph, hint] = placeholders[type.value];
      location.placeholder = ph.replace("NAME", name.value.trim() || "name");
      typeHint.textContent = hint;
    };
    type.onchange = updateType;
    name.addEventListener("input", updateType);
    updateType();
    const on = el("input", { type: "checkbox" });
    on.checked = b.enabled !== false;
    const used = resp.usage && resp.usage[b.name] !== undefined ? formatBytes(resp.usage[b.name]) : "\u2013";
    const tr = el("tr", {}, [
      el("td", {}, name), el("td", {}, key),
      el("td", {}, [type, location, typeHint]),
      el("td", {}, [quota, el("div", { class: "hint" }, `used ${used}`)]),
      el("td", {}, on),
      el("td", {}, el("button", { class: "btn small danger", onclick: () => tr.remove() }, "Remove")),
    ]);
    tr.read = () => ({ name: name.value.trim(), key: key.value.trim(), quotaGB: parseInt(quota.value, 10) || 0,
      enabled: on.checked, type: type.value, location: location.value.trim() });
    return tr;
  };
  for (const b of rcv.buddies) buddyBody.appendChild(buddyRow(b));
  content.appendChild(el("div", { class: "settings-section" }, [
    el("h2", { class: "section" }, "Receive from buddies"),
    el("div", { class: "field checkbox" }, [enabled, el("label", {}, "Accept backups from the buddies below")]),
    el("div", { class: "hint" }, "Each buddy gets their own place. Encrypted zfs datasets stay encrypted on a zfs location."),
    el("table", {}, [el("thead", {}, el("tr", {}, ["Buddy", "Their key", "Store as / at", "Quota (GB, 0 = none)", "On", ""].map((h) => el("th", {}, h)))), buddyBody]),
    el("button", { class: "btn small", onclick: () => buddyBody.appendChild(buddyRow({})) }, "+ Add buddy"),
  ]));

  async function save() {
    const body = {
      destinations: [...destBody.children].map((tr) => tr.read()).filter((d) => d.name || d.host),
      receive: {
        enabled: enabled.checked,
        buddies: [...buddyBody.children].map((tr) => tr.read()).filter((b) => b.name || b.key),
      },
    };
    msg.innerHTML = "";
    try {
      await api("/api/settings", { method: "PUT", body: JSON.stringify(body) });
      const warn = !body.receive.enabled && body.receive.buddies.length
        ? " Receiving is off, so these buddies can't connect yet." : "";
      msg.appendChild(el("div", { class: "hint" }, "Saved." + warn));
    } catch (err) { showError(msg, err); }
  }
}

const PERIODS = ["frequent", "hourly", "daily", "weekly", "monthly", "yearly"];
const jobKey = (j) => j.kind === "zfs" ? `zfs:${j.dataset}` : `btrfs:${j.mount}/${j.path}`;

function keepSummary(k) {
  // e.g. "4×15min 24h 7d 4w 3mo": count × unit, no clash between minutes and months.
  const short = { frequent: "×15min", hourly: "h", daily: "d", weekly: "w", monthly: "mo", yearly: "y" };
  const parts = PERIODS.filter((p) => k[p] > 0).map((p) => `${k[p]}${short[p]}`);
  return parts.length ? parts.join(" ") : "nothing";
}

async function renderJobs() {
  content.innerHTML = `<div class="empty-state">Loading&hellip;</div>`;
  let jobsResp, targetsResp;
  try {
    [jobsResp, targetsResp] = await Promise.all([api("/api/autosnap/jobs"), api("/api/autosnap/targets")]);
  } catch (err) { content.innerHTML = ""; showError(content, err); return; }
  const jobs = jobsResp.jobs || [];
  const byKey = new Map(jobs.map((j) => [jobKey(j), j]));

  // One row per subvolume/dataset, plus jobs whose target is gone.
  const rows = targetsResp.targets.map((t) => ({ target: t, job: byKey.get(jobKey(t)) }));
  const known = new Set(targetsResp.targets.map(jobKey));
  for (const j of jobs) if (!known.has(jobKey(j))) rows.push({ target: null, job: j });

  async function save(newJobs) {
    await api("/api/autosnap/jobs", { method: "PUT", body: JSON.stringify({ jobs: newJobs }) });
    renderJobs();
  }

  content.innerHTML = "";
  const output = el("pre", { class: "log" }, "");
  content.appendChild(el("div", { class: "toolbar" }, [
    el("h1", {}, "Snapshot schedules"),
    el("div", { class: "spacer" }),
    el("button", { class: "btn", onclick: async () => {
      output.textContent = "Dry run\u2026";
      try { output.textContent = (await api("/api/autosnap/run", { method: "POST", body: JSON.stringify({ dryRun: true }) })).output || "(no output)"; }
      catch (err) { output.textContent = String(err.message || err); }
    } }, "Dry run"),
    el("button", { class: "btn primary", onclick: async () => {
      try {
        await api("/api/autosnap/run", { method: "POST", body: JSON.stringify({ dryRun: false }) });
        output.textContent = "Started. Refresh the log below in a moment.";
      } catch (err) { showError(content, err); }
    } }, "Run now"),
  ]));
  for (const e of targetsResp.errors || []) showError(content, new Error(e));

  const tbody = el("tbody");
  for (const { target, job } of rows) {
    const j = job || { kind: target.kind, mount: target.mount || "", path: target.path || "", dataset: target.dataset || "",
      enabled: false, recursive: false, keep: { ...jobsResp.defaultKeep },
      replicate: { enabled: false, dest: "", target: "", prune: false } };
    const repl = j.replicate && j.replicate.enabled
      ? `\u2192 ${j.replicate.dest ? "buddy " + j.replicate.dest : j.replicate.target}` : "\u2013";
    tbody.appendChild(el("tr", {}, [
      el("td", { class: "path" }, [
        target ? target.label : (j.kind === "zfs" ? j.dataset : `${j.mount} : /${j.path}`),
        target ? null : el("span", { class: "badge unreachable" }, "missing"),
      ]),
      el("td", {}, el("span", { class: "badge" }, j.kind)),
      el("td", {}, job && job.enabled ? el("span", { class: "badge snapshot" }, "on") : el("span", { class: "badge ro" }, "off")),
      el("td", {}, job ? keepSummary(j.keep) : "\u2013"),
      el("td", { class: "path" }, job ? repl : "\u2013"),
      el("td", {}, el("div", { class: "row-actions" }, [
        el("button", { class: "btn small", onclick: () => openJobDialog(j, jobsResp.destinations || [], async (updated) => {
          const others = jobs.filter((x) => jobKey(x) !== jobKey(j));
          await save([...others, updated]);
        }) }, job ? "Edit" : "Set up"),
        job ? el("button", { class: "btn small", title: "Run this job now (even if it's off)", onclick: async () => {
          const name = j.kind === "zfs" ? `zfs:${j.dataset}` : `btrfs:${j.mount.replace(/\/$/, "")}/${j.path}`;
          try {
            await api("/api/autosnap/run", { method: "POST", body: JSON.stringify({ dryRun: false, job: name }) });
            output.textContent = `Started ${name}. Refresh the log below in a moment.`;
          } catch (err) { showError(content, err); }
        } }, "Run now") : null,
        job ? el("button", { class: "btn small danger", onclick: async () => {
          if (!await ask(`Remove the schedule for ${jobKey(j)}? Existing snapshots stay.`, { title: "Remove schedule", ok: "Remove", danger: true })) return;
          try { await save(jobs.filter((x) => jobKey(x) !== jobKey(j))); } catch (err) { showError(content, err); }
        } }, "Remove") : null,
      ])),
    ]));
  }
  content.appendChild(el("table", {}, [
    el("thead", {}, el("tr", {}, ["Subvolume / dataset", "Type", "Schedule", "Keep", "Replicate to", ""].map((h) => el("th", {}, h)))),
    tbody,
  ]));

  content.appendChild(el("h2", { class: "section" }, "Output"));
  content.appendChild(output);
  content.appendChild(el("h2", { class: "section" }, [
    "Log ",
    el("button", { class: "btn small", onclick: () => loadLog() }, "Refresh"),
  ]));
  const logEl = el("pre", { class: "log" }, "");
  content.appendChild(logEl);
  async function loadLog() {
    try {
      const r = await api("/api/autosnap/log?lines=200");
      logEl.textContent = r.log || "(empty: no runs yet)";
      logEl.scrollTop = logEl.scrollHeight;
    } catch (err) { logEl.textContent = String(err.message || err); }
  }
  loadLog();
}

function openJobDialog(job, destinations, onSave) {
  const dlg = document.getElementById("dlg-job");
  const body = document.getElementById("dlg-job-body");
  const form = dlg.querySelector("form");
  document.getElementById("dlg-job-title").textContent =
    `Schedule \u2014 ${job.kind === "zfs" ? job.dataset : job.mount + " : /" + job.path}`;
  body.innerHTML = "";

  const checkbox = (label, checked) => {
    const input = el("input", { type: "checkbox" });
    input.checked = !!checked;
    return [el("div", { class: "field checkbox" }, [input, el("label", {}, label)]), input];
  };
  const text = (label, value, placeholder) => {
    const input = el("input", { type: "text", value: value || "", placeholder: placeholder || "" });
    return [el("div", { class: "field" }, [el("label", {}, label), input]), input];
  };

  const [enabledRow, enabled] = checkbox("Enabled", job.enabled);
  body.appendChild(enabledRow);

  const keepInputs = {};
  body.appendChild(el("div", { class: "hint" }, "How many to keep of each. 0 = don't take any (and prune existing ones of that kind)."));
  body.appendChild(el("div", { class: "keep-grid" }, PERIODS.map((p) => {
    const input = el("input", { type: "number", min: "0", max: "10000", value: String(job.keep[p] || 0) });
    keepInputs[p] = input;
    return el("div", { class: "field" }, [el("label", {}, p === "frequent" ? "15 min" : p), input]);
  })));

  let recursive = null;
  if (job.kind === "zfs") {
    const [row, input] = checkbox("Include child datasets (zfs snapshot -r)", job.recursive);
    body.appendChild(row);
    recursive = input;
  }

  const rep = job.replicate || {};
  body.appendChild(el("h2", { class: "section" }, "Replication"));
  const [repRow, repEnabled] = checkbox("Send snapshots to another pool, disk or server", rep.enabled);
  body.appendChild(repRow);
  const dest = el("select", {}, [
    el("option", { value: "" }, "A pool or disk on this server"),
    ...destinations.map((d) => el("option", { value: d.name }, `Buddy: ${d.name} (${d.host})`)),
  ]);
  dest.value = rep.dest || "";
  const destRow = el("div", { class: "field" }, [el("label", {}, "Send to"), dest]);
  const [targetRow, target] = job.kind === "zfs"
    ? text("Target dataset", rep.target, "backup/" + job.dataset.split("/").pop())
    : text("Target folder (on a btrfs filesystem)", rep.target, "/mnt/disk2/backups/" + job.path.split("/").pop());
  const [pruneRow, prune] = checkbox("Prune the target with the same keep counts", rep.prune);
  const buddyHint = el("div", { class: "hint" },
    "The buddy decides where it's stored. Add buddies in the Settings tab.");
  const repFields = el("div", { class: "dialog-body", style: "padding:0" }, [destRow, targetRow, buddyHint, pruneRow]);
  const showTarget = () => {
    targetRow.style.display = dest.value ? "none" : "";
    buddyHint.style.display = dest.value ? "" : "none";
  };
  dest.onchange = showTarget;
  showTarget();
  body.appendChild(repFields);
  const toggle = () => { repFields.style.display = repEnabled.checked ? "" : "none"; };
  repEnabled.onchange = toggle;
  toggle();

  dlg.showModal();
  const onSubmit = async (e) => {
    e.preventDefault();
    const keep = {};
    for (const p of PERIODS) keep[p] = Math.max(0, parseInt(keepInputs[p].value, 10) || 0);
    const updated = {
      kind: job.kind, mount: job.mount || "", path: job.path || "", dataset: job.dataset || "",
      recursive: recursive ? recursive.checked : false,
      enabled: enabled.checked, keep,
      replicate: {
        enabled: repEnabled.checked, dest: dest.value,
        target: dest.value ? "" : target.value.trim(), prune: prune.checked,
      },
    };
    try {
      await onSave(updated);
      dlg.close();
      form.removeEventListener("submit", onSubmit);
    } catch (err) { showError(body, err); }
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
      `Copies the folder into a new ${what} of the same name. The original is kept as <name>.snapmgr-old for you to delete. ` +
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
              busy = true;
              e.target.textContent = "Converting\u2026";
              try {
                const res = await convert(sub);
                busy = false;
                dlg.close();
                note(`Converted. The original is kept at ${res.old}: check the new ${what}, then delete that folder.`, 12);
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
      // Fixed set: dropdown only. Open (sizes, paths): "custom…" switches
      // to free text. The current value is always kept as an option.
      const opts = [...new Set([current, ...p.choices])];
      const sel = el("select", { class: "prop-edit-input" },
        [...opts.map((c) => el("option", { value: c }, c === "" ? "(unset)" : c)),
         p.open ? el("option", { value: "\u0000" }, "custom\u2026") : null]);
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
