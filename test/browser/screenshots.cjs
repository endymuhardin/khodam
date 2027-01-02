// Captures the screenshots shown in the README into docs/screenshots. The
// page runs against the built server and the stand-in for the claude
// executable, on a temporary workspace with invented items, so the terminal
// shows the stand-in's output and not a Claude Code session.
// Run with `make screenshots`.
"use strict";

const { execFileSync, spawn } = require("node:child_process");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const net = require("node:net");
const { chromium } = require("playwright");

const repoRoot = path.resolve(__dirname, "..", "..");
const outDir = path.join(repoRoot, "docs", "screenshots");

function gitRepo(dir) {
  fs.mkdirSync(dir, { recursive: true });
  const git = (...args) => execFileSync("git", args, { cwd: dir });
  git("init", "-q");
  git("config", "user.email", "test@example.invalid");
  git("config", "user.name", "Test");
  git("commit", "-q", "--allow-empty", "-m", "start");
}

function freePort() {
  return new Promise((resolve) => {
    const srv = net.createServer();
    srv.listen(0, "127.0.0.1", () => {
      const { port } = srv.address();
      srv.close(() => resolve(port));
    });
  });
}

const pad = (n) => String(n).padStart(2, "0");
const dayFromNow = (n) => {
  const d = new Date(Date.now() + n * 86400000);
  return d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate());
};
const monthFromNow = (n) => {
  const d = new Date(); d.setDate(1); d.setMonth(d.getMonth() + n);
  return d.getFullYear() + "-" + pad(d.getMonth() + 1);
};

