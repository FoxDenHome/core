// The web UI's script (index.html). CMakeLists.txt type-strips it with
// esbuild and embeds it in the firmware; web.c serves it as /app.js and
// answers the /api/ calls below.

interface Entry {
  name: string;
  dir: boolean;
  size: number;
  mtime: number;
}

interface Listing {
  path: string;
  entries: Entry[];
}

interface Me {
  user: string;
  version: string;
  free?: number;
  total?: number;
}

type SortKey = "name" | "mtime" | "size";

// ---- Checking what the device sends ------------------------------------------------------

function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

function isEntry(v: unknown): v is Entry {
  return (
    isRecord(v) &&
    typeof v.name === "string" &&
    typeof v.dir === "boolean" &&
    typeof v.size === "number" &&
    typeof v.mtime === "number"
  );
}

function isListing(v: unknown): v is Listing {
  return isRecord(v) && typeof v.path === "string" && Array.isArray(v.entries) && v.entries.every(isEntry);
}

function isMe(v: unknown): v is Me {
  return (
    isRecord(v) &&
    typeof v.user === "string" &&
    typeof v.version === "string" &&
    (v.free === undefined || typeof v.free === "number") &&
    (v.total === undefined || typeof v.total === "number")
  );
}

function errorText(v: unknown, status: number): string {
  return isRecord(v) && typeof v.error === "string" ? v.error : `HTTP ${status}`;
}

// ---- Elements ------------------------------------------------------------------------------

function el<T extends HTMLElement>(id: string, type: new () => T): T {
  const e = document.getElementById(id);
  if (!(e instanceof type)) throw new Error(`#${id} is missing`);
  return e;
}

const filesBody = el("files", HTMLTableSectionElement);
const crumbs = el("crumbs", HTMLSpanElement);
const statusLine = el("status", HTMLParagraphElement);
const who = el("who", HTMLSpanElement);
const emptyNote = el("empty", HTMLParagraphElement);
const errorLine = el("error", HTMLParagraphElement);
const transfers = el("transfers", HTMLDivElement);
const uploadInput = el("upload-input", HTMLInputElement);
const drop = el("drop", HTMLDivElement);
const dialog = el("dialog", HTMLDialogElement);
const dialogTitle = el("dialog-title", HTMLHeadingElement);
const dialogText = el("dialog-text", HTMLParagraphElement);
const dialogLabel = el("dialog-label", HTMLLabelElement);
const dialogInput = el("dialog-input", HTMLInputElement);
const dialogHint = el("dialog-hint", HTMLParagraphElement);
const dialogCancel = el("dialog-cancel", HTMLButtonElement);
const dialogOk = el("dialog-ok", HTMLButtonElement);

// ---- API ---------------------------------------------------------------------------------

class ApiError extends Error {}

function q(params: Record<string, string>): string {
  return new URLSearchParams(params).toString();
}

async function api(method: string, url: string): Promise<unknown> {
  // X-Tinyden: a cross-site form can't send it (web.c refuses changes without)
  const res = await fetch(url, { method, headers: { "X-Tinyden": "1" }, cache: "no-store" });
  if (res.status === 401) {
    location.href = "/login";
    throw new ApiError("not logged in");
  }
  const body: unknown = await res.json().catch(() => null);
  if (!res.ok) throw new ApiError(errorText(body, res.status));
  return body;
}

// ---- Formatting ----------------------------------------------------------------------------

function formatSize(n: number): string {
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024;
    i++;
  }
  return i === 0 ? `${n} B` : `${n.toFixed(n < 10 ? 2 : n < 100 ? 1 : 0)} ${units[i]}`;
}

function formatTime(t: number): string {
  if (t <= 0) return "";
  const d = new Date(t * 1000);
  const p = (n: number): string => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
}

function join(dir: string, name: string): string {
  return dir.endsWith("/") ? dir + name : `${dir}/${name}`;
}

