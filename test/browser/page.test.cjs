// Browser tests of the page against the built server and the stand-in for
// the claude executable. Run with test/browser/run.sh.
"use strict";

const { test, before, after } = require("node:test");
const assert = require("node:assert/strict");
const { execFileSync, spawn } = require("node:child_process");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const net = require("node:net");
const { chromium } = require("playwright");

const repoRoot = path.resolve(__dirname, "..", "..");
let binDir;
let browser;

before(async () => {
  binDir = fs.mkdtempSync(path.join(os.tmpdir(), "khodam-bin"));
  execFileSync("go", ["build", "-o", path.join(binDir, "khodam"), "./cmd/khodam"], { cwd: repoRoot });
  execFileSync("go", ["build", "-o", path.join(binDir, "claude"), "./test/fakeclaude"], { cwd: repoRoot });
  browser = await chromium.launch();
});

after(async () => {
  await browser.close();
  fs.rmSync(binDir, { recursive: true, force: true });
});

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

// start brings up a server on a fresh workspace and opens the page.
async function start(t, prepare) {
  const root = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), "khodam-page")));
  const e = { root, workspace: path.join(root, "ws"), home: path.join(root, "home") };
  e.data = path.join(e.workspace, "notes", "board");
  gitRepo(path.join(e.workspace, "notes"));
  gitRepo(path.join(e.workspace, "alpha"));
  gitRepo(path.join(e.workspace, "group", "beta"));
  for (const d of [e.data, e.home, path.join(root, "uploads")]) fs.mkdirSync(d, { recursive: true });
  fs.writeFileSync(path.join(root, "coordinator.md"), "coordinate\n");
  if (prepare) prepare(e);

  const port = await freePort();
  e.base = "http://127.0.0.1:" + port;
  e.env = { ...process.env, HOME: e.home, PATH: binDir + ":" + process.env.PATH, FAKE_CLAUDE_STATE: path.join(root, "sessions.json") };
  let log = "";
  const server = spawn(path.join(binDir, "khodam"), ["serve", "-listen", "127.0.0.1:" + port, "-workspace", e.workspace, "-data", e.data,
    "-uploads", path.join(root, "uploads"), "-uploads-keep", "1h", "-usage", path.join(root, "usage.json"), "-usage-probe", "off", "-coordinator-repo", "notes", "-coordinator-instructions", path.join(root, "coordinator.md"), "-coordinator-context", path.join(root, "coordinator-context.txt"), "-rules", path.join(__dirname, "..", "..", "examples", "rules.json")], { env: e.env });
  server.stdout.on("data", (d) => { log += d; });
  server.stderr.on("data", (d) => { log += d; });

  const context = await browser.newContext({ viewport: { width: 1500, height: 900 } });
  e.page = await context.newPage();
  const pageErrors = [];
  e.page.on("pageerror", (err) => pageErrors.push(String(err)));
  t.after(async () => {
    await context.close();
    server.kill("SIGKILL");
    fs.rmSync(root, { recursive: true, force: true });
    assert.deepEqual(pageErrors, [], "script errors in the page\nserver log:\n" + log);
  });

  e.api = async (p, body) => {
    const res = await fetch(e.base + p, body === undefined ? {} : {
      method: "POST", headers: { Origin: e.base, "Content-Type": "application/json" }, body: JSON.stringify(body),
    });
    const text = await res.text();
    assert.ok(res.ok, p + ": " + res.status + " " + text);
    return JSON.parse(text);
  };
  for (let i = 0; i < 100; i++) {
    try {
      const b = await (await fetch(e.base + "/api/board")).json();
      if (b.coordinator) break;
    } catch { /* not listening yet */ }
    await new Promise((r) => setTimeout(r, 100));
  }
  await e.page.goto(e.base + "/");
  return e;
}

const item = (repo, task, weight, extra) => ({
  title: "", kind: "item", state: "active", weight, value: "own-product", repo, task, dueDate: "", dueHardness: "",
  system: "", waitingOn: "", instruction: "do " + task, reason: "", draft: false, ...extra,
});

const row = (page, name) => page.locator("#list .row", { hasText: name });
const terminal = (page) => page.locator("#term .xterm-rows");
const expectText = (locator, text) => locator.filter({ hasText: text }).first().waitFor({ timeout: 8000 });
async function typeInTerminal(page, text) {
  await page.locator("#term").click();
  await page.keyboard.type(text);
  await page.keyboard.press("Enter");
}
// The list groups, as [heading, [row names]].
async function groups(page) {
  return page.evaluate(() => {
    const out = [];
    for (const n of document.querySelectorAll("#list > *")) {
      if (n.tagName === "H2") out.push([n.textContent, []]);
      else if (out.length) out[out.length - 1][1].push(n.querySelector(".name").textContent);
    }
    return out;
  });
}
const group = async (page, title) => ((await groups(page)).find(([h]) => h.includes(title)) || [null, null])[1];

