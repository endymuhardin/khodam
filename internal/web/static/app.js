"use strict";

const listEl = document.getElementById("list");
const statusEl = document.getElementById("status");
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

function attach(session) {
  if (socket) {
    socket.onclose = null;
    socket.close();
  }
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
  ws.onclose = (e) => {
    if (socket !== ws) return;
    socket = null;
    setStatus("Detached from " + session.name + (e.reason ? ": " + e.reason : ""), e.code !== 1000);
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

let lastSessions = [];

function group(title, sessions) {
  if (sessions.length === 0) return;
  const h = document.createElement("h2");
  h.textContent = title + " (" + sessions.length + ")";
  listEl.appendChild(h);
  for (const s of sessions) {
    const b = document.createElement("button");
    b.textContent = s.name;
    b.title = s.cwd;
    if (s.state === "blocked") b.classList.add("need");
    if (s.id && s.id === selectedId) b.classList.add("selected");
    if (s.kind === "background") b.onclick = () => attach(s);
    else b.disabled = true;
    listEl.appendChild(b);
  }
}

function render(sessions) {
  listEl.replaceChildren();
  const bg = sessions.filter((s) => s.kind === "background");
  group("NEEDS YOU", bg.filter((s) => s.state === "blocked"));
  group("WORKING", bg.filter((s) => s.state === "working"));
  group("OTHER", bg.filter((s) => s.state !== "blocked" && s.state !== "working"));
  group("UNTRACKED", sessions.filter((s) => s.kind !== "background"));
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

refresh();
setInterval(refresh, 3000);