function parentDir(path: string): string {
  const i = path.lastIndexOf("/");
  return i <= 0 ? "/" : path.slice(0, i);
}

// Names the filesystem takes: no slashes, not . or .., not our upload temporaries
function nameProblem(name: string): string | null {
  if (name === "") return "Enter a name.";
  if (name.includes("/")) return "Names can't contain /.";
  if (name === "." || name === "..") return "That name is taken by the filesystem.";
  if (name.startsWith(".tdupload-")) return "Names starting with .tdupload- are for uploads in progress.";
  if (new TextEncoder().encode(name).length > 255) return "That name is too long.";
  return null;
}

// ---- Dialog --------------------------------------------------------------------------------

interface DialogOptions {
  title: string;
  text?: string;
  input?: string; // shows the text field with this value
  ok: string;
  check?: (value: string) => string | null;
}

// Resolves with the field's value (or "" without one), or null if cancelled
function ask(o: DialogOptions): Promise<string | null> {
  dialogTitle.textContent = o.title;
  dialogText.textContent = o.text ?? "";
  dialogText.hidden = o.text === undefined;
  const withInput = o.input !== undefined;
  dialogLabel.hidden = !withInput;
  dialogInput.hidden = !withInput;
  dialogInput.value = o.input ?? "";
  dialogHint.textContent = "";
  dialogOk.textContent = o.ok;
  return new Promise((resolve) => {
    const finish = (v: string | null): void => {
      dialog.removeEventListener("close", onClose);
      dialogOk.removeEventListener("click", onOk);
      dialogCancel.removeEventListener("click", onCancel);
      if (dialog.open) dialog.close();
      resolve(v);
    };
    const onOk = (ev: Event): void => {
      ev.preventDefault();
      const v = withInput ? dialogInput.value.trim() : "";
      const problem = o.check ? o.check(v) : null;
      if (problem !== null) {
        dialogHint.textContent = problem;
        return;
      }
      finish(v);
    };
    const onCancel = (): void => finish(null);
    const onClose = (): void => finish(null);
    dialog.addEventListener("close", onClose);
    dialogOk.addEventListener("click", onOk);
    dialogCancel.addEventListener("click", onCancel);
    dialog.showModal();
    if (withInput) {
      dialogInput.focus();
      // Select the name without its extension, as file managers do
      const dot = dialogInput.value.lastIndexOf(".");
      dialogInput.setSelectionRange(0, dot > 0 ? dot : dialogInput.value.length);
    }
  });
}

// ---- Listing -------------------------------------------------------------------------------

let cwd = "/";
let entries: Entry[] = [];
let sortKey: SortKey = "name";
let sortAsc = true;

function currentPath(): string {
  const h = decodeURIComponent(location.hash.slice(1));
  return h.startsWith("/") ? h : "/";
}

function go(path: string): void {
  const hash = `#${encodeURI(path)}`;
  if (location.hash !== hash) location.hash = hash;
  else void load();
}

function showError(msg: string | null): void {
  errorLine.textContent = msg ?? "";
  errorLine.hidden = msg === null;
}

function sorted(list: Entry[]): Entry[] {
  const dir = sortAsc ? 1 : -1;
  const byName = (a: Entry, b: Entry): number =>
    a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: "base" });
  return [...list].sort((a, b) => {
    if (a.dir !== b.dir) return a.dir ? -1 : 1; // directories first, either way
    const c = sortKey === "name" ? byName(a, b) : sortKey === "size" ? a.size - b.size : a.mtime - b.mtime;
    return (c !== 0 ? c : byName(a, b)) * dir;
  });
}

function renderCrumbs(): void {
  crumbs.replaceChildren();
  const add = (label: string, path: string): void => {
    const a = document.createElement("a");
    a.href = `#${encodeURI(path)}`;
    a.textContent = label;
    crumbs.append(a);
  };
  add("/", "/");
  let path = "";
  const parts = cwd.split("/").filter((p) => p !== "");
  parts.forEach((p, i) => {
    path += `/${p}`;
    add(p, path);
    if (i < parts.length - 1) crumbs.append("/");
  });
}