test("opens on the coordinator with its session and the overview", async (t) => {
  const { page } = await start(t);
  await expectText(terminal(page), "FAKE SESSION notes:coordinator");
  assert.match(await row(page, "Coordinator").getAttribute("class"), /selected/);
  await expectText(page.locator("#load"), "Load 0/8");
  await expectText(page.locator("#deadline"), "No hard deadline");
  const overview = await page.locator("#record").innerText();
  for (const heading of ["Overview", "DEADLINES, NEXT 14 DAYS", "WAITING ON OTHERS", "FILED TODAY"]) assert.ok(overview.includes(heading), heading);
  assert.equal(await page.title(), "Khodam");
  // The coordinator's session reported the plan usage when it started.
  const usage = await page.locator("#usage").innerText();
  assert.match(usage, /Claude\s+5h 24% to \d\d:\d\d\s+·\s+7d 41% to \d+ [A-Z][a-z]{2} \d\d:\d\d\s+·\s+(just now|1 min ago)/, usage);
  const box = await page.locator("#usage").boundingBox();
  assert.ok(box.x + box.width > 1500 - 20, "usage sits at the right edge of the top bar");
  assert.equal(await page.locator("#favicon").getAttribute("href"), "favicon.svg");
  for (const icon of ["favicon.svg", "favicon-need.svg"]) {
    assert.equal(await page.evaluate(async (u) => (await fetch(u)).headers.get("Content-Type"), icon), "image/svg+xml", icon);
  }
  assert.equal(await page.locator("h2", { hasText: "STOPPED" }).count(), 0);
  // The three zones fill the window down to its bottom edge.
  for (const zone of ["#list", "#centre", "#side"]) {
    const box = await page.locator(zone).boundingBox();
    assert.equal(Math.round(box.y + box.height), 900, zone + " ends at " + (box.y + box.height));
  }
  // What is typed reaches the session.
  await typeInTerminal(page, "file this note");
  await expectText(terminal(page), "You said: file this note");
});

test("the New form requires weight and value, then creates the item and shows its worker", async (t) => {
  const { page } = await start(t);
  await page.click("#newButton");
  await page.fill("#f-repo", "group/beta");
  await page.fill("#f-task", "first-task");
  await page.fill("#f-instruction", "begin the first task");
  await page.click("form.fields button:has-text('Start')");
  await expectText(page.locator(".formError"), "Choose a weight");
  await page.check("input[name=weight][value=heavy]");
  await page.click("form.fields button:has-text('Start')");
  await expectText(page.locator(".formError"), "Choose a value");
  assert.equal(await page.locator("#f-value").inputValue(), "", "no value is preselected");
  await page.selectOption("#f-value", "paid-delivery");
  await page.fill("#f-dueDate", "2031-04-01");
  await page.click("form.fields button:has-text('Start')");
  await expectText(page.locator(".formError"), "invalid due hardness");
  await page.check("input[name=dueHardness][value=hard]");
  await page.click("form.fields button:has-text('Start')");

  await expectText(terminal(page), "FAKE SESSION beta:first-task");
  assert.deepEqual(await group(page, "ACTIVE"), ["beta:first-task"]);
  assert.match(await row(page, "beta:first-task").getAttribute("class"), /selected/);
  assert.equal(await row(page, "beta:first-task").locator(".meta").innerText(), "▮▮");
  assert.equal(await row(page, "beta:first-task").getAttribute("title"), "beta:first-task");
  await expectText(page.locator("#load"), "Load 2/8");
  assert.equal(await page.locator("#load").getAttribute("class"), "calm");
  await expectText(page.locator("#deadline"), "beta:first-task, 1 Apr");
  const record = await page.locator("#record").innerText();
  for (const text of ["Paid delivery", "heavy", "1 Apr (hard", "group/beta", "Reply to: begin the first task", "created"]) assert.ok(record.includes(text), text + "\n" + record);
  // Park is in the item's header; Stop worker is above the terminal.
  assert.equal(await page.locator("#record .itemHead button", { hasText: "Park" }).count(), 1);
  assert.equal(await page.locator("#barButtons button", { hasText: "Stop worker" }).count(), 1);
});

test("a worker's question moves the item to Needs you and into the tab title and icon", async (t) => {
  const { page, api } = await start(t);
  await api("/api/items", item("alpha", "chat", "light"));
  await row(page, "alpha:chat").click();
  await expectText(terminal(page), "FAKE SESSION alpha:chat");
  await typeInTerminal(page, "/ask");
  await page.waitForFunction(() => document.title === "(1) Khodam", null, { timeout: 8000 });
  assert.equal(await page.locator("#favicon").getAttribute("href"), "favicon-need.svg");
  assert.deepEqual(await group(page, "NEEDS YOU"), ["alpha:chat"]);
  assert.deepEqual(await group(page, "ACTIVE"), []);
  await typeInTerminal(page, "the second one");
  await page.waitForFunction(() => document.title === "Khodam", null, { timeout: 8000 });
  assert.equal(await page.locator("#favicon").getAttribute("href"), "favicon.svg");
  assert.equal(await group(page, "NEEDS YOU"), null);
  // Selecting something else leaves the worker running.
  await row(page, "Coordinator").click();
  await expectText(terminal(page), "FAKE SESSION notes:coordinator");
  const b = await api("/api/board");
  assert.equal(b.items[0].worker.running, true);
});

test("/exit ends the session; the item stays and offers Resume", async (t) => {
  const { page, api } = await start(t);
  await api("/api/items", item("alpha", "short", "light"));
  await row(page, "alpha:short").click();
  await expectText(terminal(page), "FAKE SESSION alpha:short");
  await typeInTerminal(page, "/exit");
  await expectText(page.locator("#status"), "stopped; its conversation is kept");
  assert.equal(await page.locator("#term").isHidden(), true);
  // It stays ended across the next polls; nothing attaches to it again.
  await new Promise((r) => setTimeout(r, 4000));
  assert.equal(await page.locator("#term").isHidden(), true);
  assert.equal((await api("/api/board")).items[0].worker.running, false);
  assert.deepEqual(await group(page, "ACTIVE"), ["alpha:short"]);
  assert.doesNotMatch(await row(page, "alpha:short").getAttribute("class"), /\brun\b/);
  await expectText(page.locator("#note"), "Its worker has stopped");
  await expectText(page.locator("#note"), "WORKER'S LAST REPLY");
  await page.click("#barButtons button:has-text('Resume')");
  await expectText(terminal(page), "FAKE SESSION alpha:short");
  await expectText(page.locator("#status"), "idle");
});

