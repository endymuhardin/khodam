"use strict";

const listEl = document.getElementById("list");
const statusEl = document.getElementById("status");
const stopEl = document.getElementById("stop");
const resumeEl = document.getElementById("resume");

// A session whose process has ended carries no status.
const ended = (s) => s.state === "stopped" || s.state === "failed" || !s.status;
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
term.open(document.getElementById("term"));
fit.fit();
dark.addEventListener("change", (e) => { term.options.theme = e.matches ? themes.dark : themes.light; });

const encoder = new TextEncoder();
let socket = null;
let selectedId = null;

function setStatus(text, isError) {
  statusEl.textContent = text;
  statusEl.classList.toggle("error", Boolean(isError));
}

function sendResize() {
  if (socket && socket.readyState === WebSocket.OPEN) {
    socket.send(JSON.stringify({ type: "resize", cols: term.cols, rows: term.rows }));
  }
}

term.onData((data) => {
  if (socket && socket.readyState === WebSocket.OPEN) socket.send(encoder.encode(data));
});
term.onResize(sendResize);
new ResizeObserver(() => fit.fit()).observe(document.getElementById("term"));

function closeSocket() {
  if (socket) {
    socket.onclose = null;
    socket.close();
    socket = null;
  }
}

// select shows a session in the pane. A running one is attached. An ended
// one is only shown as ended: resuming it starts its process again, so that
// takes the Resume button.
function select(session) {
  if (!ended(session)) return attach(session);
  closeSocket();
  selectedId = session.id;
  term.reset();
  setStatus(session.name + "  ·  " + session.state + ", not running. Resume continues its conversation.");
  render(lastSessions);
}

function attach(session) {
  closeSocket();
  selectedId = session.id;
  term.reset();
  setStatus("Attaching to " + session.name + " …");
  const ws = new WebSocket("ws://" + location.host + "/ws/attach?id=" + encodeURIComponent(session.id));
  ws.binaryType = "arraybuffer";
  ws.onopen = () => {
    setStatus(session.name + "  ·  " + session.cwd);
    sendResize();
    term.focus();
  };
  ws.onmessage = (e) => term.write(new Uint8Array(e.data));
  ws.onerror = () => setStatus("Connection to " + session.name + " failed. See the server log.", true);
  ws.onclose = async (e) => {
    if (socket !== ws) return;
    socket = null;
    await refresh();
    const now = lastSessions.find((s) => s.id === session.id);
    if (selectedId !== session.id) return;
    if (!now) {
      selectedId = null;
      term.reset();
      setStatus(session.name + " is no longer listed.");
    } else if (ended(now)) {
      select(now);
    } else if (e.reason === "detached") {
      // Exiting from inside should have ended the session; the server could
      // not stop it.
      term.reset();
      setStatus(session.name + " was exited but could not be stopped and is still running. See the server log.", true);
    } else {
      setStatus("Connection to " + session.name + " closed" + (e.reason ? ": " + e.reason : "") + ". The session is still running; use Reconnect.", true);
    }
    render(lastSessions);
  };
  socket = ws;
  render(lastSessions);
}