function renderSortIcons(): void {
  for (const a of document.querySelectorAll<HTMLAnchorElement>("th a[data-sort]")) {
    const icon = a.querySelector("span.icon");
    if (!icon) continue;
    icon.className = "icon icon-small";
    if (a.dataset.sort === sortKey) icon.classList.add(sortAsc ? "icon-arrow-down" : "icon-arrow-up");
  }
}

// What web.c serves with ?inline=1 (s_inline there); the rest only downloads
const viewable = new Set([
  "txt", "log", "md", "pdf", "png", "jpg", "jpeg", "gif", "webp", "svg",
  "mp4", "webm", "mp3", "ogg", "flac", "wav",
]);

function canView(name: string): boolean {
  const dot = name.lastIndexOf(".");
  return dot > 0 && viewable.has(name.slice(dot + 1).toLowerCase());
}

function fileUrl(path: string, view: boolean): string {
  return `/api/file?${q(view ? { path, inline: "1" } : { path })}`;
}

function actionButton(label: string, onClick: () => void): HTMLButtonElement {
  const b = document.createElement("button");
  b.type = "button";
  b.textContent = label;
  b.addEventListener("click", onClick);
  return b;
}

function render(): void {
  renderCrumbs();
  renderSortIcons();
  const rows: HTMLTableRowElement[] = [];
  if (cwd !== "/") {
    const tr = document.createElement("tr");
    const td = document.createElement("td");
    td.className = "name";
    td.colSpan = 4;
    const a = document.createElement("a");
    a.href = `#${encodeURI(parentDir(cwd))}`;
    a.innerHTML = '<span class="icon icon-directory">&nbsp;</span> <span class="text"></span>';
    const text = a.querySelector("span.text");
    if (text) text.textContent = "..";
    td.append(a);
    tr.append(td);
    rows.push(tr);
  }
  for (const e of sorted(entries)) {
    const path = join(cwd, e.name);
    const tr = document.createElement("tr");

    const name = document.createElement("td");
    name.className = "name";
    const a = document.createElement("a");
    a.href = e.dir ? `#${encodeURI(path)}` : fileUrl(path, false);
    if (!e.dir) a.download = e.name;
    a.title = formatTime(e.mtime);
    const icon = document.createElement("span");
    icon.className = `icon icon-${e.dir ? "directory" : "file"}`;
    icon.innerHTML = "&nbsp;";
    const text = document.createElement("span");
    text.className = "text";
    text.textContent = e.name;
    a.append(icon, " ", text);
    name.append(a);

    const mtime = document.createElement("td");
    mtime.className = "mtime";
    mtime.textContent = formatTime(e.mtime);

    const size = document.createElement("td");
    size.className = "numeric-cell";
    size.textContent = e.dir ? "" : formatSize(e.size);

    const actions = document.createElement("td");
    actions.className = "actions";
    if (!e.dir && canView(e.name)) actions.append(actionButton("View", () => window.open(fileUrl(path, true), "_blank", "noopener")));
    actions.append(
      actionButton("Rename", () => void renameEntry(e)),
      actionButton("Delete", () => void deleteEntry(e)),
    );
    tr.append(name, mtime, size, actions);
    rows.push(tr);
  }
  filesBody.replaceChildren(...rows);
  emptyNote.hidden = entries.length > 0;
}

async function load(): Promise<void> {
  const path = currentPath();
  try {
    const body = await api("GET", `/api/list?${q({ path })}`);
    if (!isListing(body)) throw new ApiError("unexpected answer");
    cwd = body.path;
    entries = body.entries;
    showError(null);
  } catch (e) {
    if (path !== "/" && e instanceof ApiError) {
      go(parentDir(path));
      return;
    }
    showError(`Can't list ${path}: ${e instanceof Error ? e.message : String(e)}`);
    cwd = path;
    entries = [];
  }
  render();
}