test("a view lost while its session runs opens again by itself; one lost at once offers Reconnect", async (t) => {
  const e = await start(t);
  const { page, api } = e;
  await api("/api/items", item("alpha", "steady", "light"));
  await row(page, "alpha:steady").click();
  await expectText(terminal(page), "FAKE SESSION alpha:steady");
  await typeInTerminal(page, "hello");
  await expectText(terminal(page), "You said: hello");
  const id = (await api("/api/board")).items[0].worker.id;
  // Ending the attach client drops the view the way a sleeping laptop or a
  // restarted server does: the session itself keeps running.
  const dropView = () => execFileSync("pkill", ["-f", path.join(binDir, "claude") + " attach " + id]);
  await new Promise((r) => setTimeout(r, 5500));
  dropView();
  // The new view starts from an empty terminal.
  await page.waitForFunction(() => {
    const text = document.querySelector("#term .xterm-rows").textContent;
    return text.includes("FAKE SESSION alpha:steady") && !text.includes("You said: hello");
  }, null, { timeout: 8000 });
  assert.equal(await page.locator("#barButtons button:has-text('Reconnect')").count(), 0);
  assert.equal((await api("/api/board")).items[0].worker.running, true);

  dropView();
  await page.locator("#barButtons button:has-text('Reconnect')").waitFor({ timeout: 8000 });
  await expectText(page.locator("#status"), "closed while it is still running");
  await page.click("#barButtons button:has-text('Reconnect')");
  await expectText(terminal(page), "FAKE SESSION alpha:steady");
});

test("a board request that gets no answer does not stop the page", async (t) => {
  const e = await start(t);
  const { page, api } = e;
  await expectText(terminal(page), "FAKE SESSION notes:coordinator");
  const held = [];
  await page.route("**/api/board", (route) => { held.push(route); });
  // The page gives a request up after eight seconds.
  await page.locator("#status").filter({ hasText: "Cannot read the board" }).waitFor({ timeout: 15000 });
  await page.unroute("**/api/board");
  for (const route of held) await route.abort().catch(() => {});
  await api("/api/items", item("alpha", "after", "light"));
  await row(page, "alpha:after").waitFor({ timeout: 8000 });
});

test("parking a hard deadline asks why; the parked item shows its handoff note", async (t) => {
  const { page, api } = await start(t);
  await api("/api/items", item("alpha", "report", "heavy", { dueDate: "2031-05-05", dueHardness: "hard" }));
  await row(page, "alpha:report").click();
  await page.click("#record .itemHead button:has-text('Park')");
  await expectText(page.locator("#reasonQuestion"), "hard deadline on 2031-05-05");
  await page.click("#reasonCancel");
  assert.deepEqual(await group(page, "ACTIVE"), ["alpha:report"], "cancelling leaves the item active");

  await page.click("#record .itemHead button:has-text('Park')");
  await page.fill("#reasonText", "waiting for the figures");
  await page.click("#reasonOk");
  await expectText(page.locator("#list h2"), "PARKED (1)");
  assert.deepEqual(await group(page, "PARKED"), [], "Parked is collapsed");
  await expectText(page.locator("#load"), "Load 0/8");
  await expectText(page.locator("#note"), "Reply to: do report");
  await expectText(page.locator("#record"), "parked (reason: waiting for the figures)");
  await page.locator("#list h2", { hasText: "PARKED" }).click();
  assert.deepEqual(await group(page, "PARKED"), ["alpha:report"]);

  // Activated again, the item offers to resume its worker's conversation.
  await page.click("#record .itemHead button:has-text('Activate')");
  await expectText(page.locator("#load"), "Load 2/8");
  await page.click("#barButtons button:has-text('Resume')");
  await expectText(terminal(page), "FAKE SESSION alpha:report");
});

test("an active item without a session offers to start its worker", async (t) => {
  const { page, api } = await start(t);
  await api("/api/items", item("alpha", "later", "light", { state: "parked", instruction: "" }));
  await api("/api/items/alpha-later/activate", {});
  await page.reload();
  await row(page, "alpha:later").click();
  await expectText(page.locator("#note"), "START ITS WORKER");
  // Typing survives the periodic redraw, with the cursor where it was.
  await page.click("#startInstruction");
  await page.keyboard.type("begin w");
  await page.keyboard.press("ArrowLeft");
  await page.evaluate(() => { document.getElementById("startInstruction").marked = true; });
  await page.waitForFunction(() => !document.getElementById("startInstruction").marked, null, { timeout: 8000 });
  await page.keyboard.type("no");
  assert.equal(await page.inputValue("#startInstruction"), "begin now");
  // Text typed for one item does not appear on another.
  await api("/api/items", item("alpha", "other", "light", { state: "parked", instruction: "" }));
  await api("/api/items/alpha-other/activate", {});
  await row(page, "alpha:other").click();
  await expectText(page.locator("#status"), "alpha:other");
  assert.equal(await page.inputValue("#startInstruction"), "");
  await row(page, "alpha:later").click();
  await expectText(page.locator("#status"), "alpha:later");
  await page.fill("#startInstruction", "begin now");
  await page.click("#note button:has-text('Start worker')");
  await expectText(terminal(page), "FAKE SESSION alpha:later");
});

