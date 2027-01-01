"use strict";

const $ = (id) => document.getElementById(id);
const el = (tag, cls, text) => {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
};

// ---------------------------------------------------------------- terminal

const dark = window.matchMedia("(prefers-color-scheme: dark)");
const themes = {
  dark: { background: "#161616", foreground: "#dcdcdc", cursor: "#dcdcdc" },
  light: { background: "#ffffff", foreground: "#1a1a1a", cursor: "#1a1a1a", selectionBackground: "#c8d8f0" },
};
const term = new Terminal({
  fontFamily: "ui-monospace, Menlo, monospace",
  fontSize: 15,
  scrollback: 5000,
  theme: dark.matches ? themes.dark : themes.light,
});
const fit = new FitAddon.FitAddon();
term.loadAddon(fit);
term.open($("term"));
fit.fit();
dark.addEventListener("change", (e) => { term.options.theme = e.matches ? themes.dark : themes.light; });

const encoder = new TextEncoder();
let socket = null;
let attachedId = null; // short id of the session shown in the terminal
let lostConnection = null; // short id whose view closed while it still runs
let endedHere = null; // short id whose session ended in this view; not attached again until Resume
// A view that had lasted this long before it was lost is opened again by
// itself, as after the laptop slept or the server restarted. One lost sooner
// offers Reconnect, so a view that cannot stay open is not retried forever.
const STEADY_VIEW_MS = 5000;
// A request that gets no answer is given up after this long; the next poll
// tries again.
const REQUEST_LIMIT_MS = 8000;

function sendResize() {
  if (socket && socket.readyState === WebSocket.OPEN) {
    socket.send(JSON.stringify({ type: "resize", cols: term.cols, rows: term.rows }));
  }
}
term.onData((data) => {
  if (socket && socket.readyState === WebSocket.OPEN) socket.send(encoder.encode(data));
});
term.onResize(sendResize);
new ResizeObserver(() => { if (!$("term").hidden) fit.fit(); }).observe($("term"));

function closeSocket() {
  if (socket) {
    socket.onclose = null;
    socket.close();
    socket = null;
  }
  attachedId = null;
}

function attach(worker) {
  closeSocket();
  lostConnection = null;
  endedHere = null;
  attachedId = worker.id;
  term.reset();
  const ws = new WebSocket("ws://" + location.host + "/ws/attach?id=" + encodeURIComponent(worker.id));
  ws.binaryType = "arraybuffer";
  let opened = null;
  ws.onopen = () => { opened = Date.now(); sendResize(); term.focus(); };
  ws.onmessage = (e) => term.write(new Uint8Array(e.data));
  ws.onclose = async (e) => {
    if (socket !== ws) return;
    socket = null;
    attachedId = null;
    // "session ended" is expected. Anything else while the session still
    // runs is a lost connection: the next refresh that reaches the server
    // opens a steady view again, and offers Reconnect for any other.
    if (e.reason === "session ended") endedHere = worker.id;
    else if (opened === null || Date.now() - opened < STEADY_VIEW_MS) lostConnection = worker.id;
    await refresh();
  };
  socket = ws;
}