async function loadMe(): Promise<void> {
  try {
    const me = await api("GET", "/api/me");
    if (!isMe(me)) return;
    who.textContent = `(${me.user})`;
    statusLine.textContent =
      me.free !== undefined && me.total !== undefined
        ? `${formatSize(me.free)} free of ${formatSize(me.total)} · firmware ${me.version}`
        : `Storage unavailable · firmware ${me.version}`;
  } catch {
    // load() shows errors
  }
}

// ---- Changes -------------------------------------------------------------------------------

function taken(name: string): boolean {
  return entries.some((e) => e.name === name);
}

async function makeDirectory(): Promise<void> {
  const name = await ask({
    title: "New folder",
    input: "",
    ok: "Create",
    check: (v) => nameProblem(v) ?? (taken(v) ? "That name is taken." : null),
  });
  if (name === null) return;
  try {
    await api("POST", `/api/mkdir?${q({ path: join(cwd, name) })}`);
  } catch (e) {
    showError(`Can't create ${name}: ${e instanceof Error ? e.message : String(e)}`);
  }
  await load();
}

async function renameEntry(e: Entry): Promise<void> {
  const name = await ask({
    title: `Rename ${e.name}`,
    input: e.name,
    ok: "Rename",
    check: (v) => nameProblem(v) ?? (v !== e.name && taken(v) ? "That name is taken." : null),
  });
  if (name === null || name === e.name) return;
  try {
    await api("POST", `/api/rename?${q({ from: join(cwd, e.name), to: join(cwd, name) })}`);
  } catch (err) {
    showError(`Can't rename ${e.name}: ${err instanceof Error ? err.message : String(err)}`);
  }
  await load();
}

// A directory and everything in it, deepest first
async function deleteTree(path: string): Promise<void> {
  const body = await api("GET", `/api/list?${q({ path })}`);
  if (!isListing(body)) throw new ApiError("unexpected answer");
  for (const e of body.entries) {
    const p = join(path, e.name);
    if (e.dir) await deleteTree(p);
    else await api("POST", `/api/delete?${q({ path: p })}`);
  }
  await api("POST", `/api/delete?${q({ path })}`);
}

async function deleteEntry(e: Entry): Promise<void> {
  const ok = await ask({
    title: `Delete ${e.name}?`,
    text: e.dir ? "The folder and everything in it will be deleted." : "The file will be deleted.",
    ok: "Delete",
  });
  if (ok === null) return;
  try {
    const path = join(cwd, e.name);
    if (e.dir) await deleteTree(path);
    else await api("POST", `/api/delete?${q({ path })}`);
  } catch (err) {
    showError(`Can't delete ${e.name}: ${err instanceof Error ? err.message : String(err)}`);
  }
  await Promise.all([load(), loadMe()]);
}

// ---- Uploads -------------------------------------------------------------------------------

interface Upload {
  file: File;
  dir: string;
  row: HTMLDivElement;
  bar: HTMLProgressElement;
  state: HTMLSpanElement;
}

const queue: Upload[] = [];
let uploading = false;

function queueUpload(file: File): void {
  const row = document.createElement("div");
  row.className = "transfer";
  const name = document.createElement("span");
  name.className = "name";
  name.textContent = join(cwd, file.name);
  const bar = document.createElement("progress");
  bar.max = 1;
  bar.value = 0;
  const state = document.createElement("span");
  state.className = "state";
  state.textContent = "waiting";
  row.append(name, bar, state);
  transfers.append(row);
  queue.push({ file, dir: cwd, row, bar, state });
  void runUploads();
}