test("an item without a worker shows its state, due date and newest notes", async (t) => {
  const { page, api } = await start(t);
  await api("/api/items", item("", "", "light", { title: "Health check", instruction: "", dueDate: "2031-05-05", dueHardness: "hard" }));
  for (const text of ["first note", "second note", "third note", "fourth note"]) await api("/api/items/health-check/note", { text });
  await api("/api/items", item("", "", "light", { title: "Quiet one", instruction: "" }));
  await api("/api/items", item("", "", "light", { title: "Visa letter", state: "waiting", waitingOn: "the embassy", instruction: "" }));
  await page.reload();
  await row(page, "Health check").click();
  await expectText(page.locator("#status"), "Health check  ·  active, no worker");
  const note = page.locator("#note");
  await expectText(note, "Active since ");
  const text = await note.innerText();
  for (const want of ["ITEM", "Due 5 May (hard, ", "No worker: the item has no repository and is tracked by its notes.", "LATEST NOTES", "fourth note", "third note", "second note"]) {
    assert.ok(text.includes(want), want + " missing in:\n" + text);
  }
  assert.ok(!text.includes("first note"), "only the newest notes are shown");
  assert.ok(text.indexOf("fourth note") < text.indexOf("second note"), "newest first");
  assert.doesNotMatch(await row(page, "Health check").getAttribute("class"), /\brun\b/);
  assert.match(await row(page, "Coordinator").getAttribute("class"), /\brun\b/);

  await row(page, "Quiet one").click();
  await expectText(note, "No notes yet.");
  await expectText(note, "No due date");
  await row(page, "Visa letter").click();
  await expectText(note, "Waiting on the embassy since ");
});

test("a start that fails keeps its error and the typed instruction on screen", async (t) => {
  const { page, api } = await start(t, (e) => fs.writeFileSync(path.join(e.workspace, "alpha", ".untrusted"), ""));
  await api("/api/items", item("alpha", "later", "light", { state: "parked", instruction: "" }));
  await api("/api/items/alpha-later/activate", {});
  await page.reload();
  await row(page, "alpha:later").click();
  await page.fill("#startInstruction", "begin now");
  await page.click("#note button:has-text('Start worker')");
  await expectText(page.locator("#startError"), "Workspace not trusted");
  // Still there after the pane has been redrawn twice.
  for (let i = 0; i < 2; i++) {
    await page.evaluate(() => { document.getElementById("startError").marked = true; });
    await page.waitForFunction(() => !document.getElementById("startError").marked, null, { timeout: 8000 });
  }
  await expectText(page.locator("#startError"), "Workspace not trusted");
  assert.equal(await page.inputValue("#startInstruction"), "begin now");
});

test("the plan shows placed items across twelve months, with load per month, and the rest as not placed", async (t) => {
  const { page, api } = await start(t);
  const month = (n) => {
    const d = new Date(); d.setDate(1); d.setMonth(d.getMonth() + n);
    return d.getFullYear() + "-" + String(d.getMonth() + 1).padStart(2, "0");
  };
  const parked = (title, weight, value, extra) => api("/api/items", item("", "", weight, { title, value, state: "parked", instruction: "", ...extra }));
  await parked("Payment hub", "heavy", "paid-delivery");
  await parked("Learn the new framework", "light", "capacity-building", { dueDate: month(3) + "-10", dueHardness: "hard" });
  await parked("Overdue start", "light", "capacity-building");
  await parked("Tidy the garage", "light", "personal");
  await api("/api/items", item("alpha", "tool", "heavy"));
  await api("/api/items/payment-hub/edit", { planEarliest: month(2), planLength: "months" });
  await api("/api/items/learn-the-new-framework/edit", { planEarliest: month(1), planLength: "weeks" });
  await api("/api/items/overdue-start/edit", { planEarliest: month(-4), planLength: "weeks" });
  await api("/api/items/alpha-tool/edit", { planEarliest: month(-9), planLength: "months" });
  await page.reload();
  await row(page, "Plan").click();
  await expectText(page.locator("#status"), "Plan");
  await page.locator("#plan").waitFor();
  assert.equal(await page.locator("#plan tr").first().locator("th").count(), 13);
  const cells = (name) => page.locator("#plan tr.placed", { hasText: name }).locator("td:not(.name)")
    .evaluateAll((tds) => tds.map((td) => (td.className === "sure" ? "S" : td.className === "maybe" ? "m" : ".") + td.textContent).join(""));
  assert.equal(await cells("Payment hub"), "..SSmmm.....", "sure for two months from its start, possible up to five");
  assert.equal(await cells("Learn the new framework"), ".S..◆........", "the due date is marked in its month");
  assert.equal(await cells("Overdue start"), "S...........", "one that is not active starts no earlier than this month");
  assert.equal(await cells("alpha:tool"), "S...........", "an active item is at least in this month");
  const groups = await page.locator("#plan th.group").allInnerTexts();
  assert.deepEqual(groups, ["PAID DELIVERY", "OWN PRODUCT", "CAPACITY BUILDING"]);
  const sum = (name) => page.locator("#plan tr.sum", { hasText: name }).locator("td:not(.name)").allInnerTexts();
  assert.deepEqual(await sum("Load, likely"), ["3", "1", "2", "2", "", "", "", "", "", "", "", ""]);
  assert.deepEqual(await sum("Load, at most"), ["3", "1", "2", "2", "2", "2", "2", "", "", "", "", ""]);
  await expectText(page.locator("#note"), "NOT PLACED (1)");
  await expectText(page.locator("#note .unplaced"), "Tidy the garage");

  // The edit form places an item; a row in the plan opens the item.
  await page.locator("#note .unplaced", { hasText: "Tidy the garage" }).click();
  await expectText(page.locator("#record"), "not placed");
  await page.locator("#record .itemHead button", { hasText: "Edit" }).click();
  await page.fill("#f-planEarliest", month(5));
  await page.check("#f-planLength input[value=long]");
  await page.click("#record button:has-text('Save')");
  await expectText(page.locator("#record"), "6 to 12 months");
  await row(page, "Plan").click();
  await page.locator("#plan tr.placed", { hasText: "Tidy the garage" }).waitFor();
  assert.equal(await cells("Tidy the garage"), ".....SSSSSSm");
  await expectText(page.locator("#note"), "NOT PLACED (0)");
  await page.locator("#plan td.name", { hasText: "Payment hub" }).click();
  await expectText(page.locator("#record .itemHead h1"), "Payment hub");
});