// Images dropped on or pasted into the page are stored by the server; the
// stored path is then typed into the session, as a terminal does on a drop.
async function sendImages(files) {
  const images = [...files].filter((f) => f.type.startsWith("image/"));
  if (images.length === 0) return false;
  if (!socket || socket.readyState !== WebSocket.OPEN) {
    setStatus("Select a session before adding an image.", true);
    return true;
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
  return true;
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

// The list's width is set by dragging the divider and kept per browser.
const divider = document.getElementById("divider");
const WIDTH_KEY = "khodam.sideWidth";
function setSideWidth(px) {
  const width = Math.max(160, Math.min(px, window.innerWidth - 320));
  document.body.style.setProperty("--side", width + "px");
  return width;
}
const savedWidth = Number(localStorage.getItem(WIDTH_KEY));
if (savedWidth > 0) setSideWidth(savedWidth);
divider.addEventListener("pointerdown", (e) => {
  e.preventDefault();
  divider.setPointerCapture(e.pointerId);
  const move = (ev) => localStorage.setItem(WIDTH_KEY, String(setSideWidth(ev.clientX)));
  const up = () => {
    divider.removeEventListener("pointermove", move);
    divider.removeEventListener("pointerup", up);
  };
  divider.addEventListener("pointermove", move);
  divider.addEventListener("pointerup", up);
});

let lastSessions = [];

function group(title, sessions) {
  if (sessions.length === 0) return;
  const h = document.createElement("h2");
  h.textContent = title + " (" + sessions.length + ")";
  listEl.appendChild(h);
  for (const s of sessions) {
    const b = document.createElement("button");
    b.textContent = s.name;
    b.title = s.name;
    if (s.state === "blocked") b.classList.add("need");
    if (s.id && s.id === selectedId) b.classList.add("selected");
    if (s.kind === "background") b.onclick = () => select(s);
    else b.disabled = true;
    listEl.appendChild(b);
  }
}

function render(sessions) {
  listEl.replaceChildren();
  const bg = sessions.filter((s) => s.kind === "background");
  group("NEEDS YOU", bg.filter((s) => s.state === "blocked"));
  group("WORKING", bg.filter((s) => s.state === "working"));
  group("IDLE", bg.filter((s) => s.state === "done" && !ended(s)));
  group("STOPPED", bg.filter(ended));
  group("UNTRACKED", sessions.filter((s) => s.kind !== "background"));
  const current = bg.find((s) => s.id === selectedId);
  // A session can end a moment after its view closed; keep the bar current.
  if (current && ended(current) && !socket) {
    setStatus(current.name + "  ·  " + current.state + ", not running. Resume continues its conversation.");
  }
  stopEl.hidden = !current || ended(current);
  const connected = socket && socket.readyState <= WebSocket.OPEN;
  resumeEl.hidden = !current || Boolean(connected);
  resumeEl.textContent = current && ended(current) ? "Resume" : "Reconnect";
  const need = bg.filter((s) => s.state === "blocked").length;
  document.title = (need ? "(" + need + ") " : "") + "Khodam";
}

async function refresh() {
  try {
    const res = await fetch("/api/sessions");
    if (!res.ok) throw new Error(await res.text());
    lastSessions = await res.json();
    render(lastSessions);
  } catch (err) {
    listEl.replaceChildren();
    const h = document.createElement("h2");
    h.textContent = "Cannot list sessions: " + err.message;
    listEl.appendChild(h);
  }
}

async function post(url, body) {
  const res = await fetch(url, {
    method: "POST",
    headers: body ? { "Content-Type": "application/json" } : {},
    body: body ? JSON.stringify(body) : undefined,
  });
  if (!res.ok) throw new Error(await res.text());
  return res.json();
}

stopEl.onclick = async () => {
  const s = lastSessions.find((x) => x.id === selectedId);
  if (!s || !window.confirm("Stop " + s.name + "? Its conversation is kept and attaching again resumes it.")) return;
  try {
    await post("/api/workers/" + encodeURIComponent(s.id) + "/stop");
    setStatus("Stopped " + s.name);
    await refresh();
  } catch (err) {
    setStatus("Not stopped: " + err.message, true);
  }
};

resumeEl.onclick = () => {
  const s = lastSessions.find((x) => x.id === selectedId);
  if (s) attach(s);
};

const newForm = document.getElementById("new");
const newError = document.getElementById("newError");
newForm.onsubmit = async (e) => {
  e.preventDefault();
  newError.textContent = "";
  try {
    const { id } = await post("/api/workers", {
      repo: document.getElementById("newRepo").value.trim(),
      task: document.getElementById("newTask").value.trim(),
      instruction: document.getElementById("newInstruction").value,
    });
    newForm.reset();
    await refresh();
    const started = lastSessions.find((s) => s.id === id);
    if (started) attach(started);
  } catch (err) {
    newError.textContent = err.message;
  }
};

async function loadRepos() {
  const res = await fetch("/api/repos");
  if (!res.ok) { newError.textContent = "Cannot list repositories: " + (await res.text()); return; }
  const list = document.getElementById("repos");
  for (const repo of await res.json()) {
    const o = document.createElement("option");
    o.value = repo;
    list.appendChild(o);
  }
}

loadRepos();
refresh();
setInterval(refresh, 3000);