function send(u: Upload): Promise<void> {
  // XMLHttpRequest, not fetch: fetch can't report upload progress
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    const path = join(u.dir, u.file.name);
    const mtime = String(Math.floor(u.file.lastModified / 1000));
    xhr.open("PUT", `/api/file?${q({ path, mtime })}`);
    xhr.setRequestHeader("X-Tinyden", "1");
    const started = performance.now();
    xhr.upload.addEventListener("progress", (ev) => {
      if (!ev.lengthComputable || ev.total === 0) return;
      u.bar.value = ev.loaded / ev.total;
      const s = (performance.now() - started) / 1000;
      u.state.textContent = s > 1 ? `${formatSize(ev.loaded / s)}/s` : `${Math.round(u.bar.value * 100)}%`;
    });
    xhr.addEventListener("load", () => {
      if (xhr.status === 200) {
        resolve();
        return;
      }
      if (xhr.status === 401) location.href = "/login";
      let body: unknown = null;
      try {
        body = JSON.parse(xhr.responseText);
      } catch {
        // not JSON
      }
      reject(new ApiError(errorText(body, xhr.status)));
    });
    xhr.addEventListener("error", () => reject(new ApiError("connection lost")));
    xhr.send(u.file);
  });
}

async function runUploads(): Promise<void> {
  if (uploading) return;
  uploading = true;
  // One at a time: the device is the bottleneck, and the rest stay queued
  for (let u = queue.shift(); u; u = queue.shift()) {
    u.state.textContent = "uploading";
    try {
      await send(u);
      u.bar.value = 1;
      u.row.remove();
      if (u.dir === cwd) await load();
    } catch (e) {
      u.row.classList.add("failed");
      u.state.textContent = e instanceof Error ? e.message : String(e);
      const row = u.row;
      setTimeout(() => row.remove(), 15000);
    }
  }
  uploading = false;
  await loadMe();
}

function uploadFiles(files: FileList | null): void {
  if (!files) return;
  for (const f of files) queueUpload(f);
}

// ---- Wiring --------------------------------------------------------------------------------

el("upload-button", HTMLButtonElement).addEventListener("click", () => uploadInput.click());
uploadInput.addEventListener("change", () => {
  uploadFiles(uploadInput.files);
  uploadInput.value = "";
});
el("mkdir-button", HTMLButtonElement).addEventListener("click", () => void makeDirectory());

el("logout", HTMLAnchorElement).addEventListener("click", (ev) => {
  ev.preventDefault();
  void fetch("/logout", { method: "POST", headers: { "X-Tinyden": "1" } }).finally(() => {
    // Not /login: Kanidm would log straight back in
    document.body.innerHTML =
      '<div class="header"><h1>tinyden</h1><p>Logged out.</p><p><a href="/login">Log in again</a></p></div>';
  });
});

for (const a of document.querySelectorAll<HTMLAnchorElement>("th a[data-sort]")) {
  a.addEventListener("click", (ev) => {
    ev.preventDefault();
    const key = a.dataset.sort;
    if (key !== "name" && key !== "mtime" && key !== "size") return;
    if (sortKey === key) sortAsc = !sortAsc;
    else {
      sortKey = key;
      sortAsc = key === "name";
    }
    render();
  });
}

// Drag and drop anywhere. dragenter/dragleave fire for every child, so count.
let dragDepth = 0;
const hasFiles = (ev: DragEvent): boolean => ev.dataTransfer?.types.includes("Files") ?? false;
document.addEventListener("dragenter", (ev) => {
  if (!hasFiles(ev)) return;
  ev.preventDefault();
  dragDepth++;
  drop.hidden = false;
});
document.addEventListener("dragover", (ev) => {
  if (hasFiles(ev)) ev.preventDefault();
});
document.addEventListener("dragleave", () => {
  dragDepth = Math.max(0, dragDepth - 1);
  if (dragDepth === 0) drop.hidden = true;
});
document.addEventListener("drop", (ev) => {
  if (!hasFiles(ev)) return;
  ev.preventDefault();
  dragDepth = 0;
  drop.hidden = true;
  uploadFiles(ev.dataTransfer?.files ?? null);
});

window.addEventListener("beforeunload", (ev) => {
  if (uploading) ev.preventDefault();
});
window.addEventListener("hashchange", () => void load());

void load();
void loadMe();