test("the right pane folds to a strip, gives its room to the terminal, and stays folded after a reload", async (t) => {
  const { page, api } = await start(t);
  await api("/api/items", item("alpha", "quote", "light"));
  await row(page, "alpha:quote").click();
  await expectText(terminal(page), "FAKE SESSION alpha:quote");
  const width = async (sel) => (await page.locator(sel).boundingBox()).width;
  const cols = () => page.evaluate(() => term.cols);
  const openTerm = await width("#term"), openCols = await cols();
  assert.equal(await page.locator("#recordToggle").innerText(), "»");

  await page.click("#recordToggle");
  assert.equal(await page.locator("#record").isVisible(), false);
  assert.equal(await page.locator("#newButton").isVisible(), false);
  assert.equal(await width("#side"), 34);
  assert.equal(await width("#term"), openTerm + 330 - 34);
  await page.waitForFunction((n) => term.cols > n, openCols, { timeout: 5000 });
  assert.equal(await page.locator("#recordToggle").innerText(), "«");

  await page.reload();
  await page.locator("#list h2").first().waitFor();
  assert.equal(await page.locator("#record").isVisible(), false, "still folded after a reload");
  await row(page, "alpha:quote").click();
  await expectText(terminal(page), "FAKE SESSION alpha:quote");

  await page.click("#recordToggle");
  await expectText(page.locator("#record"), "alpha:quote");
  assert.equal(await page.locator("#newButton").isVisible(), true);
  assert.equal(await width("#term"), openTerm);
  await page.waitForFunction((n) => term.cols === n, openCols, { timeout: 5000 });
});

test("Waiting and Close are done from the item record", async (t) => {
  const { page, api } = await start(t);
  await api("/api/items", item("alpha", "quote", "light"));
  await row(page, "alpha:quote").click();
  await expectText(terminal(page), "FAKE SESSION alpha:quote");
  const head = (name) => page.locator("#record .itemHead button", { hasText: new RegExp("^" + name + "$") });

  await head("Waiting").click();
  await expectText(page.locator("#reasonQuestion"), "Who or what is alpha:quote waiting on? Its worker is stopped");
  await page.click("#reasonCancel");
  assert.deepEqual(await group(page, "ACTIVE"), ["alpha:quote"], "cancelling leaves the item active");
  await head("Waiting").click();
  await page.fill("#reasonText", "the client's procurement");
  await page.click("#reasonOk");
  await page.waitForFunction(() => [...document.querySelectorAll("#list h2")].some((h) => h.textContent === "WAITING (1)"), null, { timeout: 8000 });
  assert.deepEqual(await group(page, "WAITING"), ["alpha:quote"]);
  assert.equal(await row(page, "alpha:quote").locator(".meta").innerText(), "0 d");
  await expectText(page.locator("#record"), "waiting, on the client's procurement");
  await expectText(page.locator("#note"), "Waiting on the client's procurement since");
  await expectText(page.locator("#load"), "Load 0/8");
  assert.equal((await api("/api/board")).items[0].worker.running, false, "its worker is stopped");
  assert.equal(await head("Waiting").count(), 0, "a waiting item offers no Waiting button");
  assert.equal(await head("Activate").count(), 1);

  await head("Close").click();
  await expectText(page.locator("#reasonQuestion"), "Close alpha:quote? It leaves the board");
  await page.click("#reasonCancel");
  assert.equal((await api("/api/board")).items.length, 1, "cancelling closes nothing");
  await head("Close").click();
  await page.fill("#reasonText", "won, order signed");
  await page.click("#reasonOk");
  await row(page, "alpha:quote").waitFor({ state: "detached", timeout: 8000 });
  assert.equal((await api("/api/board")).items.length, 0);
  assert.match(await row(page, "Coordinator").getAttribute("class"), /selected/);
  await expectText(page.locator("#record"), "close alpha-quote");
});

test("parked items are ordered by due date and one due soon shows while Parked is folded", async (t) => {
  const { page, api } = await start(t);
  const inDays = (n) => {
    const d = new Date(Date.now() + n * 86400000);
    return d.getFullYear() + "-" + String(d.getMonth() + 1).padStart(2, "0") + "-" + String(d.getDate()).padStart(2, "0");
  };
  const parked = (title, extra) => api("/api/items", item("", "", "light", { title, state: "parked", instruction: "", ...extra }));
  await parked("Archive the photos");
  await parked("Book the venue", { dueDate: inDays(40), dueHardness: "soft" });
  await parked("File the report", { dueDate: inDays(5), dueHardness: "hard" });
  await parked("Renew the permit", { dueDate: inDays(9), dueHardness: "soft" });
  await page.reload();
  await expectText(page.locator("#list h2"), "PARKED (4)");
  // Folded, as it starts: only what is due within 14 days.
  assert.deepEqual(await group(page, "PARKED"), ["File the report", "Renew the permit"]);
  assert.equal(await row(page, "File the report").locator(".meta").innerText(), "due 5 d");
  assert.match(await row(page, "File the report").locator(".meta").getAttribute("class"), /\bdue\b/, "a hard date due soon is marked");
  assert.doesNotMatch(await row(page, "Renew the permit").locator(".meta").getAttribute("class"), /\bdue\b/);
  await page.locator("#list h2", { hasText: "PARKED" }).click();
  assert.deepEqual(await group(page, "PARKED"), ["File the report", "Renew the permit", "Book the venue", "Archive the photos"]);
  assert.equal(await row(page, "Book the venue").locator(".meta").innerText(), "due 40 d");
  assert.equal(await row(page, "Archive the photos").locator(".meta").innerText(), "");
});