async function main() {
  const root = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), "khodam-shots")));
  const binDir = path.join(root, "bin");
  fs.mkdirSync(binDir);
  execFileSync("go", ["build", "-o", path.join(binDir, "khodam"), "./cmd/khodam"], { cwd: repoRoot });
  execFileSync("go", ["build", "-o", path.join(binDir, "claude"), "./test/fakeclaude"], { cwd: repoRoot });

  const workspace = path.join(root, "ws"), home = path.join(root, "home"), data = path.join(workspace, "notes", "board");
  for (const repo of ["notes", "shop", "billing", "blog", "infra/deploy"]) gitRepo(path.join(workspace, repo));
  for (const d of [path.join(data, "items"), home, path.join(root, "uploads")]) fs.mkdirSync(d, { recursive: true });
  fs.writeFileSync(path.join(root, "coordinator.md"), "coordinate\n");
  // A waiting item dated in the past, to show the days it has waited.
  fs.writeFileSync(path.join(data, "items", "quote-for-the-integrator.json"), JSON.stringify({
    id: "quote-for-the-integrator", title: "Quote for the integrator", kind: "item", state: "waiting", weight: "light",
    value: "unpaid-pursuit", waiting: { on: "their procurement", since: dayFromNow(-9) },
    created: "2031-01-01T00:00:00Z", updated: "2031-01-01T00:00:00Z",
  }));

  const port = await freePort();
  const base = "http://127.0.0.1:" + port;
  const env = { ...process.env, HOME: home, PATH: binDir + ":" + process.env.PATH, FAKE_CLAUDE_STATE: path.join(root, "sessions.json") };
  let log = "";
  const server = spawn(path.join(binDir, "khodam"), ["serve", "-listen", "127.0.0.1:" + port, "-workspace", workspace, "-data", data,
    "-uploads", path.join(root, "uploads"), "-uploads-keep", "1h", "-usage", path.join(root, "usage.json"), "-usage-probe", "off",
    "-coordinator-repo", "notes", "-coordinator-instructions", path.join(root, "coordinator.md"), "-coordinator-context", path.join(root, "coordinator-context.txt"),
    "-rules", path.join(repoRoot, "examples", "rules.json")], { env });
  server.stdout.on("data", (d) => { log += d; });
  server.stderr.on("data", (d) => { log += d; });
  let browser;
  try {
    const api = async (p, body) => {
      const res = await fetch(base + p, body === undefined ? {} : {
        method: "POST", headers: { Origin: base, "Content-Type": "application/json" }, body: JSON.stringify(body),
      });
      const text = await res.text();
      if (!res.ok) throw new Error(p + ": " + res.status + " " + text);
      return JSON.parse(text);
    };
    let ready = false;
    for (let i = 0; i < 100 && !ready; i++) {
      try { ready = Boolean((await (await fetch(base + "/api/board")).json()).coordinator); } catch { /* not listening yet */ }
      if (!ready) await new Promise((r) => setTimeout(r, 100));
    }
    if (!ready) throw new Error("the server did not start");

    const item = (extra) => api("/api/items", {
      title: "", kind: "item", state: "active", weight: "light", value: "own-product", repo: "", task: "", dueDate: "", dueHardness: "",
      system: "", waitingOn: "", instruction: "", reason: "", draft: false, ...extra,
    });
    await item({ title: "Payment stack", kind: "system", weight: "", state: "parked", value: "paid-delivery" });
    await item({ repo: "billing", task: "reconciliation", weight: "heavy", value: "paid-delivery", system: "payment-stack",
      instruction: "WORK through the unmatched settlements", dueDate: dayFromNow(12), dueHardness: "hard" });
    await item({ repo: "billing", task: "ledger-export", value: "paid-delivery", system: "payment-stack",
      instruction: "ASK which export format the auditors want" });
    await item({ repo: "infra/deploy", task: "staging", value: "paid-delivery", system: "payment-stack", state: "parked" });
    await item({ repo: "shop", task: "search-filters", instruction: "OLD3D add filters to the search page" });
    await item({ repo: "blog", task: "post-draft", value: "personal", instruction: "draft the post on idempotent retries",
      dueDate: dayFromNow(20), dueHardness: "soft" });
    await item({ title: "Renew the domain", state: "parked", value: "obligation", dueDate: dayFromNow(9), dueHardness: "hard" });
    await item({ title: "Learn the new framework", state: "parked", value: "capacity-building" });
    await item({ repo: "shop", task: "loyalty-points", state: "parked", weight: "heavy" });
    for (const [id, earliest, length] of [["billing-reconciliation", 0, "months"], ["billing-ledger-export", 0, "weeks"],
      ["deploy-staging", 2, "weeks"], ["shop-search-filters", 0, "weeks"], ["blog-post-draft", 0, "weeks"],
      ["shop-loyalty-points", 3, "long"], ["learn-the-new-framework", 5, "months"]]) {
      await api("/api/items/" + id + "/edit", { planEarliest: monthFromNow(earliest), planLength: length });
    }
    await api("/api/items/billing-reconciliation/note", { text: "Settlement file for the 3rd has 14 unmatched rows." });

    browser = await chromium.launch();
    const context = await browser.newContext({ viewport: { width: 1440, height: 860 }, deviceScaleFactor: 2 });
    const page = await context.newPage();
    const errors = [];
    page.on("pageerror", (err) => errors.push(String(err)));
    await page.goto(base + "/");
    const row = (name) => page.locator("#list .row", { hasText: name });
    const terminalShows = (text) => page.locator("#term .xterm-rows").filter({ hasText: text }).first().waitFor({ timeout: 8000 });
    const shot = async (name) => {
      await page.waitForTimeout(400);
      await page.screenshot({ path: path.join(outDir, name + ".png") });
    };
    fs.mkdirSync(outDir, { recursive: true });

    await terminalShows("FAKE SESSION notes:coordinator");
    await shot("overview");
    await row("billing:ledger-export").click();
    await terminalShows("FAKE SESSION billing:ledger-export");
    await shot("worker");
    await row("Plan").click();
    await page.locator("#status").filter({ hasText: "Plan" }).waitFor({ timeout: 8000 });
    await shot("plan");
    if (errors.length) throw new Error("script errors in the page: " + errors.join("; "));
  } catch (err) {
    console.error("server log:\n" + log);
    throw err;
  } finally {
    if (browser) await browser.close();
    server.kill("SIGKILL");
    fs.rmSync(root, { recursive: true, force: true });
  }
}

main().catch((err) => { console.error(err); process.exit(1); });