// Images dropped on or pasted into the page are stored by the server; the
// stored path is then typed into the session, as a terminal does on a drop.
async function sendImages(files) {
  const images = [...files].filter((f) => f.type.startsWith("image/"));
  if (images.length === 0) return;
  if (!socket || socket.readyState !== WebSocket.OPEN) {
    setStatus("Select a running session before adding an image.", true);
    return;
  }
  for (const file of images) {
    try {
      const res = await fetch("/api/uploads", { method: "POST", body: file });
      if (!res.ok) throw new Error(await res.text());
      const { path } = await res.json();
      term.paste(path.replace(/([ \\()'"&])/g, "\\$1") + " ");
    } catch (err) {
      setStatus("Image not added: " + err.message, true);
    }
  }
  term.focus();
}
window.addEventListener("dragover", (e) => e.preventDefault());
window.addEventListener("drop", (e) => {
  e.preventDefault();
  if (e.dataTransfer) sendImages(e.dataTransfer.files);
});
window.addEventListener("paste", (e) => {
  const files = e.clipboardData ? e.clipboardData.files : [];
  if (files.length > 0 && [...files].some((f) => f.type.startsWith("image/"))) {
    e.preventDefault();
    e.stopPropagation();
    sendImages(files);
  }
}, true);

// ------------------------------------------------------------- right pane

// The right pane folds to a strip that holds only this button; the terminal
// takes the room. The choice is kept in the browser.
const RECORD_KEY = "khodam.recordClosed";
function setRecordClosed(closed) {
  document.body.classList.toggle("recordClosed", closed);
  $("recordToggle").textContent = closed ? "«" : "»";
  $("recordToggle").title = closed ? "Show the right pane" : "Hide the right pane";
}
setRecordClosed(localStorage.getItem(RECORD_KEY) === "yes");
$("recordToggle").onclick = () => {
  const closed = !document.body.classList.contains("recordClosed");
  localStorage.setItem(RECORD_KEY, closed ? "yes" : "no");
  setRecordClosed(closed);
};

// ------------------------------------------------------------- list width

const WIDTH_KEY = "khodam.sideWidth";
function setSideWidth(px) {
  const width = Math.max(160, Math.min(px, window.innerWidth - 700));
  document.body.style.setProperty("--side", width + "px");
  return width;
}
const savedWidth = Number(localStorage.getItem(WIDTH_KEY));
if (savedWidth > 0) setSideWidth(savedWidth);
$("divider").addEventListener("pointerdown", (e) => {
  e.preventDefault();
  $("divider").setPointerCapture(e.pointerId);
  const move = (ev) => localStorage.setItem(WIDTH_KEY, String(setSideWidth(ev.clientX)));
  const up = () => {
    $("divider").removeEventListener("pointermove", move);
    $("divider").removeEventListener("pointerup", up);
  };
  $("divider").addEventListener("pointermove", move);
  $("divider").addEventListener("pointerup", up);
});

// ------------------------------------------------------------------ server

async function post(url, body) {
  const res = await fetch(url, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body || {}) });
  if (res.status === 409) {
    const data = await res.json();
    const err = new Error(data.reasonRequired);
    err.reasonRequired = data.reasonRequired;
    throw err;
  }
  if (!res.ok) throw new Error(await res.text());
  return res.json();
}

// askReason puts a trade-off question to the user. It resolves to the typed
// reason, or null when the user cancels.
function askReason(question) {
  return new Promise((resolve) => {
    const dialog = $("reasonDialog");
    $("reasonQuestion").textContent = question;
    $("reasonText").value = "";
    const done = (value) => {
      dialog.onclose = null;
      $("reasonCancel").onclick = null;
      if (dialog.open) dialog.close();
      resolve(value);
    };
    $("reasonCancel").onclick = () => done(null);
    dialog.onclose = () => done(dialog.returnValue === "cancel" ? null : $("reasonText").value.trim() || null);
    dialog.showModal();
    $("reasonText").focus();
  });
}

// postWithReason sends a request and, when the server says the action is a
// trade-off, asks for the reason and sends it again.
async function postWithReason(url, body) {
  try {
    return await post(url, body);
  } catch (err) {
    if (!err.reasonRequired) throw err;
    const reason = await askReason(err.reasonRequired);
    if (reason === null) return null;
    return post(url, { ...body, reason });
  }
}

// ------------------------------------------------------------------- state

let board = null;
let selected = "coordinator"; // "coordinator" | "item:<id>" | "session:<sessionId>"
let detail = null; // detail of the selected item
let creating = false;
let adopting = false;
let editing = false;
const collapsed = { PARKED: true };
const closedSystems = {};

function setStatus(text, isError) {
  $("status").textContent = text;
  $("status").classList.toggle("error", Boolean(isError));
}

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
function shortDate(iso) {
  const [, m, d] = iso.slice(0, 10).split("-").map(Number);
  return d + " " + MONTHS[m - 1];
}
function clock(iso) { return iso.slice(11, 16); }
function label(value) { return value.charAt(0).toUpperCase() + value.slice(1).replace(/-/g, " "); }

function workerText(worker) {
  if (!worker) return "no worker";
  if (!worker.running) return "stopped; its conversation is kept";
  if (worker.status === "waiting" || worker.state === "blocked") return "waiting on you" + (worker.waitingFor ? ": " + worker.waitingFor : "");
  if (worker.state === "working" || worker.status === "busy") return "working";
  return "idle, waiting for the next instruction";
}

// workerKind names the worker's condition for colouring; workerText says it in words.
function workerKind(worker) {
  if (!worker) return "none";
  if (!worker.running) return "stopped";
  if (worker.status === "waiting" || worker.state === "blocked") return "need";
  if (worker.state === "working" || worker.status === "busy") return "working";
  return "idle";
}
const WORKER_CLASS = { none: "dim", stopped: "dim", need: "need", working: "ok", idle: "ok" };
const STATE_CLASS = { active: "ok", waiting: "wait", parked: "dim", closed: "dim" };

function selection() {
  if (!board) return { kind: "none" };
  if (selected === "coordinator") return { kind: "coordinator", worker: board.coordinator, name: board.coordinatorName };
  if (selected === "plan") return { kind: "plan", name: "Plan" };
  if (selected.startsWith("item:")) {
    const row = board.items.find((r) => r.id === selected.slice(5));
    if (row) return { kind: "item", row, worker: row.worker, name: row.name };
  }
  if (selected.startsWith("session:")) {
    const worker = board.untracked.find((w) => w.sessionId === selected.slice(8));
    if (worker) return { kind: "session", worker, name: worker.name };
  }
  selected = "coordinator";
  return selection();
}

function select(key) {
  selected = key;
  creating = false;
  adopting = false;
  editing = false;
  detail = null;
  lostConnection = null;
  refresh();
}

// -------------------------------------------------------------------- list

function listRow(key, name, opts) {
  const r = el("div", "row" + (opts.child ? " child" : "") + (opts.run ? " run" : "") + (opts.need ? " need" : "") + (opts.draft ? " draft" : "") +
    (opts.fade ? " fade" + opts.fade : "") + (opts.pin ? " pin" : "") + (key === selected ? " selected" : ""));
  r.title = name + (opts.draft ? " (draft: confirm weight and value)" : "");
  r.dataset.key = key;
  r.appendChild(el("span", "name", (opts.prefix || "") + name));
  const meta = el("span", "meta" + (opts.bars ? " bars" : "") + (opts.metaDue ? " due" : "") + (opts.metaWait ? " wait" : ""), opts.meta || "");
  if (opts.metaTitle) meta.title = opts.metaTitle;
  r.appendChild(meta);
  r.onclick = () => {
    if (opts.system && key === selected) closedSystems[opts.system] = !closedSystems[opts.system];
    select(key);
  };
  return r;
}

// A parked item due within this many days stays visible while "Parked" is
// folded. The overview's deadlines list uses the same window.
const NEAR_DUE_DAYS = 14;

function itemRow(row, child) {
  // A system carries the mark when a worker of one of its members runs.
  const workers = row.kind === "system" ? board.items.filter((r) => r.system === row.id).map((r) => r.worker) : [row.worker];
  const opts = { child, need: row.needsYou, draft: row.draft, fade: row.fade, run: workers.some((w) => w && w.running) };
  if (row.waiting) {
    opts.meta = row.waitingDays + " d";
    opts.metaTitle = "days since last contact";
    opts.metaWait = true;
  } else if (row.load > 0) {
    opts.meta = "▮".repeat(row.load);
    opts.bars = true;
    opts.metaTitle = row.kind === "system" ? "load " + row.load : row.weight + " (load " + row.load + ")";
  }
  if (!child && row.state === "parked" && row.due) {
    // A parked item with a date says how near it is.
    opts.meta = row.dueDays < 0 ? Math.abs(row.dueDays) + " d late" : "due " + row.dueDays + " d";
    opts.metaTitle = "due " + row.due.date + " (" + row.due.hardness + ")";
    opts.metaDue = row.due.hardness === "hard" && row.dueDays <= NEAR_DUE_DAYS;
    opts.bars = false;
    opts.metaWait = false;
  }
  if (child && row.state !== "active" && row.state !== "waiting") {
    // A member that is not being worked on says so; its system may be active.
    opts.meta = row.state;
    opts.metaWait = false;
  }
  if (row.kind === "system") {
    opts.system = row.id;
    opts.prefix = closedSystems[row.id] ? "▸ " : "▾ ";
  }
  return listRow("item:" + row.id, row.name, opts);
}

function renderList() {
  const list = $("list");
  const scroll = list.scrollTop;
  list.replaceChildren();
  const c = board.coordinator;
  list.appendChild(listRow("coordinator", "Coordinator", { pin: true, run: c && c.running, need: c && c.running && (c.status === "waiting" || c.state === "blocked") }));
  list.appendChild(listRow("plan", "Plan", { pin: true }));

  // A system with members carries the state of its most active member and
  // is listed there with all its members under it, under "Needs you" when
  // one of them needs input.
  const section = (r) => (r.state === "active" && r.needsYou ? "NEEDS YOU" : r.state.toUpperCase());
  const top = board.items.filter((r) => !r.system);
  for (const title of ["NEEDS YOU", "ACTIVE", "WAITING", "PARKED"]) {
    const rows = top.filter((r) => section(r) === title);
    // Parked items are ordered by due date, the nearest first, then those without one.
    if (title === "PARKED") {
      const due = (r) => (r.due ? r.due.date : "9999-99-99");
      rows.sort((a, b) => (due(a) < due(b) ? -1 : due(a) > due(b) ? 1 : 0));
    }
    // The count is of items; a system is a grouping, not an item of work.
    const count = board.items.filter((r) => r.kind !== "system" && section(r) === title).length;
    if (rows.length === 0 && title === "NEEDS YOU") continue;
    const h = el("h2", "toggle sec-" + title.split(" ")[0].toLowerCase(), (collapsed[title] ? "▸ " : "") + title + " (" + count + ")");
    h.title = "Items in this state. A system is listed where its most active member is, or under Needs you when a member needs input.";
    h.onclick = () => { collapsed[title] = !collapsed[title]; renderList(); };
    list.appendChild(h);
    if (collapsed[title]) {
      // Folded, "Parked" still shows what is due soon.
      if (title === "PARKED") {
        for (const row of rows.filter((r) => r.due && r.dueDays <= NEAR_DUE_DAYS)) list.appendChild(itemRow(row, false));
      }
      continue;
    }
    for (const row of rows) {
      list.appendChild(itemRow(row, false));
      if (row.kind === "system" && !closedSystems[row.id]) {
        for (const member of board.items.filter((r) => r.system === row.id)) list.appendChild(itemRow(member, true));
      }
    }
  }
  if (board.untracked.length > 0) {
    const h = el("h2", "toggle", (collapsed.UNTRACKED ? "▸ " : "") + "UNTRACKED (" + board.untracked.length + ")");
    h.onclick = () => { collapsed.UNTRACKED = !collapsed.UNTRACKED; renderList(); };
    list.appendChild(h);
    if (!collapsed.UNTRACKED) {
      for (const w of board.untracked) {
        list.appendChild(listRow("session:" + w.sessionId, w.name, { run: true, need: w.status === "waiting" || w.state === "blocked" }));
      }
    }
  }
  list.scrollTop = scroll;
}

// --------------------------------------------------------------------- top

function renderTop() {
  const load = $("load");
  load.className = board.load >= board.limit ? "full" : board.load >= board.high ? "stretch" : "calm";
  load.replaceChildren(document.createTextNode("Load " + board.load + "/" + board.limit + " "));
  const bars = el("span", "bars", "▮".repeat(Math.min(board.load, board.limit)));
  bars.appendChild(el("span", "empty", "▮".repeat(Math.max(0, board.limit - board.load))));
  load.appendChild(bars);

  const d = board.nextDeadline;
  $("deadline").replaceChildren();
  if (d) {
    $("deadline").appendChild(document.createTextNode("Next deadline: "));
    const when = d.days < 0 ? Math.abs(d.days) + " d overdue" : d.days + " d";
    $("deadline").appendChild(el("span", d.days <= 14 ? "due" : "", d.name + ", " + shortDate(d.date) + " (" + when + ")"));
  } else {
    $("deadline").appendChild(el("span", "dim", "No hard deadline on any open item"));
  }

  // Claude plan usage: amber from 75 percent, red from 90.
  const usage = $("usage");
  usage.replaceChildren(document.createTextNode("Claude  "));
  if (!board.usage) {
    usage.appendChild(el("span", "dim", "usage not reported yet"));
  } else {
    const now = new Date(board.now);
    const windows = [["5h", board.usage.fiveHour], ["7d", board.usage.sevenDay]];
    windows.forEach(([name, w], i) => {
      if (i > 0) usage.appendChild(document.createTextNode("  ·  "));
      if (!w) {
        usage.appendChild(el("span", "dim", name + " no figure since its reset"));
        return;
      }
      const resets = new Date(w.resetsAt * 1000);
      const sameDay = resets.toDateString() === now.toDateString();
      const when = (sameDay ? "" : resets.getDate() + " " + MONTHS[resets.getMonth()] + " ") +
        String(resets.getHours()).padStart(2, "0") + ":" + String(resets.getMinutes()).padStart(2, "0");
      usage.appendChild(el("span", w.usedPercentage >= 90 ? "full" : w.usedPercentage >= 75 ? "high" : "ok", name + " " + Math.round(w.usedPercentage) + "%"));
      usage.appendChild(el("span", "dim", " to " + when));
    });
    const reported = new Date(board.usage.reportedAt * 1000);
    const minutes = Math.max(0, Math.round((now - reported) / 60000));
    usage.appendChild(el("span", "dim", "  ·  " + (minutes < 1 ? "just now" : minutes < 60 ? minutes + " min ago" : Math.floor(minutes / 60) + " h ago")));
  }

  const flags = $("flags");
  flags.replaceChildren();
  for (const f of board.flags) {
    const strip = el("div", "flag");
    strip.dataset.flag = f.id;
    strip.appendChild(el("span", "", f.text));
    const b = el("button", "", "Dismiss");
    b.onclick = async () => {
      try { await post("/api/flags/" + f.id + "/dismiss"); } catch (err) { setStatus("Flag not dismissed: " + err.message, true); }
      refresh();
    };
    strip.appendChild(b);
    flags.appendChild(strip);
  }

  const problems = $("problems");
  problems.hidden = board.problems.length === 0;
  problems.textContent = board.problems.map((p) => "Problem: " + p).join("\n");

  const need = board.items.filter((r) => r.needsYou && r.kind !== "system").length +
    (board.coordinator && board.coordinator.running && board.coordinator.status === "waiting" ? 1 : 0);
  document.title = (need ? "(" + need + ") " : "") + "Khodam";
  // A pinned tab shows no title, so the icon carries the same signal.
  $("favicon").setAttribute("href", need ? "favicon-need.svg" : "favicon.svg");
}

// ------------------------------------------------------------------ centre

function showTerminal(show) {
  $("term").hidden = !show;
  $("note").hidden = show;
  if (show) fit.fit();
}

function button(text, onclick, cls) {
  const b = el("button", cls || "", text);
  b.onclick = onclick;
  return b;
}

async function act(what, fn) {
  try {
    const result = await fn();
    await refresh();
    return result;
  } catch (err) {
    setStatus(what + " failed: " + err.message, true);
    return null;
  }
}

function noteSection(note, title, text) {
  note.appendChild(el("h3", "", title));
  note.appendChild(el("div", "", text));
}

function renderCentre() {
  const sel = selection();
  const worker = sel.worker;
  const buttons = $("barButtons");
  buttons.replaceChildren();
  // The session list can lag a moment behind a session that just ended
  // here; attaching again would resume it.
  if (worker && endedHere === worker.id) worker.running = false;
  const live = worker && worker.running && worker.attachable;
  $("bar").dataset.worker = sel.kind === "plan" ? "none" : workerKind(worker);

  if (live && lostConnection !== worker.id) {
    if (attachedId !== worker.id) attach(worker);
    showTerminal(true);
    setStatus(sel.name + "  ·  " + workerText(worker));
    buttons.appendChild(button("Stop worker", () => {
      if (!window.confirm("Stop " + sel.name + "? Its conversation is kept and Resume continues it.")) return;
      act("Stop", () => post("/api/sessions/" + worker.id + "/stop"));
    }, "danger"));
    return;
  }

  closeSocket();
  showTerminal(false);
  if (sel.kind === "plan") {
    setStatus("Plan  ·  the next twelve months");
    return renderPlan($("note"));
  }
  const note = $("note");
  // The pane is redrawn at every refresh; what is being typed, and the
  // error of a failed start, are carried over.
  const old = $("startInstruction");
  const typed = old && { item: old.dataset.item, text: old.value, focused: document.activeElement === old,
    error: $("startError").textContent,
    start: old.selectionStart, end: old.selectionEnd, height: old.style.height };
  note.replaceChildren();

  if (live) {
    setStatus("The view of " + sel.name + " closed while it is still running.", true);
    buttons.appendChild(button("Reconnect", () => { lostConnection = null; refresh(); }, "primary"));
    note.appendChild(el("div", "dim", "The session is still running. Reconnect shows it again."));
    return;
  }

  if (worker && worker.attachable) {
    setStatus(sel.name + "  ·  " + workerText(worker));
    buttons.appendChild(button("Resume", () => { lostConnection = null; attach(worker); showTerminal(true); setTimeout(refresh, 1500); }, "primary"));
  } else if (worker) {
    setStatus(sel.name + "  ·  " + (worker.running ? "running in another terminal, not shown here" : "ended"));
  } else {
    setStatus(sel.name + "  ·  " + (sel.kind !== "item" ? "no session" : sel.row.state + (sel.row.kind === "system" ? "" : ", no worker")));
  }

  if (sel.kind === "coordinator") {
    note.appendChild(el("div", "dim", worker
      ? "The coordinator session is not running. Resume continues its conversation."
      : "The coordinator session has not started yet. The server starts it; see the server log if this stays."));
    return;
  }
  if (sel.kind === "session") {
    note.appendChild(el("div", "dim", worker.running
      ? "This session was started by hand in another terminal. It is not tracked: no item, not counted in the load."
      : "An ended session that belongs to no item."));
    return;
  }

  // The list holds items, so an item always shows what is known about it:
  // its state, its newest notes and, once its worker has ended, the
  // worker's last reply.
  const row = sel.row;
  const known = detail && detail.item.id === row.id ? detail : null;
  const since = known && known.stateSince ? " since " + shortDate(known.stateSince) : "";
  const facts = [
    row.waiting
      ? "Waiting on " + row.waiting.on + " since " + shortDate(row.waiting.since) + " (" + row.waitingDays + " d)"
      : label(row.state) + (row.derivedState ? " (the state of its most active member)" : since),
    row.due ? "Due " + shortDate(row.due.date) + " (" + row.due.hardness + ", " + row.dueDays + " d)" : "No due date",
  ];
  noteSection(note, row.kind === "system" ? "SYSTEM" : "ITEM", facts.join("\n"));
  if (row.kind !== "system") {
    note.appendChild(el("div", "dim", !worker ? (row.repo ? "No worker." : "No worker: the item has no repository and is tracked by its notes.")
      : worker.attachable ? "Its worker has stopped. Resume continues the conversation." : "Its worker has ended."));
  }
  if (known) {
    noteSection(note, "LATEST NOTES", "");
    if (known.notes.length === 0) note.appendChild(el("div", "dim", "No notes yet."));
    for (const n of known.notes) note.appendChild(el("div", "itemNote", shortDate(n.time) + "  " + n.text));
  }
  if (row.kind === "system") {
    const members = board.items.filter((r) => r.system === row.id);
    noteSection(note, "MEMBERS", members.length
      ? members.map((m) => m.name.padEnd(34) + " " + m.state.padEnd(8) + " " + workerText(m.worker)).join("\n")
      : "No items belong to this system yet.");
    note.appendChild(el("div", "dim", "\nSelect a member in the list to bring its session here."));
  }
  if (known) {
    if (known.note) noteSection(note, "HANDOFF NOTE", known.note.trim());
    if (known.lastReply) noteSection(note, "WORKER'S LAST REPLY", known.lastReply);
  }
  if (row.state === "active" && row.repo && !worker) {
    note.appendChild(el("h3", "", "START ITS WORKER"));
    const form = el("form");
    const text = el("textarea");
    text.placeholder = "first instruction";
    text.required = true;
    text.id = "startInstruction";
    text.dataset.item = row.id;
    const error = el("div", "formError");
    error.id = "startError";
    form.appendChild(text);
    form.appendChild(el("button", "primary", "Start worker"));
    form.appendChild(error);
    form.onsubmit = async (e) => {
      e.preventDefault();
      // A redraw may have replaced the form while the request ran.
      const show = (message) => { const now = $("startError"); if (now) now.textContent = message; };
      show("");
      try {
        await post("/api/items/" + row.id + "/start", { instruction: text.value });
        await refresh();
      } catch (err) { show(err.message); }
    };
    note.appendChild(form);
    if (typed && typed.item === row.id) {
      text.value = typed.text;
      text.style.height = typed.height;
      error.textContent = typed.error;
      if (typed.focused) {
        text.focus();
        text.setSelectionRange(typed.start, typed.end);
      }
    }
  }
}

// -------------------------------------------------------------------- plan

const MONTH_NAMES = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
const PLAN_MONTHS = 12;

// monthNumber counts months from year 0, so that months subtract.
function monthNumber(text) {
  return Number(text.slice(0, 4)) * 12 + Number(text.slice(5, 7)) - 1;
}

function planText(plan) {
  if (!plan) return "not placed";
  const length = board.planLengths.find((l) => l.id === plan.length);
  return "from " + MONTH_NAMES[Number(plan.earliest.slice(5, 7)) - 1] + " " + plan.earliest.slice(0, 4) + ", " + length.label;
}

// planSpan gives the columns an item covers: sure for its shortest length,
// possible up to its longest. An item that is not active cannot start
// before the current month; an active one is at least in the current month.
function planSpan(row, first) {
  const length = board.planLengths.find((l) => l.id === row.plan.length);
  let from = monthNumber(row.plan.earliest) - first;
  if (row.state !== "active") from = Math.max(from, 0);
  let sure = from + length.minMonths;
  if (row.state === "active") sure = Math.max(sure, 1);
  return { from, sure, possible: Math.max(from + length.maxMonths, sure) };
}

function renderPlan(note) {
  const scroll = [note.scrollTop, note.scrollLeft];
  note.replaceChildren();
  const first = monthNumber(board.now);
  const items = board.items.filter((r) => r.kind !== "system");
  const placed = items.filter((r) => r.plan);
  const table = el("table");
  table.id = "plan";
  const head = el("tr");
  head.appendChild(el("th"));
  for (let i = 0; i < PLAN_MONTHS; i++) {
    const m = (first + i) % 12;
    head.appendChild(el("th", i === 0 ? "now" : "", MONTH_NAMES[m] + (i === 0 || m === 0 ? " " + String(Math.floor((first + i) / 12)).slice(2) : "")));
  }
  table.appendChild(head);
  const sure = new Array(PLAN_MONTHS).fill(0), possible = new Array(PLAN_MONTHS).fill(0);
  const weightOf = (r) => board.weights[r.weight];
  const dueMark = (td, r, i) => {
    if (!r.due || monthNumber(r.due.date) - first !== i) return;
    td.appendChild(el("span", r.due.hardness === "hard" ? "due" : "", r.due.hardness === "hard" ? "◆" : "◇"));
    td.title = "due " + r.due.date + " (" + r.due.hardness + ")";
  };
  for (const value of board.values) {
    const rows = placed.filter((r) => r.value === value);
    if (rows.length === 0) continue;
    const group = el("tr");
    const th = el("th", "group", label(value).toUpperCase());
    th.colSpan = PLAN_MONTHS + 1;
    group.appendChild(th);
    table.appendChild(group);
    rows.sort((a, b) => planSpan(a, first).from - planSpan(b, first).from);
    for (const r of rows) {
      const span = planSpan(r, first);
      const tr = el("tr", "placed");
      tr.dataset.state = r.state;
      const name = el("td", "name", r.name);
      name.appendChild(el("span", "bars", "▮".repeat(weightOf(r))));
      name.title = r.name + ": " + r.state + ", " + r.weight + ", " + planText(r.plan);
      name.onclick = () => select("item:" + r.id);
      tr.appendChild(name);
      for (let i = 0; i < PLAN_MONTHS; i++) {
        const td = el("td", i >= span.from && i < span.sure ? "sure" : i >= span.sure && i < span.possible ? "maybe" : "");
        if (td.className === "sure") sure[i] += weightOf(r);
        if (td.className !== "") possible[i] += weightOf(r);
        dueMark(td, r, i);
        tr.appendChild(td);
      }
      table.appendChild(tr);
    }
  }
  // Per month: the load if every item planned there were active.
  for (const [text, counts, title] of [
    ["Load, likely", sure, "The load if every item in its solid months were active. The limit is " + board.limit + "."],
    ["Load, at most", possible, "The same, counting the lighter months too."]]) {
    const tr = el("tr", "sum");
    const name = el("td", "name", text);
    name.title = title;
    tr.appendChild(name);
    for (const n of counts) tr.appendChild(el("td", n >= board.limit ? "over" : "", n === 0 ? "" : String(n)));
    table.appendChild(tr);
  }
  if (placed.length === 0) {
    note.appendChild(el("div", "dim", "No item is placed yet. Edit an item and give it an earliest start and a length."));
  } else {
    note.appendChild(table);
    note.appendChild(el("div", "dim", "\nSolid: the shortest it takes. Lighter: up to the longest. Green: active, violet: waiting, grey: parked. ◆ hard due date, ◇ soft. An item that is not active starts no earlier than this month."));
  }
  const rest = items.filter((r) => !r.plan);
  note.appendChild(el("h3", "", "NOT PLACED (" + rest.length + ")"));
  for (const value of board.values) {
    for (const r of rest.filter((x) => x.value === value)) {
      const line = el("div", "unplaced", label(value).padEnd(18) + r.state.padEnd(9) + r.weight.padEnd(6) + r.name + (r.due ? "   due " + r.due.date + " (" + r.due.hardness + ")" : ""));
      line.onclick = () => select("item:" + r.id);
      note.appendChild(line);
    }
  }
  note.scrollTop = scroll[0];
  note.scrollLeft = scroll[1];
}

// ------------------------------------------------------------------- right

function field(dl, k, v, cls) {
  dl.appendChild(el("dt", "", k));
  dl.appendChild(el("dd", cls || "", v));
}

function lines(rec, title, rows) {
  rec.appendChild(el("h2", "", title));
  if (rows.length === 0) rec.appendChild(el("div", "dim", "—"));
  for (const r of rows) {
    const l = el("div", "line");
    l.appendChild(el("span", "when" + (r.whenCls ? " " + r.whenCls : ""), r.when));
    l.appendChild(el("span", "what" + (r.cls ? " " + r.cls : ""), r.what));
    if (r.undo) l.appendChild(r.undo);
    rec.appendChild(l);
  }
}

function renderOverview(rec) {
  rec.appendChild(el("h1", "", "Overview"));
  lines(rec, "DEADLINES, NEXT 14 DAYS", board.deadlines.map((d) => ({
    when: shortDate(d.date), what: d.name + " (" + d.hardness + ")", cls: d.hardness === "hard" ? "due" : "",
  })));
  const waiting = board.items.filter((r) => r.state === "waiting").sort((a, b) => b.waitingDays - a.waitingDays);
  lines(rec, "WAITING ON OTHERS", waiting.map((r) => ({ when: r.waitingDays + " d", whenCls: "wait", what: r.name + "  ·  " + r.waiting.on })));
  lines(rec, "FILED TODAY", board.filed.map((f) => {
    const undo = f.subject.startsWith("undo ") ? null : el("button", "undo", "↶");
    if (undo) {
      undo.title = "Undo this filing";
      undo.onclick = () => {
        if (!window.confirm("Undo: " + f.subject + "?")) return;
        act("Undo", () => post("/api/filed/" + f.hash + "/undo"));
      };
    }
    return { when: clock(f.time), what: f.subject, undo };
  }));
  rec.appendChild(el("h2", "", "COLOURS"));
  const legend = el("div", "legend");
  for (const [cls, text] of [
    ["ok", "in progress, or room left"],
    ["need", "needs you, or getting high"],
    ["due", "hard date, limit, error, not undone"],
    ["wait", "waiting on others"],
    ["accent", "selected, now, main action"],
    ["dim", "parked, ended"]]) legend.appendChild(el("span", cls, text));
  rec.appendChild(legend);
}

function fieldsForm(spec, submitText, onSubmit, onCancel) {
  const form = el("form", "fields");
  const inputs = {};
  for (const f of spec) {
    form.appendChild(el("label", "", f.label));
    let input;
    if (f.type === "choice") {
      input = el("div", "choice");
      for (const option of f.options) {
        const l = el("label");
        const radio = el("input");
        radio.type = "radio";
        radio.name = f.name;
        radio.value = option;
        radio.checked = option === f.value;
        l.appendChild(radio);
        l.appendChild(document.createTextNode(" " + option));
        input.appendChild(l);
      }
      inputs[f.name] = { get value() { const c = form.querySelector("input[name=" + f.name + "]:checked"); return c ? c.value : ""; } };
    } else if (f.type === "select") {
      input = el("select");
      input.appendChild(new Option("— choose —", ""));
      for (const [value, text] of f.options) input.appendChild(new Option(text, value));
      inputs[f.name] = input;
    } else if (f.type === "textarea") {
      input = el("textarea");
      inputs[f.name] = input;
    } else {
      input = el("input");
      input.type = "text";
      if (f.list) input.setAttribute("list", f.list);
      input.autocomplete = "off";
      inputs[f.name] = input;
    }
    if (f.placeholder) input.placeholder = f.placeholder;
    if (f.value) input.value = f.value;
    input.id = "f-" + f.name;
    form.appendChild(input);
  }
  const actions = el("div", "actions");
  actions.appendChild(el("button", "primary", submitText));
  const cancel = el("button", "", "Cancel");
  cancel.type = "button";
  cancel.onclick = onCancel;
  actions.appendChild(cancel);
  form.appendChild(actions);
  const error = el("div", "formError");
  form.appendChild(error);
  form.onsubmit = async (e) => {
    e.preventDefault();
    error.textContent = "";
    const values = {};
    for (const name of Object.keys(inputs)) values[name] = inputs[name].value.trim();
    try { await onSubmit(values); } catch (err) { error.textContent = err.message; }
  };
  return form;
}

let repoList = null;
async function loadRepos() {
  if (repoList) return;
  const res = await fetch("/api/repos");
  if (!res.ok) return;
  repoList = await res.json();
  const list = el("datalist");
  list.id = "repos";
  for (const repo of repoList) list.appendChild(new Option(repo, repo));
  document.body.appendChild(list);
}

function renderNewForm(rec) {
  rec.appendChild(el("h1", "", "New item"));
  loadRepos();
  const systems = board.items.filter((r) => r.kind === "system").map((r) => [r.id, r.name]);
  rec.appendChild(fieldsForm([
    { name: "repo", label: "Repository", list: "repos", placeholder: "a repository under the workspace" },
    { name: "task", label: "Task name", placeholder: "task-name" },
    { name: "weight", label: "Weight", type: "choice", options: ["heavy", "light"] },
    { name: "value", label: "Value", type: "select", options: board.values.map((v) => [v, label(v)]) },
    { name: "dueDate", label: "Due date (optional)", placeholder: "YYYY-MM-DD" },
    { name: "dueHardness", label: "If due: hard or soft", type: "choice", options: ["hard", "soft"] },
    { name: "system", label: "Part of system (optional)", type: "select", options: systems },
    { name: "instruction", label: "First instruction", type: "textarea", placeholder: "what the worker should begin with" },
  ], "Start", async (v) => {
    if (!v.repo || !v.task) throw new Error("Repository and task name are required.");
    if (!v.weight) throw new Error("Choose a weight: heavy or light.");
    if (!v.value) throw new Error("Choose a value.");
    if (!v.instruction) throw new Error("A first instruction is required to start the worker.");
    const item = await postWithReason("/api/items", { ...v, title: "", kind: "item", state: "active", waitingOn: "", reason: "", draft: false });
    if (item === null) return;
    creating = false;
    selected = "item:" + item.id;
    await refresh();
  }, () => { creating = false; renderRecord(); }));
  rec.appendChild(el("p", "dim", "\nCreates the item and starts its worker, named repository:task-name."));
}

function renderAdoptForm(rec, worker) {
  rec.appendChild(el("h2", "", "ADOPT INTO AN ITEM"));
  rec.appendChild(fieldsForm([
    { name: "title", label: "Title", value: worker.name },
    { name: "task", label: "Task name (optional, makes it repository:task)", placeholder: "task-name" },
    { name: "weight", label: "Weight", type: "choice", options: ["heavy", "light"] },
    { name: "value", label: "Value", type: "select", options: board.values.map((v) => [v, label(v)]) },
  ], "Adopt", async (v) => {
    if (!v.weight) throw new Error("Choose a weight: heavy or light.");
    if (!v.value) throw new Error("Choose a value.");
    const item = await postWithReason("/api/sessions/" + worker.sessionId + "/adopt",
      { ...v, kind: "item", state: "active", dueDate: "", dueHardness: "", system: "", repo: "", waitingOn: "", instruction: "", reason: "", draft: false });
    if (item === null) return;
    adopting = false;
    selected = "item:" + item.id;
    await refresh();
  }, () => { adopting = false; renderRecord(); }));
}

function renderEditForm(rec, row) {
  rec.appendChild(el("h2", "", "EDIT"));
  const spec = [{ name: "title", label: "Title", value: row.title }];
  if (row.kind !== "system") spec.push({ name: "weight", label: "Weight", type: "choice", options: ["heavy", "light"], value: row.weight });
  spec.push(
    { name: "value", label: "Value", type: "select", options: board.values.map((v) => [v, label(v)]), value: row.value },
    { name: "dueDate", label: "Due date (empty for none)", placeholder: "YYYY-MM-DD", value: row.due ? row.due.date : "" },
    { name: "dueHardness", label: "If due: hard or soft", type: "choice", options: ["hard", "soft"], value: row.due ? row.due.hardness : "" },
  );
  if (row.kind !== "system") spec.push(
    { name: "planEarliest", label: "Plan: earliest start (empty for none)", placeholder: "YYYY-MM", value: row.plan ? row.plan.earliest : "" },
    { name: "planLength", label: "If planned: " + board.planLengths.map((l) => l.id + " = " + l.label).join(", "), type: "choice",
      options: board.planLengths.map((l) => l.id), value: row.plan ? row.plan.length : "" },
  );
  if (row.draft) spec.push({ name: "draft", label: "Draft", type: "choice", options: ["still a draft", "confirmed"], value: "still a draft" });
  rec.appendChild(fieldsForm(spec, "Save", async (v) => {
    // Only what was changed is sent; the rest of the item stays.
    const body = {};
    if (v.title !== row.title) body.title = v.title;
    if (row.kind !== "system" && v.weight !== row.weight) body.weight = v.weight;
    if (v.value !== row.value) body.value = v.value;
    if (v.dueDate === "") {
      if (row.due) body.clearDue = true;
    } else {
      if (!row.due || v.dueDate !== row.due.date) body.dueDate = v.dueDate;
      if (!row.due || v.dueHardness !== row.due.hardness) body.dueHardness = v.dueHardness;
    }
    if (row.kind !== "system") {
      if (v.planEarliest === "") {
        if (row.plan) body.clearPlan = true;
      } else {
        if (!row.plan || v.planEarliest !== row.plan.earliest) body.planEarliest = v.planEarliest;
        if (!row.plan || v.planLength !== row.plan.length) body.planLength = v.planLength;
      }
    }
    if (v.draft === "confirmed") body.confirmed = true;
    if (Object.keys(body).length === 0) throw new Error("Nothing was changed.");
    const item = await postWithReason("/api/items/" + row.id + "/edit", body);
    if (item === null) return;
    editing = false;
    await refresh();
  }, () => { editing = false; renderRecord(); }));
}

function renderRecord() {
  const rec = $("record");
  rec.replaceChildren();
  $("newButton").textContent = creating ? "Close" : "+ New";
  if (creating) return renderNewForm(rec);
  const sel = selection();
  if (sel.kind === "coordinator" || sel.kind === "plan") return renderOverview(rec);

  // Actions that change the item sit in the item's header. Stopping the
  // worker is in the bar above its terminal, beside the worker's name.
  const head = el("div", "itemHead");
  head.appendChild(el("h1", "", sel.name));
  rec.appendChild(head);

  if (sel.kind === "session") {
    const w = sel.worker;
    head.appendChild(button("Adopt", () => { adopting = true; renderRecord(); }));
    const dl = el("dl");
    field(dl, "State", "running, started by hand");
    field(dl, "Folder", w.cwd);
    rec.appendChild(dl);
    rec.appendChild(el("h2", "", "NOTE"));
    rec.appendChild(el("p", "", "Not tracked: no item, no start or stop record, not counted in the load."));
    if (adopting) renderAdoptForm(rec, w);
    return;
  }

  const row = sel.row;
  head.appendChild(button("Edit", () => { editing = true; renderRecord(); }));
  // A system with members takes its state from them and has no state buttons.
  if (!row.derivedState && row.state === "active") {
    head.appendChild(button("Park", () => act("Park", () => postWithReason("/api/items/" + row.id + "/park", {}))));
  } else if (!row.derivedState) {
    head.appendChild(button("Activate", () => act("Activate", () => postWithReason("/api/items/" + row.id + "/activate", {})), "to-active"));
  }
  if (!row.derivedState && row.state !== "waiting") {
    head.appendChild(button("Waiting", async () => {
      const on = await askReason("Who or what is " + sel.name + " waiting on?" +
        (row.worker && row.worker.running ? " Its worker is stopped; the conversation is kept." : ""));
      if (on !== null) act("Waiting", () => post("/api/items/" + row.id + "/wait", { on }));
    }, "to-waiting"));
  }
  head.appendChild(button("Close", async () => {
    const outcome = await askReason("Close " + sel.name + "? It leaves the board and is not reopened from here. What was the outcome?");
    if (outcome !== null) act("Close", () => post("/api/items/" + row.id + "/close", { outcome }));
  }, "danger"));
  if (row.draft) rec.appendChild(el("div", "draftNote", "Draft: weight, value and state were guessed. Edit corrects and confirms them."));
  if (editing) return renderEditForm(rec, row);
  const dl = el("dl");
  if (row.title !== row.name) field(dl, "Title", row.title);
  field(dl, "State", row.state + (row.derivedState ? " (from its members)" : "") + (row.waiting ? ", on " + row.waiting.on + " since " + shortDate(row.waiting.since) + " (" + row.waitingDays + " d)" : ""), STATE_CLASS[row.state]);
  field(dl, "Value", label(row.value));
  field(dl, "Weight", row.kind === "system" ? "load " + row.load + " (sum of its members)" : row.weight);
  field(dl, "Due", row.due ? shortDate(row.due.date) + " (" + row.due.hardness + ", " + row.dueDays + " d)" : "none", row.due && row.due.hardness === "hard" ? "due" : "");
  if (row.kind !== "system") field(dl, "Plan", planText(row.plan));
  if (row.system) field(dl, "System", row.system);
  if (row.repo) field(dl, "Repository", row.repo);
  if (row.kind !== "system") field(dl, "Worker", workerText(row.worker), WORKER_CLASS[workerKind(row.worker)]);
  rec.appendChild(dl);
  if (detail && detail.item.id === row.id) {
    if (detail.lastReply) {
      rec.appendChild(el("h2", "", "LAST REPLY"));
      rec.appendChild(el("p", "", detail.lastReply.length > 700 ? detail.lastReply.slice(0, 700) + " …" : detail.lastReply));
    }
    lines(rec, "LOG", detail.log.slice().reverse().map((e) => ({
      when: shortDate(e.time), cls: "ev-" + e.type, what: e.type + (e.text ? ": " + e.text : "") + (e.reason ? " (reason: " + e.reason + ")" : ""),
    })));
  }
}

$("newButton").onclick = () => { creating = !creating; adopting = false; editing = false; renderRecord(); };

// ------------------------------------------------------------------- cycle

let refreshing = false;
let refreshAgain = false;
async function refresh() {
  // A request made while one is in flight runs right after it, so a click
  // is never lost to the poll.
  if (refreshing) { refreshAgain = true; return; }
  refreshing = true;
  try {
    const res = await fetch("/api/board", { signal: AbortSignal.timeout(REQUEST_LIMIT_MS) });
    if (!res.ok) throw new Error(await res.text());
    board = await res.json();
    const sel = selection();
    if (sel.kind === "item") {
      const d = await fetch("/api/items/" + encodeURIComponent(sel.row.id), { signal: AbortSignal.timeout(REQUEST_LIMIT_MS) });
      detail = d.ok ? await d.json() : null;
    }
    renderTop();
    renderList();
    renderCentre();
    // Leave a form the user is filling in alone.
    if (!creating && !adopting && !editing) renderRecord();
  } catch (err) {
    setStatus("Cannot read the board: " + err.message, true);
  } finally {
    refreshing = false;
    if (refreshAgain) { refreshAgain = false; refresh(); }
  }
}

refresh();
setInterval(refresh, 3000);