test("reaching the load limit asks for a reason and raises a banner that is dismissed once", async (t) => {
  const e = await start(t);
  const { page, api } = e;
  for (const task of ["one", "two", "three"]) await api("/api/items", item("alpha", task, "heavy"));
  await api("/api/items", item("alpha", "small", "light"));
  await page.reload();
  await expectText(page.locator("#load"), "Load 7/8");
  assert.equal(await page.locator("#load").getAttribute("class"), "stretch");
  assert.equal(await page.locator(".flag").count(), 0);

  await page.click("#newButton");
  await page.fill("#f-repo", "alpha");
  await page.fill("#f-task", "four");
  await page.check("input[name=weight][value=light]");
  await page.selectOption("#f-value", "personal");
  await page.fill("#f-instruction", "one more");
  await page.click("form.fields button:has-text('Start')");
  await expectText(page.locator("#reasonQuestion"), "load to 8 of 8");
  await page.fill("#reasonText", "urgent, small is parked tomorrow");
  await page.click("#reasonOk");

  await expectText(page.locator("#load"), "Load 8/8");
  assert.equal(await page.locator("#load").getAttribute("class"), "full");
  await expectText(page.locator(".flag"), "Load is 8 of 8");
  await page.click(".flag button:has-text('Dismiss')");
  await page.locator(".flag").waitFor({ state: "detached" });
  await page.reload();
  await expectText(page.locator("#load"), "Load 8/8");
  assert.equal(await page.locator(".flag").count(), 0, "a dismissed banner stays away");
  const log = fs.readFileSync(path.join(e.data, "log", "priority.jsonl"), "utf8");
  assert.ok(log.includes("urgent, small is parked tomorrow"));
});

test("systems expand to their members and carry the sum of their load", async (t) => {
  const { page, api } = await start(t);
  // The system is stored as parked; with members it takes the state of its most active one.
  await api("/api/items", item("", "", "", { title: "Payment stack", kind: "system", state: "parked", instruction: "" }));
  await api("/api/items", item("", "", "", { title: "Empty shelf", kind: "system", state: "parked", instruction: "" }));
  await api("/api/items", item("", "", "", { title: "Quiet stack", kind: "system", state: "parked", instruction: "" }));
  await api("/api/items", item("alpha", "docs", "light", { system: "quiet-stack" }));
  await api("/api/items", item("alpha", "gateway", "heavy", { system: "payment-stack" }));
  await api("/api/items", item("group/beta", "ledger", "light", { system: "payment-stack", instruction: "ASK which ledger" }));
  await api("/api/items", item("alpha", "refunds", "heavy", { system: "payment-stack", state: "parked", instruction: "" }));
  await page.reload();
  await expectText(page.locator("#list"), "Payment stack");
  // A member needs input, so the system is listed under Needs you with all its members.
  assert.deepEqual(await group(page, "NEEDS YOU"), ["▾ Payment stack", "alpha:gateway", "alpha:refunds", "beta:ledger"]);
  assert.deepEqual(await group(page, "ACTIVE"), ["▾ Quiet stack", "alpha:docs"]);
  // Headings count items by their own state, wherever they are listed.
  await expectText(page.locator("#list h2"), "NEEDS YOU (1)");
  await expectText(page.locator("#list h2"), "ACTIVE (2)");
  await expectText(page.locator("#list h2"), "PARKED (1)");
  await page.locator("#list h2", { hasText: "PARKED" }).click();
  assert.deepEqual(await group(page, "PARKED"), ["▾ Empty shelf"], "a system without members keeps its own state");
  await row(page, "Empty shelf").click();
  await page.locator("#record .itemHead button:has-text('Activate')").waitFor({ timeout: 8000 });
  await row(page, "Quiet stack").click();
  await expectText(page.locator("#record"), "active (from its members)");
  await expectText(page.locator("#note"), "Active (the state of its most active member)");
  await expectText(page.locator("#status"), "Quiet stack  ·  active");
  assert.equal(await page.locator("#record .itemHead button", { hasText: /Park|Activate/ }).count(), 0, "no state buttons on a system with members");
  // Rows with a running worker carry a mark; so does their system.
  for (const [name, running] of [["Payment stack", true], ["alpha:gateway", true], ["beta:ledger", true], ["alpha:refunds", false]]) {
    assert.equal(/\brun\b/.test(await row(page, name).getAttribute("class")), running, name);
  }
  assert.equal(await row(page, "alpha:refunds").locator(".meta").innerText(), "parked");
  assert.equal(await row(page, "Payment stack").locator(".meta").innerText(), "▮▮▮");
  assert.match(await row(page, "beta:ledger").getAttribute("class"), /child.*need|need.*child/);
  await expectText(page.locator("#load"), "Load 4/8");
  await row(page, "Payment stack").click();
  await expectText(page.locator("#note"), "MEMBERS");
  await expectText(page.locator("#note"), "waiting on you");
  await row(page, "Payment stack").click(); // a second click folds it
  await row(page, "▸ Payment stack").waitFor({ timeout: 8000 });
  assert.deepEqual(await group(page, "NEEDS YOU"), ["▸ Payment stack"]);
});

test("Edit changes an item's fields and confirms a draft", async (t) => {
  const { page, api } = await start(t);
  await api("/api/items", item("", "", "light", { title: "Renew the domain", instruction: "", draft: true }));
  await page.reload();
  await row(page, "Renew the domain").click();
  await expectText(page.locator("#record"), "Draft: weight, value and state were guessed.");
  const edit = () => page.click("#record .itemHead button:has-text('Edit')");
  const save = () => page.click("form.fields button:has-text('Save')");

  await edit();
  assert.equal(await page.inputValue("#f-title"), "Renew the domain");
  assert.equal(await page.isChecked("input[name=weight][value=light]"), true);
  assert.equal(await page.inputValue("#f-value"), "own-product");
  await save();
  await expectText(page.locator(".formError"), "Nothing was changed.");
  await page.fill("#f-dueDate", "2031-05-05");
  await save();
  await expectText(page.locator(".formError"), "invalid due hardness");

  await page.fill("#f-title", "Renew two domains");
  await page.check("input[name=weight][value=heavy]");
  await page.selectOption("#f-value", "obligation");
  await page.check("input[name=dueHardness][value=hard]");
  await page.check("input[name=draft][value=confirmed]");
  await save();
  await row(page, "Renew two domains").waitFor({ timeout: 8000 });
  const record = page.locator("#record");
  await expectText(record, "Obligation");
  await expectText(record, "heavy");
  await expectText(record, "5 May (hard, ");
  await expectText(record, "edited: title:");
  assert.equal(await record.locator(".draftNote").count(), 0);
  assert.doesNotMatch(await row(page, "Renew two domains").getAttribute("class"), /draft/);
  await expectText(page.locator("#load"), "Load 2/8");
  const stored = (await api("/api/board")).items[0];
  assert.equal(stored.id, "renew-the-domain", "the id stays");

  // Emptying the date removes it; Cancel changes nothing.
  await edit();
  await page.fill("#f-dueDate", "");
  await save();
  await expectText(record, "due: 2031-05-05 hard -> none");
  await edit();
  await page.fill("#f-title", "Something else");
  await page.click("form.fields button:has-text('Cancel')");
  assert.equal((await api("/api/board")).items[0].title, "Renew two domains");
});

test("a session started by hand is listed as untracked while it runs and can be adopted", async (t) => {
  const e = await start(t);
  const { page } = e;
  execFileSync(path.join(binDir, "claude"), ["--bg", "--name", "side quest", "look around"], { cwd: path.join(e.workspace, "alpha"), env: e.env });
  await row(page, "side quest").waitFor({ timeout: 8000 });
  assert.deepEqual(await group(page, "UNTRACKED"), ["side quest"]);
  await expectText(page.locator("#load"), "Load 0/8");
  await row(page, "side quest").click();
  await expectText(page.locator("#record"), "Not tracked");
  await page.click("#record .itemHead button:has-text('Adopt')");
  await page.fill("#f-task", "side-quest");
  await page.check("input[name=weight][value=light]");
  await page.selectOption("#f-value", "capacity-building");
  await page.click("form.fields button:has-text('Adopt')");
  await row(page, "alpha:side-quest").waitFor({ timeout: 8000 });
  assert.deepEqual(await group(page, "ACTIVE"), ["alpha:side-quest"]);
  assert.equal(await group(page, "UNTRACKED"), null);
  await expectText(page.locator("#load"), "Load 1/8");

  // A session that belongs to no item leaves the list when it ends.
  execFileSync(path.join(binDir, "claude"), ["--bg", "--name", "scratch", "try something"], { cwd: path.join(e.workspace, "alpha"), env: e.env });
  await row(page, "scratch").waitFor({ timeout: 8000 });
  const scratch = (await e.api("/api/board")).untracked[0];
  execFileSync(path.join(binDir, "claude"), ["stop", scratch.id], { env: e.env });
  await row(page, "scratch").waitFor({ state: "detached", timeout: 8000 });
  assert.equal(await group(page, "UNTRACKED"), null);
});

test("waiting items show days waiting; filings can be undone from the overview", async (t) => {
  const { page, api } = await start(t, (e) => {
    const since = new Date(Date.now() - 9 * 86400000);
    const day = since.getFullYear() + "-" + String(since.getMonth() + 1).padStart(2, "0") + "-" + String(since.getDate()).padStart(2, "0");
    fs.mkdirSync(path.join(e.data, "items"), { recursive: true });
    fs.writeFileSync(path.join(e.data, "items", "quote.json"), JSON.stringify({
      id: "quote", title: "Quote for the integrator", kind: "item", state: "waiting", weight: "light", value: "unpaid-pursuit",
      waiting: { on: "their procurement", since: day }, draft: true, created: "2031-01-01T00:00:00Z", updated: "2031-01-01T00:00:00Z",
    }));
    fs.writeFileSync(path.join(e.data, "items", "broken.json"), "{ not json");
  });
  await api("/api/items", item("alpha", "idea", "light", { state: "parked", instruction: "" }));
  await page.reload();
  await expectText(page.locator("#problems"), "Problem: broken.json");
  assert.equal(await row(page, "Quote for the integrator").locator(".meta").innerText(), "9 d");
  assert.match(await row(page, "Quote for the integrator").getAttribute("class"), /draft/);
  await expectText(page.locator("#record"), "Quote for the integrator  ·  their procurement");
  await row(page, "Quote for the integrator").click();
  await expectText(page.locator("#record .draftNote"), "Draft");

  await row(page, "Coordinator").click();
  page.once("dialog", (d) => d.accept());
  await page.locator("#record .line", { hasText: "new item alpha-idea" }).locator(".undo").click();
  await expectText(page.locator("#record"), "undo new item alpha-idea");
  await expectText(page.locator("#list h2"), "PARKED (0)");
});

test("each colour carries one meaning", async (t) => {
  const { page, api } = await start(t);
  await api("/api/items", item("alpha", "long", "light", { instruction: "WORK on it" }));
  await api("/api/items", item("group/beta", "reply", "light"));
  await api("/api/items/beta-reply/wait", { on: "the supplier" });
  const now = new Date();
  const month = now.getFullYear() + "-" + String(now.getMonth() + 1).padStart(2, "0");
  for (const id of ["alpha-long", "beta-reply"]) await api("/api/items/" + id + "/edit", { planEarliest: month, planLength: "weeks" });
  await page.reload();

  // The colour a token resolves to, and the one an element is drawn in.
  const token = (name) => page.evaluate((n) => {
    const probe = document.createElement("span");
    probe.style.color = "var(" + n + ")";
    document.body.appendChild(probe);
    const colour = getComputedStyle(probe).color;
    probe.remove();
    return colour;
  }, name);
  const drawn = (locator, property, pseudo) => locator.first().evaluate((n, [p, ps]) => getComputedStyle(n, ps || undefined)[p], [property, pseudo]);
  const [ok, need, due, wait, accent] = await Promise.all(["--ok", "--need", "--due", "--wait", "--accent"].map(token));
  assert.equal(new Set([ok, need, due, wait, accent]).size, 5, "the tokens are distinct");

  // Green: in progress. Violet: waiting on others.
  await expectText(page.locator("#list h2"), "WAITING (1)");
  assert.equal(await drawn(page.locator("#list h2", { hasText: "ACTIVE" }), "color"), ok);
  assert.equal(await drawn(page.locator("#list h2", { hasText: "WAITING" }), "color"), wait);
  assert.equal(await drawn(row(page, "beta:reply").locator(".meta"), "color"), wait);
  assert.equal(await drawn(row(page, "alpha:long").locator(".name"), "color", "::before"), ok);

  // Blue: the selection and the main action. Red: an action that is not undone.
  await row(page, "alpha:long").click();
  await expectText(page.locator("#status"), "alpha:long  ·  working");
  assert.ok((await drawn(row(page, "alpha:long"), "boxShadow")).includes(accent), "the selected row is marked");
  assert.equal(await page.locator("#bar").getAttribute("data-worker"), "working");
  assert.equal(await drawn(page.locator("#status"), "color", "::before"), ok);
  assert.equal(await drawn(page.locator("#barButtons button", { hasText: "Stop worker" }), "color"), due);
  assert.equal(await drawn(page.locator("#record .itemHead button", { hasText: "Close" }), "color"), due);
  assert.equal(await drawn(page.locator("#record .itemHead button", { hasText: "Waiting" }), "color"), wait);
  await page.locator("#record .itemHead button", { hasText: "Edit" }).click();
  assert.equal(await drawn(page.locator("form.fields button", { hasText: "Save" }), "backgroundColor"), accent);
  await page.click("form.fields button:has-text('Cancel')");

  // Amber: the worker asks.
  await typeInTerminal(page, "/ask");
  await page.locator("#bar[data-worker=need]").waitFor({ timeout: 8000 });
  assert.equal(await drawn(page.locator("#status"), "color", "::before"), need);
  assert.equal(await drawn(page.locator("#list h2", { hasText: "NEEDS YOU" }), "color"), need);

  // The plan draws an item's months in the colour of its state.
  await row(page, "Plan").click();
  await page.locator("#plan").waitFor();
  assert.equal(await drawn(page.locator("#plan tr.placed", { hasText: "alpha:long" }).locator("td.sure"), "backgroundColor"), ok);
  assert.equal(await drawn(page.locator("#plan tr.placed", { hasText: "beta:reply" }).locator("td.sure"), "backgroundColor"), wait);
  assert.equal(await drawn(page.locator("#plan th.now"), "color"), accent);
  assert.equal(await page.locator("#record .legend span").count(), 6, "the overview names the colours");
  if (process.env.KHODAM_SCREENSHOTS) {
    await page.screenshot({ path: path.join(process.env.KHODAM_SCREENSHOTS, "plan.png") });
    await row(page, "alpha:long").click();
    await expectText(page.locator("#status"), "alpha:long");
    await page.screenshot({ path: path.join(process.env.KHODAM_SCREENSHOTS, "item.png") });
  }
});

test("Stop worker stops the session after confirmation", async (t) => {
  const { page, api } = await start(t);
  await api("/api/items", item("alpha", "long", "light", { instruction: "WORK on it" }));
  await row(page, "alpha:long").click();
  await expectText(page.locator("#status"), "alpha:long  ·  working");
  page.once("dialog", (d) => d.dismiss());
  await page.click("#barButtons button:has-text('Stop worker')");
  await new Promise((r) => setTimeout(r, 500));
  assert.equal((await api("/api/board")).items[0].worker.running, true, "declining the confirmation stops nothing");
  page.once("dialog", (d) => d.accept());
  await page.click("#barButtons button:has-text('Stop worker')");
  await expectText(page.locator("#status"), "stopped; its conversation is kept");
  assert.equal((await api("/api/board")).items[0].state, "active");
});

test("an image dropped on the page is stored and its path typed into the session", async (t) => {
  const e = await start(t);
  const { page } = e;
  await expectText(terminal(page), "FAKE SESSION notes:coordinator");
  await page.evaluate(() => {
    const png = Uint8Array.from(atob("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="), (c) => c.charCodeAt(0));
    const data = new DataTransfer();
    data.items.add(new File([png], "shot.png", { type: "image/png" }));
    window.dispatchEvent(new DragEvent("drop", { dataTransfer: data, bubbles: true, cancelable: true }));
  });
  await expectText(terminal(page), "uploads/");
  const stored = fs.readdirSync(path.join(e.root, "uploads"));
  assert.equal(stored.length, 1);
  assert.match(stored[0], /\.png$/);
});
