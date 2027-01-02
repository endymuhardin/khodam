// Package functional runs the built khodam server against a stand-in for
// the claude executable and exercises it over HTTP, WebSocket and its own
// command-line client, the way the page and the coordinator do.
package functional

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

var binDir string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "khodam-bin")
	if err != nil {
		panic(err)
	}
	binDir = dir
	for out, pkg := range map[string]string{"khodam": "github.com/endymuhardin/khodam/cmd/khodam", "claude": "github.com/endymuhardin/khodam/test/fakeclaude"} {
		cmd := exec.Command("go", "build", "-o", filepath.Join(dir, out), pkg)
		if msg, err := cmd.CombinedOutput(); err != nil {
			panic(fmt.Sprintf("build %s: %v\n%s", pkg, err, msg))
		}
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type env struct {
	t         *testing.T
	base      string
	root      string
	workspace string
	data      string
	home      string
	environ   []string
	// uploadsKeep and usageProbe are the values of those settings; prepare
	// may change them.
	uploadsKeep string
	usageProbe  string
	// rules is the content of the rules file; prepare may change it.
	rules string
}

func run(t *testing.T, dir string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return string(out)
}

func gitRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "git", "init", "-q")
	run(t, dir, "git", "config", "user.email", "test@example.invalid")
	run(t, dir, "git", "config", "user.name", "Test")
	run(t, dir, "git", "commit", "-q", "--allow-empty", "-m", "start")
}

// start brings up a server on a fresh workspace. prepare runs before the
// server starts and may add files under the home directory.
func start(t *testing.T, prepare func(e *env)) *env {
	t.Helper()
	root := t.TempDir()
	e := &env{t: t, root: root, workspace: filepath.Join(root, "ws"), home: filepath.Join(root, "home"), uploadsKeep: "1h", usageProbe: "off", rules: exampleRules(t)}
	e.data = filepath.Join(e.workspace, "notes", "board")
	gitRepo(t, filepath.Join(e.workspace, "notes"))
	gitRepo(t, filepath.Join(e.workspace, "alpha"))
	gitRepo(t, filepath.Join(e.workspace, "group", "beta"))
	gitRepo(t, filepath.Join(e.workspace, "locked"))
	for _, d := range []string{e.data, e.home, filepath.Join(root, "uploads")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(e.workspace, "locked", ".untrusted"), nil, 0o644)
	instructions := filepath.Join(root, "coordinator.md")
	os.WriteFile(instructions, []byte("coordinate\n"), 0o644)
	if prepare != nil {
		prepare(e)
	}

	rulesFile := filepath.Join(root, "rules.json")
	os.WriteFile(rulesFile, []byte(e.rules), 0o644)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	e.base = "http://" + addr
	e.environ = append(os.Environ(), "HOME="+e.home, "PATH="+binDir+":"+os.Getenv("PATH"),
		"FAKE_CLAUDE_STATE="+filepath.Join(root, "sessions.json"))

	var log bytes.Buffer
	cmd := exec.Command(filepath.Join(binDir, "khodam"), "serve", "-listen", addr, "-workspace", e.workspace, "-data", e.data,
		"-uploads", filepath.Join(root, "uploads"), "-uploads-keep", e.uploadsKeep, "-usage", filepath.Join(root, "usage.json"), "-usage-probe", e.usageProbe, "-coordinator-repo", "notes", "-coordinator-instructions", instructions,
		"-coordinator-context", filepath.Join(root, "coordinator-context.txt"), "-rules", rulesFile)
	cmd.Env = e.environ
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
		if t.Failed() {
			t.Logf("server log:\n%s", log.String())
		}
	})
	// Ready when the board answers and the coordinator has been started.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		res, err := http.Get(e.base + "/api/board")
		if err == nil {
			var b map[string]any
			json.NewDecoder(res.Body).Decode(&b)
			res.Body.Close()
			if b["coordinator"] != nil {
				return e
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("server did not become ready\n%s", log.String())
	return nil
}

type m = map[string]any

func (e *env) do(method, path, origin string, body any) (int, []byte) {
	e.t.Helper()
	var payload io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		payload = bytes.NewReader(data)
	}
	req, _ := http.NewRequest(method, e.base+path, payload)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, out
}

func (e *env) post(path string, body any) (int, m) {
	e.t.Helper()
	if body == nil {
		body = m{}
	}
	code, out := e.do("POST", path, e.base, body)
	var v m
	if json.Unmarshal(out, &v) != nil {
		v = m{"text": strings.TrimSpace(string(out))}
	}
	return code, v
}

func (e *env) mustPost(path string, body any) m {
	e.t.Helper()
	code, v := e.post(path, body)
	if code != 200 {
		e.t.Fatalf("POST %s: %d %v", path, code, v)
	}
	return v
}

func (e *env) board() m {
	e.t.Helper()
	// The server keeps the session list for two seconds; state changed by
	// the stand-in directly (not through the server) needs that to pass.
	code, out := e.do("GET", "/api/board", "", nil)
	if code != 200 {
		e.t.Fatalf("board: %d %s", code, out)
	}
	var v m
	json.Unmarshal(out, &v)
	return v
}

func rows(b m, key string) []m {
	var out []m
	for _, r := range b[key].([]any) {
		out = append(out, r.(m))
	}
	return out
}

func find(list []m, key, value string) m {
	for _, r := range list {
		if r[key] == value {
			return r
		}
	}
	return nil
}

func item(repo, task, weight string) m {
	return m{"title": "", "kind": "item", "state": "active", "weight": weight, "value": "own-product", "repo": repo, "task": task,
		"dueDate": "", "dueHardness": "", "system": "", "waitingOn": "", "instruction": "do " + task, "reason": "", "draft": false}
}

func with(base m, changes m) m {
	for k, v := range changes {
		base[k] = v
	}
	return base
}

func (e *env) gitLog() string {
	return run(e.t, e.data, "git", "log", "--format=%s")
}

func TestCoordinatorIsStartedAndPinned(t *testing.T) {
	e := start(t, nil)
	b := e.board()
	c := b["coordinator"].(m)
	if c["name"] != "notes:coordinator" || c["running"] != true {
		t.Fatalf("coordinator = %v", c)
	}
	if len(rows(b, "untracked")) != 0 || len(rows(b, "items")) != 0 {
		t.Fatalf("a fresh board should hold only the coordinator: %v", b)
	}
	if b["load"].(float64) != 0 {
		t.Fatalf("load = %v", b["load"])
	}
}

func TestCreateItemStartsWorkerAndFilesIt(t *testing.T) {
	e := start(t, nil)
	it := e.mustPost("/api/items", with(item("group/beta", "api-work", "heavy"), m{"dueDate": "2031-03-01", "dueHardness": "hard"}))
	if it["id"] != "beta-api-work" || it["session_id"] == "" {
		t.Fatalf("item = %v", it)
	}
	if _, err := os.Stat(filepath.Join(e.data, "items", "beta-api-work.json")); err != nil {
		t.Fatal(err)
	}
	if log := e.gitLog(); !strings.Contains(log, "khodam: new item beta-api-work") {
		t.Fatalf("no commit for the new item:\n%s", log)
	}
	b := e.board()
	row := find(rows(b, "items"), "id", "beta-api-work")
	if row == nil || row["name"] != "beta:api-work" || row["load"].(float64) != 2 {
		t.Fatalf("row = %v", row)
	}
	w := row["worker"].(m)
	if w["running"] != true || !strings.HasSuffix(w["cwd"].(string), "group/beta") {
		t.Fatalf("worker = %v", w)
	}
	if b["load"].(float64) != 2 {
		t.Fatalf("load = %v", b["load"])
	}
	if d := b["nextDeadline"].(m); d["id"] != "beta-api-work" || d["date"] != "2031-03-01" {
		t.Fatalf("nextDeadline = %v", d)
	}
	if len(rows(b, "filed")) == 0 {
		t.Fatal("the filing is missing from today's feed")
	}
	// The item's detail carries the worker's last reply.
	code, out := e.do("GET", "/api/items/beta-api-work", "", nil)
	if code != 200 || !strings.Contains(string(out), "Reply to: do api-work") {
		t.Fatalf("detail: %d %s", code, out)
	}
}

func TestInvalidItemsAreRefusedWithTheReason(t *testing.T) {
	e := start(t, nil)
	cases := []struct {
		name string
		body m
		want string
	}{
		{"no weight", with(item("alpha", "a", ""), nil), "invalid weight"},
		{"unknown value", with(item("alpha", "a", "light"), m{"value": "fun"}), "invalid value"},
		{"bad task", with(item("alpha", "Bad Task", "light"), nil), "invalid task"},
		{"bad date", with(item("alpha", "a", "light"), m{"dueDate": "next week", "dueHardness": "hard"}), "invalid due date"},
		{"date without hardness", with(item("alpha", "a", "light"), m{"dueDate": "2031-01-01"}), "invalid due hardness"},
		{"outside the workspace", with(item("../elsewhere", "a", "light"), nil), ""},
		{"not a repository", with(item("group", "a", "light"), nil), ""},
		{"untrusted folder", with(item("locked", "a", "light"), nil), "Workspace not trusted"},
		{"instruction read as option", with(item("alpha", "a", "light"), m{"instruction": "--dangerous"}), ""},
		{"waiting on nobody", with(item("alpha", "a", "light"), m{"state": "waiting", "instruction": ""}), "waiting item names"},
	}
	for _, c := range cases {
		code, v := e.post("/api/items", c.body)
		if code != 422 {
			t.Errorf("%s: status %d, want 422 (%v)", c.name, code, v)
		}
		if !strings.Contains(fmt.Sprint(v["text"]), c.want) {
			t.Errorf("%s: message %q does not mention %q", c.name, v["text"], c.want)
		}
	}
	if n := len(rows(e.board(), "items")); n != 0 {
		t.Fatalf("%d items were created by refused requests", n)
	}
	files, _ := filepath.Glob(filepath.Join(e.data, "items", "*.json"))
	if len(files) != 0 {
		t.Fatalf("files left behind: %v", files)
	}
	// Unknown fields are refused, not ignored.
	if code, _ := e.post("/api/items", with(item("alpha", "a", "light"), m{"colour": "red"})); code != 400 {
		t.Fatalf("unknown field: status %d, want 400", code)
	}
	e.mustPost("/api/items", item("alpha", "a", "light"))
	if code, v := e.post("/api/items", item("alpha", "a", "light")); code != 422 || !strings.Contains(fmt.Sprint(v["text"]), "already exists") {
		t.Fatalf("duplicate: %d %v", code, v)
	}
}

func TestPlanUsageIsReportedByStartedSessions(t *testing.T) {
	e := start(t, nil)
	file := filepath.Join(e.root, "usage.json")
	// The coordinator was started with the status line command and has reported.
	u := e.board()["usage"].(m)
	five, seven := u["fiveHour"].(m), u["sevenDay"].(m)
	now := float64(time.Now().Unix())
	if five["usedPercentage"] != 23.5 || seven["usedPercentage"] != 41.2 || five["resetsAt"].(float64) < now || now-u["reportedAt"].(float64) > 30 {
		t.Fatalf("usage = %v", u)
	}

	statusLine := func(input string, args ...string) (string, error) {
		cmd := exec.Command(filepath.Join(binDir, "khodam"), append([]string{"statusline"}, args...)...)
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	before, _ := os.ReadFile(file)
	// Before a session's first reply the runner gives no usage: nothing is written.
	if out, err := statusLine(`{"session_id":"x"}`, "-out", file); err != nil || out != "" {
		t.Fatalf("input without usage: %v %q", err, out)
	}
	if after, _ := os.ReadFile(file); string(after) != string(before) {
		t.Fatalf("input without usage rewrote the file: %s", after)
	}
	if out, err := statusLine("not json", "-out", file); err == nil || !strings.Contains(out, "status line input") {
		t.Fatalf("invalid input: %v %q", err, out)
	}
	if out, err := statusLine(`{}`); err == nil || !strings.Contains(out, "-out is required") {
		t.Fatalf("without -out: %v %q", err, out)
	}
	// A window whose reset time has passed is not shown any more.
	past, future := time.Now().Add(-time.Minute).Unix(), time.Now().Add(time.Hour).Unix()
	out, err := statusLine(fmt.Sprintf(`{"rate_limits":{"five_hour":{"used_percentage":96,"resets_at":%d},"seven_day":{"used_percentage":80.4,"resets_at":%d}}}`, past, future), "-out", file)
	if err != nil || out != "5h 96% · 7d 80%" {
		t.Fatalf("status line text: %v %q", err, out)
	}
	u = e.board()["usage"].(m)
	if u["fiveHour"] != nil || u["sevenDay"].(m)["usedPercentage"] != 80.4 {
		t.Fatalf("usage after a reset = %v", u)
	}
	// A file that cannot be read is reported, not hidden.
	os.WriteFile(file, []byte("{broken"), 0o644)
	b := e.board()
	if b["usage"] != nil || !strings.Contains(fmt.Sprint(b["problems"]), "Claude usage") {
		t.Fatalf("broken usage file: usage %v problems %v", b["usage"], b["problems"])
	}
	// No report yet is not a problem.
	os.Remove(file)
	b = e.board()
	if b["usage"] != nil || len(b["problems"].([]any)) != 0 {
		t.Fatalf("no usage file: usage %v problems %v", b["usage"], b["problems"])
	}

	// Refreshing on demand starts the probe session, then gives it a turn.
	for _, turn := range []string{"start", "send"} {
		asked := float64(time.Now().Unix())
		out, err := e.cli("usage", "refresh")
		var got m
		if err != nil || json.Unmarshal([]byte(out), &got) != nil || got["reportedAt"].(float64) < asked || got["fiveHour"].(m)["usedPercentage"] != 23.5 {
			t.Fatalf("usage refresh (%s): %v %s", turn, err, out)
		}
	}
	if n := strings.Count(e.transcripts(), `"content":"From the coordinator: ok"`); n != 1 {
		t.Fatalf("%d probe turns after one start and one refresh, want 1", n)
	}
	if e.board()["usage"] == nil || len(rows(e.board(), "untracked")) != 0 {
		t.Fatalf("after a refresh: %v", e.board())
	}
}

func TestUsageProbeIsSkippedWhileSessionsReport(t *testing.T) {
	e := start(t, func(e *env) { e.usageProbe = "2s" })
	turns := func() int { return strings.Count(e.transcripts(), `"content":"From the coordinator: ok"`) }
	file := filepath.Join(e.root, "usage.json")
	report := func() {
		cmd := exec.Command(filepath.Join(binDir, "khodam"), "statusline", "-out", file)
		cmd.Stdin = strings.NewReader(fmt.Sprintf(`{"rate_limits":{"seven_day":{"used_percentage":50,"resets_at":%d}}}`, time.Now().Add(time.Hour).Unix()))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("statusline: %v %s", err, out)
		}
	}
	// A session at work reports every half second: the probe stays quiet.
	report()
	before := turns()
	for end := time.Now().Add(6 * time.Second); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		report()
	}
	if n := turns(); n != before {
		t.Fatalf("%d probe turns while a session was reporting", n-before)
	}
	// Once reports stop, the probe takes over.
	for deadline := time.Now().Add(15 * time.Second); turns() == before; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no probe turn after the reports stopped")
		}
	}
}

func TestUsageProbeTakesASmallTurnAtIntervals(t *testing.T) {
	e := start(t, func(e *env) { e.usageProbe = "1s" })
	probes := func() []m {
		var all, out []m
		if err := json.Unmarshal([]byte(e.claude(e.workspace, "agents")), &all); err != nil {
			t.Fatal(err)
		}
		for _, s := range all {
			if s["name"] == "notes:usage-probe" {
				out = append(out, s)
			}
		}
		return out
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(15 * time.Second); !ok(); time.Sleep(200 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s did not happen; probes %v\n%s", what, probes(), e.transcripts())
			}
		}
	}
	wait("two probe turns", func() bool { return strings.Count(e.transcripts(), `"content":"From the coordinator: ok"`) >= 2 })
	first := probes()
	if len(first) != 1 || first[0]["status"] == "" {
		t.Fatalf("probe sessions = %v", first)
	}
	if !strings.Contains(e.transcripts(), "From the coordinator: this session only measures the plan usage") {
		t.Fatalf("the probe was not started with its instruction:\n%s", e.transcripts())
	}
	// It is the server's own session: not on the board, and not the user's input.
	b := e.board()
	if len(rows(b, "untracked")) != 0 || len(rows(b, "items")) != 0 || len(rows(b, "flags")) != 0 {
		t.Fatalf("the probe shows on the board: %v", b)
	}
	// An ended probe is replaced and removed from the runner's list.
	e.claude(e.workspace, "stop", first[0]["id"].(string))
	wait("a new probe session", func() bool {
		now := probes()
		return len(now) == 1 && now[0]["id"] != first[0]["id"] && now[0]["status"] != ""
	})
}

func TestStoredImagesAreRemovedAfterTheKeepPeriod(t *testing.T) {
	exists := func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}
	var old, recent, foreign string
	e := start(t, func(e *env) {
		e.uploadsKeep = "3s"
		dir := filepath.Join(e.root, "uploads")
		old = filepath.Join(dir, "20200101-000000-0123abcd.png")
		recent = filepath.Join(dir, "20200101-000001-0123abcd.png")
		foreign = filepath.Join(dir, "kept.png")
		hourAgo := time.Now().Add(-time.Hour)
		for path, written := range map[string]time.Time{old: hourAgo, foreign: hourAgo, recent: time.Now().Add(time.Hour)} {
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, written, written); err != nil {
				t.Fatal(err)
			}
		}
	})
	if exists(old) {
		t.Error("an image older than the keep period was still there after start")
	}
	if !exists(recent) {
		t.Error("an image within the keep period was removed")
	}

	png, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==")
	req, _ := http.NewRequest("POST", e.base+"/api/uploads", bytes.NewReader(png))
	req.Header.Set("Origin", e.base)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var stored struct{ Path string }
	if err := json.NewDecoder(res.Body).Decode(&stored); err != nil || res.StatusCode != 200 {
		t.Fatalf("upload: status %d, %v", res.StatusCode, err)
	}
	res.Body.Close()
	if !exists(stored.Path) {
		t.Fatalf("uploaded image %q is not there", stored.Path)
	}
	deadline := time.Now().Add(10 * time.Second)
	for exists(stored.Path) {
		if time.Now().After(deadline) {
			t.Fatal("the uploaded image was not removed after the keep period")
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !exists(foreign) {
		t.Error("a file the app did not store was removed")
	}
	if !exists(recent) {
		t.Error("an image within the keep period was removed")
	}
}

func TestRequestsFromAnotherOriginAreRefused(t *testing.T) {
	e := start(t, nil)
	for _, path := range []string{"/api/items", "/api/items/x/park", "/api/sessions/abcd1234/stop", "/api/flags/load/dismiss", "/api/filed/abc/undo", "/api/uploads"} {
		if code, _ := e.do("POST", path, "http://evil.example", item("alpha", "a", "light")); code != 403 {
			t.Errorf("%s from another origin: status %d, want 403", path, code)
		}
		if code, _ := e.do("POST", path, "", item("alpha", "a", "light")); code != 403 {
			t.Errorf("%s without an origin: status %d, want 403", path, code)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id := e.board()["coordinator"].(m)["id"].(string)
	_, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.base, "http")+"/ws/attach?id="+id,
		&websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"http://evil.example"}}})
	if err == nil || res == nil || res.StatusCode != 403 {
		t.Fatalf("terminal from another origin was not refused: %v", err)
	}
}

func TestLoadLimitAsksForAReasonAndRaisesTheFlag(t *testing.T) {
	e := start(t, nil)
	for _, task := range []string{"one", "two", "three"} {
		e.mustPost("/api/items", item("alpha", task, "heavy"))
	}
	e.mustPost("/api/items", item("alpha", "small", "light")) // load 7
	if flags := rows(e.board(), "flags"); len(flags) != 0 {
		t.Fatalf("flag raised below the limit: %v", flags)
	}
	code, v := e.post("/api/items", item("alpha", "four", "light"))
	if code != 409 || !strings.Contains(fmt.Sprint(v["reasonRequired"]), "load to 8 of 8") {
		t.Fatalf("reaching the limit without a reason: %d %v", code, v)
	}
	if find(rows(e.board(), "items"), "id", "alpha-four") != nil {
		t.Fatal("the item was created although the reason was missing")
	}
	e.mustPost("/api/items", with(item("alpha", "four", "light"), m{"reason": "client escalation, three is paused tomorrow"}))
	log, _ := os.ReadFile(filepath.Join(e.data, "log", "priority.jsonl"))
	if !strings.Contains(string(log), `"reason":"client escalation, three is paused tomorrow","load_before":7,"load_after":8`) {
		t.Fatalf("priority log lacks the reason:\n%s", log)
	}

	b := e.board()
	if b["load"].(float64) != 8 || find(rows(b, "flags"), "id", "load") == nil {
		t.Fatalf("load %v flags %v", b["load"], b["flags"])
	}
	// Dismissed once, it stays away while the load stays at the limit.
	e.mustPost("/api/flags/load/dismiss", nil)
	if flags := rows(e.board(), "flags"); len(flags) != 0 {
		t.Fatalf("dismissed flag is shown again: %v", flags)
	}
	// Below the limit and back at it: raised again.
	e.mustPost("/api/items/alpha-four/park", nil)
	if b := e.board(); b["load"].(float64) != 7 || len(rows(b, "flags")) != 0 {
		t.Fatalf("after parking: load %v flags %v", b["load"], b["flags"])
	}
	if code, _ := e.post("/api/items/alpha-four/activate", nil); code != 409 {
		t.Fatalf("activating to the limit without a reason: %d", code)
	}
	e.mustPost("/api/items/alpha-four/activate", m{"reason": "needed today"})
	if find(rows(e.board(), "flags"), "id", "load") == nil {
		t.Fatal("flag not raised again after the load came back to the limit")
	}
}

func TestParkStopsTheWorkerAndKeepsAHandoffNote(t *testing.T) {
	e := start(t, nil)
	e.mustPost("/api/items", with(item("alpha", "report", "light"), m{"dueDate": "2031-05-05", "dueHardness": "hard"}))
	code, v := e.post("/api/items/alpha-report/park", nil)
	if code != 409 || !strings.Contains(fmt.Sprint(v["reasonRequired"]), "hard deadline on 2031-05-05") {
		t.Fatalf("parking a hard deadline without a reason: %d %v", code, v)
	}
	e.mustPost("/api/items/alpha-report/park", m{"reason": "blocked on data from finance"})

	row := find(rows(e.board(), "items"), "id", "alpha-report")
	if row["state"] != "parked" || row["load"].(float64) != 0 || row["worker"].(m)["running"] != false {
		t.Fatalf("row = %v", row)
	}
	note, err := os.ReadFile(filepath.Join(e.data, "notes", "alpha-report.md"))
	if err != nil || !strings.Contains(string(note), "Reply to: do report") {
		t.Fatalf("handoff note: %v %q", err, note)
	}
	_, out := e.do("GET", "/api/items/alpha-report", "", nil)
	if !strings.Contains(string(out), "blocked on data from finance") {
		t.Fatalf("the reason is missing from the item's log: %s", out)
	}
	// A soft deadline parks without a question.
	e.mustPost("/api/items", with(item("alpha", "tidy", "light"), m{"dueDate": "2031-05-05", "dueHardness": "soft"}))
	e.mustPost("/api/items/alpha-tidy/park", nil)
}

func TestWaitingAndClosing(t *testing.T) {
	e := start(t, nil)
	e.mustPost("/api/items", item("alpha", "quote", "light"))
	if code, _ := e.post("/api/items/alpha-quote/wait", m{"on": ""}); code != 422 {
		t.Fatalf("waiting on nobody: %d", code)
	}
	e.mustPost("/api/items/alpha-quote/wait", m{"on": "the client's procurement"})
	row := find(rows(e.board(), "items"), "id", "alpha-quote")
	if row["state"] != "waiting" || row["waitingDays"].(float64) != 0 || row["worker"].(m)["running"] != false {
		t.Fatalf("row = %v", row)
	}
	if code, _ := e.post("/api/items/alpha-quote/close", m{"outcome": ""}); code != 422 {
		t.Fatalf("closing without an outcome: %d", code)
	}
	e.mustPost("/api/items/alpha-quote/close", m{"outcome": "lost on price"})
	b := e.board()
	if find(rows(b, "items"), "id", "alpha-quote") != nil {
		t.Fatal("a closed item is still on the board")
	}
	if len(rows(b, "untracked")) != 0 {
		t.Fatalf("the closed item's session is listed as untracked: %v", b["untracked"])
	}
	data, _ := os.ReadFile(filepath.Join(e.data, "items", "alpha-quote.json"))
	if !strings.Contains(string(data), `"state": "closed"`) {
		t.Fatalf("the item file was not kept as closed: %s", data)
	}
	events, _ := os.ReadFile(filepath.Join(e.data, "log", "events.jsonl"))
	if !strings.Contains(string(events), "lost on price") {
		t.Fatalf("outcome not logged: %s", events)
	}
}

func (e *env) claude(dir string, args ...string) string {
	e.t.Helper()
	cmd := exec.Command(filepath.Join(binDir, "claude"), args...)
	cmd.Dir, cmd.Env = dir, e.environ
	out, err := cmd.CombinedOutput()
	if err != nil {
		e.t.Fatalf("claude %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func (e *env) eventually(what string, ok func(b m) bool) m {
	e.t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		b := e.board()
		if ok(b) {
			return b
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("never happened: %s\nboard: %v", what, b)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func TestItemDetailCarriesStateSinceAndTheNewestNotes(t *testing.T) {
	e := start(t, nil)
	e.mustPost("/api/items", with(item("alpha", "plan", "light"), m{"instruction": ""}))
	detail := func() m {
		code, out := e.do("GET", "/api/items/alpha-plan", "", nil)
		var d m
		if code != 200 || json.Unmarshal(out, &d) != nil {
			t.Fatalf("detail: %d %s", code, out)
		}
		return d
	}
	d := detail()
	created := d["item"].(m)["created"]
	if d["stateSince"] != created || len(rows(d, "notes")) != 0 {
		t.Fatalf("new item: stateSince %v (created %v), notes %v", d["stateSince"], created, d["notes"])
	}
	for _, text := range []string{"one", "two", "three", "four"} {
		e.mustPost("/api/items/alpha-plan/note", m{"text": text})
	}
	time.Sleep(1100 * time.Millisecond) // the log's times have one-second precision
	e.mustPost("/api/items/alpha-plan/wait", m{"on": "the supplier"})
	e.mustPost("/api/items/alpha-plan/edit", m{"title": "Plan the move"})
	d = detail()
	var notes []string
	for _, n := range rows(d, "notes") {
		notes = append(notes, n["text"].(string))
	}
	if strings.Join(notes, ",") != "four,three,two" {
		t.Errorf("notes = %v, want the newest three, newest first", notes)
	}
	var waiting string
	for _, ev := range rows(d, "log") {
		if ev["type"] == "waiting" {
			waiting = ev["time"].(string)
		}
	}
	if waiting == "" || d["stateSince"] != waiting || d["stateSince"] == created {
		t.Errorf("stateSince = %v, want the time of the waiting event %q; an edit does not move it", d["stateSince"], waiting)
	}
}

func TestClearedSessionStillServesItsItem(t *testing.T) {
	e := start(t, nil)
	e.mustPost("/api/items", item("alpha", "chat", "light"))
	before := find(rows(e.board(), "items"), "id", "alpha-chat")["worker"].(m)

	conn, ctx := e.attach(before["id"].(string))
	readUntil(t, ctx, conn, "FAKE SESSION alpha:chat")
	conn.Write(ctx, websocket.MessageBinary, []byte("/clear\r"))
	readUntil(t, ctx, conn, "cleared")
	conn.Write(ctx, websocket.MessageBinary, []byte("after the clear\r"))
	readUntil(t, ctx, conn, "You said: after the clear")

	b := e.eventually("the session reports its new id", func(b m) bool {
		w, ok := find(rows(b, "items"), "id", "alpha-chat")["worker"].(m)
		return !ok || w["sessionId"] != before["sessionId"]
	})
	after, ok := find(rows(b, "items"), "id", "alpha-chat")["worker"].(m)
	if !ok || after["id"] != before["id"] || after["running"] != true {
		t.Fatalf("worker before /clear = %v, after = %v", before, after)
	}
	if n := len(rows(b, "untracked")); n != 0 {
		t.Fatalf("the cleared session is listed as untracked: %v", b["untracked"])
	}
}

// The coordinator's first message is gone once its conversation is cleared
// or compacted; its session is given the same text again each time.
func TestCoordinatorIsToldTheCommandAgainAfterClearAndCompaction(t *testing.T) {
	e := start(t, nil)
	told := "Read " + filepath.Join(e.root, "coordinator.md") + " and follow it. The harness command for this run is: " +
		filepath.Join(binDir, "khodam") + " -url " + e.base
	if !strings.Contains(e.transcripts(), `"content":"You are the coordinator of the khodam work harness. `+told) {
		t.Fatalf("the first message does not carry the command:\n%s", e.transcripts())
	}
	// The command that was given works as given.
	if out, err := exec.Command(filepath.Join(binDir, "khodam"), "-url", e.base, "board").CombinedOutput(); err != nil {
		t.Fatalf("board with the command given: %v\n%s", err, out)
	}
	given := func(source string) int {
		n := 0
		for _, line := range strings.Split(e.transcripts(), "\n") {
			if strings.Contains(line, `"hookName":"SessionStart:`+source+`"`) && strings.Contains(line, told) {
				n++
			}
		}
		return n
	}

	id := e.board()["coordinator"].(m)["id"].(string)
	conn, ctx := e.attach(id)
	readUntil(t, ctx, conn, "FAKE SESSION notes:coordinator")
	conn.Write(ctx, websocket.MessageBinary, []byte("/clear\r"))
	readUntil(t, ctx, conn, "cleared")
	if given("clear") != 1 {
		t.Fatalf("after /clear the new conversation was not given the command:\n%s", e.transcripts())
	}
	conn.Write(ctx, websocket.MessageBinary, []byte("/compact\r"))
	readUntil(t, ctx, conn, "compacted")
	if given("compact") != 1 {
		t.Fatalf("after compaction the conversation was not given the command:\n%s", e.transcripts())
	}

	// Without the file the session is told that there is no command; none is guessed.
	if err := os.Remove(filepath.Join(e.root, "coordinator-context.txt")); err != nil {
		t.Fatal(err)
	}
	conn.Write(ctx, websocket.MessageBinary, []byte("/clear\r"))
	readUntil(t, ctx, conn, "cleared")
	all := e.transcripts()
	if given("clear") != 1 || !strings.Contains(all, "the harness command for this run cannot be determined") ||
		!strings.Contains(all, "coordinator-context.txt: no such file") || !strings.Contains(all, "Do not guess a path or a port") {
		t.Fatalf("without the context file:\n%s", all)
	}

	// A worker is not the coordinator and is given nothing.
	e.mustPost("/api/items", item("alpha", "chat", "light"))
	worker := find(rows(e.board(), "items"), "id", "alpha-chat")["worker"].(m)
	hooks := strings.Count(all, `"hookEvent":"SessionStart"`)
	wconn, wctx := e.attach(worker["id"].(string))
	readUntil(t, wctx, wconn, "FAKE SESSION alpha:chat")
	wconn.Write(wctx, websocket.MessageBinary, []byte("/clear\r"))
	readUntil(t, wctx, wconn, "cleared")
	if n := strings.Count(e.transcripts(), `"hookEvent":"SessionStart"`); n != hooks {
		t.Fatalf("a worker's /clear ran %d hooks", n-hooks)
	}
}

func TestStartReportsTheWorkerAndActivatesAnItemThatIsSetAside(t *testing.T) {
	e := start(t, nil)
	events := func(id string) string {
		var types []string
		_, out := e.do("GET", "/api/items/"+id, e.base, nil)
		var d struct {
			Log []struct{ Type, Reason string }
		}
		if err := json.Unmarshal(out, &d); err != nil {
			t.Fatalf("detail of %s: %v\n%s", id, err, out)
		}
		for _, ev := range d.Log {
			types = append(types, ev.Type)
		}
		return strings.Join(types, " ")
	}
	state := func(id string) any { return find(rows(e.board(), "items"), "id", id)["state"] }

	// A parked item: one call activates it, starts the worker and says so.
	e.mustPost("/api/items", with(item("alpha", "chat", "light"), m{"state": "parked", "instruction": ""}))
	out, err := e.cli("item", "start", "alpha-chat", "-instruction", "continue")
	var got m
	if err != nil || json.Unmarshal([]byte(out), &got) != nil {
		t.Fatalf("start of a parked item: %v\n%s", err, out)
	}
	worker, _ := got["worker"].(m)
	onBoard := find(rows(e.board(), "items"), "id", "alpha-chat")["worker"].(m)
	if got["state"] != "active" || worker["running"] != true || worker["id"] == "" || worker["id"] != onBoard["id"] || worker["sessionId"] != onBoard["sessionId"] {
		t.Fatalf("start result = %s\nboard worker = %v", out, onBoard)
	}
	if ev := events("alpha-chat"); ev != "created activated worker-started" {
		t.Fatalf("log = %q", ev)
	}

	// A waiting item is activated the same way and no longer waits.
	e.mustPost("/api/items", with(item("group/beta", "sync", "light"), m{"state": "waiting", "waitingOn": "the vendor", "instruction": ""}))
	if out, err := e.cli("item", "start", "beta-sync", "-instruction", "continue"); err != nil {
		t.Fatalf("start of a waiting item: %v\n%s", err, out)
	}
	if row := find(rows(e.board(), "items"), "id", "beta-sync"); row["state"] != "active" || row["waiting"] != nil || row["worker"] == nil {
		t.Fatalf("waiting item after start = %v", row)
	}

	// A worker that does not come up is an error and leaves the item as it was.
	e.mustPost("/api/items", with(item("alpha", "report", "light"), m{"state": "parked", "instruction": ""}))
	if out, err := e.cli("item", "start", "alpha-report", "-instruction", "DIES"); err == nil || !strings.Contains(out, "was started but is not running") || !strings.Contains(out, `state "failed"`) {
		t.Fatalf("worker that ended at once: %v\n%s", err, out)
	}
	if state("alpha-report") != "parked" || events("alpha-report") != "created" {
		t.Fatalf("after a failed start: state %v, log %q", state("alpha-report"), events("alpha-report"))
	}
	if out, err := e.cli("item", "start", "alpha-report", "-instruction", "-x"); err == nil || !strings.Contains(out, "must not start with a hyphen") || state("alpha-report") != "parked" {
		t.Fatalf("refused instruction: %v\n%s", err, out)
	}

	// Activation at the load limit asks for the reason first and starts nothing.
	for _, task := range []string{"a", "b"} {
		e.mustPost("/api/items", with(item("alpha", task, "heavy"), m{"instruction": ""}))
	}
	e.mustPost("/api/items", with(item("alpha", "last", "heavy"), m{"state": "parked", "instruction": ""}))
	if out, err := e.cli("item", "start", "alpha-last", "-instruction", "go"); err == nil || !strings.Contains(out, "a reason is required (pass -reason)") {
		t.Fatalf("start at the limit without a reason: %v\n%s", err, out)
	}
	if row := find(rows(e.board(), "items"), "id", "alpha-last"); row["state"] != "parked" || row["worker"] != nil {
		t.Fatalf("nothing should have started: %v", row)
	}
	if out, err := e.cli("item", "start", "alpha-last", "-instruction", "go", "-reason", "the date moved"); err != nil {
		t.Fatalf("start at the limit with a reason: %v\n%s", err, out)
	}
	if row := find(rows(e.board(), "items"), "id", "alpha-last"); row["state"] != "active" || row["worker"] == nil {
		t.Fatalf("after the reason: %v", row)
	}
	log, _ := os.ReadFile(filepath.Join(e.data, "log", "priority.jsonl"))
	if !strings.Contains(string(log), "the date moved") {
		t.Fatalf("priority log lacks the reason:\n%s", log)
	}
}

func TestSessionStartedByHandIsUntrackedUntilAdopted(t *testing.T) {
	e := start(t, nil)
	e.claude(filepath.Join(e.workspace, "alpha"), "--bg", "--name", "side quest", "look around")
	b := e.eventually("session listed as untracked", func(b m) bool { return len(rows(b, "untracked")) == 1 })
	if b["load"].(float64) != 0 {
		t.Fatalf("an untracked session counts toward the load: %v", b["load"])
	}
	s := rows(b, "untracked")[0]
	sid := s["sessionId"].(string)
	body := m{"title": "", "kind": "item", "state": "active", "weight": "", "value": "personal", "task": "side-quest",
		"dueDate": "", "dueHardness": "", "system": "", "repo": "", "waitingOn": "", "instruction": "", "reason": "", "draft": false}
	if code, _ := e.post("/api/sessions/"+sid+"/adopt", body); code != 422 {
		t.Fatalf("adopting without a weight: %d", code)
	}
	it := e.mustPost("/api/sessions/"+sid+"/adopt", with(body, m{"weight": "light"}))
	if it["id"] != "alpha-side-quest" || it["repo"] != "alpha" {
		t.Fatalf("adopted item = %v", it)
	}
	b = e.board()
	row := find(rows(b, "items"), "id", "alpha-side-quest")
	if len(rows(b, "untracked")) != 0 || row == nil || row["worker"].(m)["sessionId"] != sid || b["load"].(float64) != 1 {
		t.Fatalf("after adoption: %v", b)
	}

	// A session that belongs to no item leaves the list when it ends. The
	// adopted item keeps showing its ended worker.
	e.claude(filepath.Join(e.workspace, "alpha"), "--bg", "--name", "scratch", "try something")
	b = e.eventually("second session listed", func(b m) bool { return len(rows(b, "untracked")) == 1 })
	e.mustPost("/api/sessions/"+rows(b, "untracked")[0]["id"].(string)+"/stop", nil)
	e.mustPost("/api/sessions/"+row["worker"].(m)["id"].(string)+"/stop", nil)
	b = e.board()
	if n := len(rows(b, "untracked")); n != 0 {
		t.Fatalf("%d untracked sessions after the session ended: %v", n, b["untracked"])
	}
	worker := find(rows(b, "items"), "id", "alpha-side-quest")["worker"].(m)
	if worker["sessionId"] != sid || worker["running"] != false {
		t.Fatalf("the adopted item's ended worker = %v", worker)
	}
}

func TestWorkerStateShowsOnTheBoard(t *testing.T) {
	e := start(t, nil)
	e.mustPost("/api/items", with(item("alpha", "question", "light"), m{"instruction": "ASK which bank"}))
	e.mustPost("/api/items", with(item("alpha", "stale", "light"), m{"instruction": "OLD3D look at it"}))
	e.mustPost("/api/items", with(item("alpha", "busy", "light"), m{"instruction": "WORK on it"}))
	b := e.board()
	items := rows(b, "items")
	if r := find(items, "id", "alpha-question"); r["needsYou"] != true || r["fade"].(float64) != 0 {
		t.Fatalf("blocked worker: %v", r)
	}
	if r := find(items, "id", "alpha-stale"); r["needsYou"] != false || r["fade"].(float64) != 3 {
		t.Fatalf("worker without input for three days: %v", r)
	}
	if r := find(items, "id", "alpha-busy"); r["needsYou"] != false || r["worker"].(m)["state"] != "working" {
		t.Fatalf("working worker: %v", r)
	}
}

func TestSystemLoadIsTheSumOfItsMembers(t *testing.T) {
	e := start(t, nil)
	sys := e.mustPost("/api/items", m{"title": "Payment stack", "kind": "system", "state": "active", "weight": "", "value": "own-product",
		"repo": "", "task": "", "dueDate": "", "dueHardness": "", "system": "", "waitingOn": "", "instruction": "", "reason": "", "draft": false})
	if sys["id"] != "payment-stack" {
		t.Fatalf("system = %v", sys)
	}
	e.mustPost("/api/items", with(item("alpha", "gateway", "heavy"), m{"system": "payment-stack"}))
	e.mustPost("/api/items", with(item("group/beta", "ledger", "light"), m{"system": "payment-stack"}))
	if code, _ := e.post("/api/items", with(item("alpha", "orphan", "light"), m{"system": "no-such-system"})); code != 422 {
		t.Fatalf("member of a missing system: %d", code)
	}
	b := e.board()
	if r := find(rows(b, "items"), "id", "payment-stack"); r["load"].(float64) != 3 {
		t.Fatalf("system row = %v", r)
	}
	if b["load"].(float64) != 3 {
		t.Fatalf("total load = %v, the system must not be counted twice", b["load"])
	}
}

func TestSystemTakesTheStateOfItsMostActiveMember(t *testing.T) {
	e := start(t, nil)
	system := func(title, state string) {
		e.mustPost("/api/items", m{"title": title, "kind": "system", "state": state, "weight": "", "value": "own-product",
			"repo": "", "task": "", "dueDate": "", "dueHardness": "", "system": "", "waitingOn": "", "instruction": "", "reason": "", "draft": false})
	}
	system("Stack", "parked")
	system("Shelf", "parked")
	state := func(id string) (any, any) {
		r := find(rows(e.board(), "items"), "id", id)
		return r["state"], r["derivedState"]
	}
	if s, derived := state("shelf"); s != "parked" || derived != false {
		t.Fatalf("a system without members: %v %v", s, derived)
	}
	e.mustPost("/api/items", with(item("alpha", "one", "light"), m{"system": "stack", "state": "parked", "instruction": ""}))
	e.mustPost("/api/items", with(item("alpha", "two", "light"), m{"system": "stack", "state": "waiting", "waitingOn": "a reply", "instruction": ""}))
	if s, derived := state("stack"); s != "waiting" || derived != true {
		t.Fatalf("parked and waiting members: %v %v", s, derived)
	}
	e.mustPost("/api/items/alpha-one/activate", m{})
	if s, _ := state("stack"); s != "active" {
		t.Fatalf("with an active member: %v", s)
	}
	for _, action := range []string{"park", "activate", "wait"} {
		if code, v := e.post("/api/items/stack/"+action, m{"on": "someone"}); code != 422 || !strings.Contains(fmt.Sprint(v["text"]), "takes its state from them") {
			t.Errorf("%s on a system with members: %d %v", action, code, v)
		}
	}
	data, _ := os.ReadFile(filepath.Join(e.data, "items", "stack.json"))
	if !strings.Contains(string(data), `"state": "parked"`) {
		t.Errorf("the stored system was rewritten: %s", data)
	}
	// Without members its own state applies and can be changed.
	e.mustPost("/api/items/shelf/activate", m{})
	if s, _ := state("shelf"); s != "active" {
		t.Fatalf("a system without members after activate: %v", s)
	}
}

func TestUndoRevertsAFiling(t *testing.T) {
	e := start(t, nil)
	e.mustPost("/api/items", with(item("alpha", "idea", "light"), m{"state": "parked", "instruction": ""}))
	e.mustPost("/api/items", with(item("alpha", "keep", "light"), m{"state": "parked", "instruction": ""}))
	filed := rows(e.board(), "filed")
	first := find(filed, "subject", "new item alpha-idea")
	if first == nil {
		t.Fatalf("filed = %v", filed)
	}
	e.mustPost("/api/filed/"+first["hash"].(string)+"/undo", nil)
	b := e.board()
	if find(rows(b, "items"), "id", "alpha-idea") != nil || find(rows(b, "items"), "id", "alpha-keep") == nil {
		t.Fatalf("after undo: %v", b["items"])
	}
	if find(rows(b, "filed"), "subject", "undo new item alpha-idea") == nil {
		t.Fatalf("the undo is not in the feed: %v", b["filed"])
	}
	// Commits made by anything else are not undone through the page.
	run(t, filepath.Join(e.workspace, "notes"), "git", "commit", "-q", "--allow-empty", "-m", "by hand")
	hash := strings.TrimSpace(run(t, e.data, "git", "rev-parse", "HEAD"))
	if code, v := e.post("/api/filed/"+hash+"/undo", nil); code != 422 || !strings.Contains(fmt.Sprint(v["text"]), "not made by khodam") {
		t.Fatalf("undoing a foreign commit: %d %v", code, v)
	}
}

func TestBrokenItemFileIsReportedNotGuessed(t *testing.T) {
	e := start(t, nil)
	e.mustPost("/api/items", with(item("alpha", "good", "light"), m{"state": "parked", "instruction": ""}))
	os.WriteFile(filepath.Join(e.data, "items", "broken.json"), []byte(`{"id":"broken","title":"x","kind":"item","state":"active","value":"personal"`), 0o644)
	os.WriteFile(filepath.Join(e.data, "items", "no-weight.json"),
		[]byte(`{"id":"no-weight","title":"x","kind":"item","state":"active","value":"personal","created":"2031-01-01T00:00:00Z","updated":"2031-01-01T00:00:00Z"}`), 0o644)
	os.WriteFile(filepath.Join(e.data, "items", "extra.json"),
		[]byte(`{"id":"extra","title":"x","kind":"item","state":"parked","weight":"light","value":"personal","priority":1,"created":"2031-01-01T00:00:00Z","updated":"2031-01-01T00:00:00Z"}`), 0o644)
	b := e.board()
	problems := fmt.Sprint(b["problems"])
	for _, want := range []string{"broken.json", "no-weight.json: invalid weight", `extra.json: json: unknown field "priority"`} {
		if !strings.Contains(problems, want) {
			t.Errorf("problems %q lack %q", problems, want)
		}
	}
	items := rows(b, "items")
	if len(items) != 1 || items[0]["id"] != "alpha-good" {
		t.Fatalf("items = %v", items)
	}
	if b["load"].(float64) != 0 {
		t.Fatalf("a broken file was counted in the load: %v", b["load"])
	}
}

func lateEvenings(days ...int) func(e *env) {
	return func(e *env) {
		dir := filepath.Join(e.home, ".claude", "projects", "earlier")
		os.MkdirAll(dir, 0o755)
		var lines []string
		for _, ago := range days {
			day := time.Now().AddDate(0, 0, -ago)
			at := time.Date(day.Year(), day.Month(), day.Day(), 22, 10, 0, 0, time.Local)
			early := time.Date(day.Year(), day.Month(), day.Day(), 10, 0, 0, 0, time.Local)
			for _, ts := range []time.Time{early, at} {
				line, _ := json.Marshal(m{"type": "user", "timestamp": ts.UTC().Format(time.RFC3339Nano), "message": m{"role": "user", "content": "still at it"}})
				lines = append(lines, string(line))
			}
		}
		// Input shortly before the cutoff hour does not make an evening late:
		// counted, it would lengthen a run that ends the day after.
		for _, ago := range days {
			day := time.Now().AddDate(0, 0, -ago-1)
			before := time.Date(day.Year(), day.Month(), day.Day(), 21, 50, 0, 0, time.Local)
			line, _ := json.Marshal(m{"type": "user", "timestamp": before.UTC().Format(time.RFC3339Nano), "message": m{"role": "user", "content": "nearly done"}})
			lines = append(lines, string(line))
		}
		// Tool results and injected lines late at night are not the user typing.
		day := time.Now().AddDate(0, 0, -6)
		at := time.Date(day.Year(), day.Month(), day.Day(), 23, 0, 0, 0, time.Local).UTC().Format(time.RFC3339Nano)
		tool, _ := json.Marshal(m{"type": "user", "timestamp": at, "message": m{"role": "user", "content": []m{{"type": "tool_result", "content": "ok"}}}})
		meta, _ := json.Marshal(m{"type": "user", "isMeta": true, "timestamp": at, "message": m{"role": "user", "content": "injected"}})
		lines = append(lines, string(tool), string(meta))
		os.WriteFile(filepath.Join(dir, "11111111-2222-3333-4444-555555555555.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	}
}

func TestThreeLateEveningsInARowRaiseAFlagOnce(t *testing.T) {
	e := start(t, lateEvenings(1, 2, 3))
	// The sessions this test starts are dated now; run after 22:00, today
	// extends the run by one.
	want := "3 evenings in a row past 22:00"
	if time.Now().Hour() >= 22 {
		want = "4 evenings in a row past 22:00"
	}
	flag := find(rows(e.board(), "flags"), "id", "evenings")
	if flag == nil || !strings.Contains(flag["text"].(string), want) {
		t.Fatalf("flags = %v", e.board()["flags"])
	}
	e.mustPost("/api/flags/evenings/dismiss", nil)
	if flags := rows(e.board(), "flags"); len(flags) != 0 {
		t.Fatalf("dismissed flag shown again: %v", flags)
	}
	data, _ := os.ReadFile(filepath.Join(e.data, "flags.json"))
	if !strings.Contains(string(data), time.Now().AddDate(0, 0, -3).Format("2006-01-02")) {
		t.Fatalf("flags.json = %s", data)
	}
}

func TestTwoLateEveningsOrABrokenRunRaiseNothing(t *testing.T) {
	// Late on days 2, 3 and 5 is not three in a row, whether or not today
	// counts; day 6 carries only tool output and injected text.
	e := start(t, lateEvenings(2, 3, 5))
	if code, v := e.post("/api/flags/evenings/dismiss", nil); code != 422 {
		t.Fatalf("dismissing a flag that is not raised: %d %v", code, v)
	}
	if flags := rows(e.board(), "flags"); len(flags) != 0 {
		t.Fatalf("flags = %v", flags)
	}
}

func (e *env) attach(id string) (*websocket.Conn, context.Context) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	e.t.Cleanup(cancel)
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.base, "http")+"/ws/attach?id="+id,
		&websocket.DialOptions{HTTPHeader: http.Header{"Origin": {e.base}}})
	if err != nil {
		e.t.Fatal(err)
	}
	return conn, ctx
}

func readUntil(t *testing.T, ctx context.Context, conn *websocket.Conn, want string) {
	t.Helper()
	var seen strings.Builder
	for !strings.Contains(seen.String(), want) {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("terminal closed before %q appeared: %v\nseen: %q", want, err, seen.String())
		}
		seen.Write(data)
	}
}

func TestTerminalCarriesTheSessionAndExitEndsIt(t *testing.T) {
	e := start(t, nil)
	e.mustPost("/api/items", item("alpha", "chat", "light"))
	id := find(rows(e.board(), "items"), "id", "alpha-chat")["worker"].(m)["id"].(string)

	conn, ctx := e.attach(id)
	readUntil(t, ctx, conn, "FAKE SESSION alpha:chat")
	conn.Write(ctx, websocket.MessageBinary, []byte("/ask\r"))
	readUntil(t, ctx, conn, "Which one?")
	e.eventually("the worker's question shows as needing the user", func(b m) bool {
		return find(rows(b, "items"), "id", "alpha-chat")["needsYou"] == true
	})
	conn.Write(ctx, websocket.MessageBinary, []byte("the second\r"))
	readUntil(t, ctx, conn, "You said: the second")
	e.eventually("answered", func(b m) bool { return find(rows(b, "items"), "id", "alpha-chat")["needsYou"] == false })

	// Closing the view leaves the session running.
	conn.Close(websocket.StatusNormalClosure, "")
	time.Sleep(500 * time.Millisecond)
	if w := find(rows(e.board(), "items"), "id", "alpha-chat")["worker"].(m); w["running"] != true {
		t.Fatalf("closing the view ended the session: %v", w)
	}

	// /exit ends it, as it does in a plain terminal.
	conn, ctx = e.attach(id)
	readUntil(t, ctx, conn, "FAKE SESSION alpha:chat")
	conn.Write(ctx, websocket.MessageBinary, []byte("/exit\r"))
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			if websocket.CloseStatus(err) != websocket.StatusNormalClosure || !strings.Contains(err.Error(), "session ended") {
				t.Fatalf("close after /exit: %v", err)
			}
			break
		}
	}
	e.eventually("session ended after /exit", func(b m) bool {
		return find(rows(b, "items"), "id", "alpha-chat")["worker"].(m)["running"] == false
	})
	// The item stays active; only its worker ended.
	if r := find(rows(e.board(), "items"), "id", "alpha-chat"); r["state"] != "active" {
		t.Fatalf("row = %v", r)
	}

	ctx2, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, res, err := websocket.Dial(ctx2, "ws"+strings.TrimPrefix(e.base, "http")+"/ws/attach?id=nothex!!",
		&websocket.DialOptions{HTTPHeader: http.Header{"Origin": {e.base}}}); err == nil || res.StatusCode != 400 {
		t.Fatalf("a malformed session id was accepted")
	}
}

func (e *env) transcripts() string {
	e.t.Helper()
	paths, _ := filepath.Glob(filepath.Join(e.home, ".claude", "projects", "fake", "*.jsonl"))
	var all strings.Builder
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			e.t.Fatal(err)
		}
		all.Write(data)
	}
	return all.String()
}

func TestCoordinatorRelaysAnInstructionToARunningWorker(t *testing.T) {
	e := start(t, nil)
	e.mustPost("/api/items", with(item("alpha", "stale", "light"), m{"instruction": "OLD3D look at it"}))
	e.mustPost("/api/items", with(item("alpha", "question", "light"), m{"instruction": "ASK which bank"}))
	e.mustPost("/api/items", with(item("alpha", "idle", "light"), m{"state": "parked", "instruction": ""}))

	if out, err := e.cli("item", "send", "alpha-stale", "-instruction", "rebase on main\nthen run the tests"); err != nil {
		t.Fatalf("send: %v\n%s", err, out)
	}
	if !strings.Contains(e.transcripts(), `From the coordinator: rebase on main\nthen run the tests`) {
		t.Fatalf("the worker did not receive the instruction as one input:\n%s", e.transcripts())
	}
	_, out := e.do("GET", "/api/items/alpha-stale", "", nil)
	if !strings.Contains(string(out), "instruction-sent") || !strings.Contains(string(out), "then run the tests") {
		t.Fatalf("the relayed instruction is missing from the item's log: %s", out)
	}
	if !strings.Contains(e.gitLog(), "instruction sent to alpha-stale") {
		t.Fatalf("no commit for the relayed instruction:\n%s", e.gitLog())
	}
	// Relayed text is not the user's own input: the worker stays faded.
	row := find(rows(e.board(), "items"), "id", "alpha-stale")
	if row["fade"].(float64) != 3 || row["worker"].(m)["running"] != true {
		t.Fatalf("row after a relayed instruction: %v", row)
	}

	refused := func(what, id, instruction, want string) {
		t.Helper()
		code, body := e.do("POST", "/api/items/"+id+"/send", e.base, m{"instruction": instruction})
		if code != 422 || !strings.Contains(string(body), want) {
			t.Fatalf("%s: %d %s", what, code, body)
		}
	}
	refused("a worker waiting on the user", "alpha-question", "carry on", "waiting on the user")
	refused("an item without a worker", "alpha-idle", "carry on", "no worker")
	refused("an empty instruction", "alpha-stale", "  ", "an instruction is required")
	refused("control characters", "alpha-stale", "carry on\x1b[201~/exit", "control characters")

	// A worker that is open in the page takes an instruction too: it arrives
	// as a queued turn, not as keystrokes in the open terminal.
	id := row["worker"].(m)["id"].(string)
	conn, ctx := e.attach(id)
	readUntil(t, ctx, conn, "FAKE SESSION alpha:stale")
	if out, err := e.cli("item", "send", "alpha-stale", "-instruction", "also update the changelog"); err != nil {
		t.Fatalf("send to a worker open in the page: %v\n%s", err, out)
	}
	if !strings.Contains(e.transcripts(), "From the coordinator: also update the changelog") {
		t.Fatalf("the worker open in the page did not receive the instruction:\n%s", e.transcripts())
	}
	conn.Close(websocket.StatusNormalClosure, "")

	// An instruction delivered by a session message is logged with item sent.
	if out, err := e.cli("item", "sent", "alpha-stale", "-text", "told by message: wait for the review"); err != nil {
		t.Fatalf("sent: %v\n%s", err, out)
	}
	_, out = e.do("GET", "/api/items/alpha-stale", "", nil)
	if n := strings.Count(string(out), `"type":"instruction-sent"`); n != 3 || !strings.Contains(string(out), "told by message: wait for the review") {
		t.Fatalf("the item's log holds %d sent instructions, want 3: %s", n, out)
	}
	if strings.Contains(e.transcripts(), "told by message") {
		t.Fatal("item sent delivered text; it only logs")
	}
	if out, err := e.cli("item", "sent", "alpha-stale", "-text", " "); err == nil || !strings.Contains(out, "is required") {
		t.Fatalf("sent without text: %v %s", err, out)
	}
	if out, err := e.cli("item", "sent", "alpha-idle", "-text", "x"); err == nil || !strings.Contains(out, "no running worker") {
		t.Fatalf("sent for an item without a worker: %v %s", err, out)
	}

	e.claude(e.workspace, "stop", id)
	refused("an ended worker", "alpha-stale", "carry on", "has ended")
	if out, err := e.cli("item", "sent", "alpha-stale", "-text", "x"); err == nil || !strings.Contains(out, "no running worker") {
		t.Fatalf("sent for an ended worker: %v %s", err, out)
	}
	if strings.Contains(e.transcripts(), "carry on") {
		t.Fatalf("a refused instruction reached a worker:\n%s", e.transcripts())
	}
}

func (e *env) cli(args ...string) (string, error) {
	cmd := exec.Command(filepath.Join(binDir, "khodam"), append([]string{"-url", e.base}, args...)...)
	cmd.Env = e.environ
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestCommandLineClientDrivesTheSameBoard(t *testing.T) {
	e := start(t, nil)
	out, err := e.cli("item", "create", "-kind", "item", "-state", "active", "-repo", "group/beta", "-task", "sync", "-weight", "heavy",
		"-value", "paid-delivery", "-due", "2031-02-02", "-hardness", "hard", "-instruction", "start the sync work")
	if err != nil || !strings.Contains(out, `"id": "beta-sync"`) {
		t.Fatalf("create: %v\n%s", err, out)
	}
	if out, err := e.cli("item", "create", "-kind", "item", "-state", "parked", "-title", "Renew the domain", "-weight", "light", "-value", "obligation"); err != nil {
		t.Fatalf("create without a repository: %v\n%s", err, out)
	}
	if out, err := e.cli("item", "create", "-kind", "item", "-state", "parked", "-title", "No value", "-weight", "light"); err == nil || !strings.Contains(out, "invalid value") {
		t.Fatalf("a missing value was accepted: %s", out)
	}
	if out, err := e.cli("item", "park", "beta-sync"); err == nil || !strings.Contains(out, "a reason is required") {
		t.Fatalf("park without a reason: %v\n%s", err, out)
	}
	if out, err := e.cli("item", "park", "beta-sync", "-reason", "client moved the date"); err != nil {
		t.Fatalf("park: %v\n%s", err, out)
	}
	if out, err := e.cli("item", "note", "renew-the-domain", "-text", "registrar reminder arrives in March"); err != nil {
		t.Fatalf("note: %v\n%s", err, out)
	}
	if out, err := e.cli("item", "activate", "beta-sync"); err != nil {
		t.Fatalf("activate: %v\n%s", err, out)
	}
	if out, err := e.cli("item", "start", "beta-sync", "-instruction", "continue from the handoff note"); err != nil {
		t.Fatalf("start: %v\n%s", err, out)
	}
	out, err = e.cli("board")
	if err != nil {
		t.Fatalf("board: %v\n%s", err, out)
	}
	var b m
	if json.Unmarshal([]byte(out), &b) != nil {
		t.Fatalf("board output is not JSON: %s", out)
	}
	sync := find(rows(b, "items"), "id", "beta-sync")
	if sync["state"] != "active" || sync["worker"].(m)["running"] != true {
		t.Fatalf("beta-sync = %v", sync)
	}
	out, _ = e.cli("item", "show", "renew-the-domain")
	if !strings.Contains(out, "registrar reminder arrives in March") {
		t.Fatalf("show: %s", out)
	}
	if out, err := e.cli("session", "stop", sync["worker"].(m)["id"].(string)); err != nil {
		t.Fatalf("session stop: %v\n%s", err, out)
	}
	if _, err := exec.Command(filepath.Join(binDir, "khodam"), "board").CombinedOutput(); err == nil {
		t.Fatal("the client ran without -url")
	}
}

func TestEditChangesAnItemAfterCreation(t *testing.T) {
	e := start(t, nil)
	if out, err := e.cli("item", "create", "-kind", "item", "-state", "active", "-title", "Renew the domain", "-weight", "light", "-value", "obligation", "-draft"); err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	const id = "renew-the-domain"
	row := func() m { return find(rows(e.board(), "items"), "id", id) }
	edit := func(args ...string) (string, error) {
		return e.cli(append([]string{"item", "edit", id}, args...)...)
	}
	refused := func(want string, args ...string) {
		t.Helper()
		before := fmt.Sprint(row())
		if out, err := edit(args...); err == nil || !strings.Contains(out, want) {
			t.Errorf("edit %v: %v %q, want an error with %q", args, err, out, want)
		}
		if after := fmt.Sprint(row()); after != before {
			t.Errorf("a refused edit %v changed the item:\n%s\n%s", args, before, after)
		}
	}

	refused("nothing changes")
	refused("nothing changes", "-title", "Renew the domain")
	refused("a hardness needs a date", "-hardness", "hard")
	refused("no due date to clear", "-no-due")
	refused("invalid due hardness", "-due", "2031-03-04")
	refused("invalid due date", "-due", "4 March", "-hardness", "hard")
	refused("invalid weight", "-weight", "huge")
	refused("invalid value", "-value", "fun")
	refused("title is required", "-title", " ")

	if out, err := edit("-due", "2031-03-04", "-hardness", "soft"); err != nil {
		t.Fatalf("set due: %v\n%s", err, out)
	}
	b := e.board()
	if d := rows(b, "deadlines"); len(d) != 0 {
		// The deadlines list covers the next 14 days only.
		t.Fatalf("deadlines = %v", d)
	}
	if due := row()["due"].(m); due["date"] != "2031-03-04" || due["hardness"] != "soft" {
		t.Fatalf("due = %v", due)
	}
	if out, err := edit("-hardness", "hard"); err != nil {
		t.Fatalf("change hardness alone: %v\n%s", err, out)
	}
	if out, err := edit("-due", "2031-04-05"); err != nil {
		t.Fatalf("change date alone: %v\n%s", err, out)
	}
	if due := row()["due"].(m); due["date"] != "2031-04-05" || due["hardness"] != "hard" {
		t.Fatalf("due = %v", due)
	}
	// The plan: an earliest month and a coarse length, both needed at first.
	refused("needs both an earliest start and a length", "-earliest", "2031-02")
	refused("needs both an earliest start and a length", "-length", "months")
	refused("invalid earliest start", "-earliest", "February", "-length", "months")
	refused("invalid earliest start", "-earliest", "2031-13", "-length", "months")
	refused("invalid plan length", "-earliest", "2031-02", "-length", "ages")
	refused("no plan to clear", "-no-plan")
	if out, err := edit("-earliest", "2031-02", "-length", "months"); err != nil {
		t.Fatalf("set plan: %v\n%s", err, out)
	}
	if out, err := edit("-length", "long"); err != nil {
		t.Fatalf("change length alone: %v\n%s", err, out)
	}
	if p := row()["plan"].(m); p["earliest"] != "2031-02" || p["length"] != "long" {
		t.Fatalf("plan = %v", p)
	}
	if l := e.board()["planLengths"].([]any); len(l) != 3 || l[1].(m)["id"] != "months" || l[1].(m)["minMonths"].(float64) != 2 || l[1].(m)["maxMonths"].(float64) != 5 {
		t.Fatalf("planLengths = %v", l)
	}
	refused("either cleared or set", "-no-plan", "-earliest", "2031-03")
	if out, err := edit("-no-plan"); err != nil {
		t.Fatalf("clear plan: %v\n%s", err, out)
	}
	if p, ok := row()["plan"]; ok {
		t.Fatalf("plan after clearing = %v", p)
	}
	refused("either cleared or set", "-no-due", "-due", "2031-05-06")
	if out, err := edit("-no-due"); err != nil {
		t.Fatalf("clear due: %v\n%s", err, out)
	}
	if due, ok := row()["due"]; ok {
		t.Fatalf("due after clearing = %v", due)
	}

	if out, err := edit("-title", "Renew two domains", "-value", "own-product", "-weight", "heavy", "-confirmed"); err != nil {
		t.Fatalf("edit title, value, weight: %v\n%s", err, out)
	}
	r := row()
	if r["id"] != id || r["title"] != "Renew two domains" || r["value"] != "own-product" || r["weight"] != "heavy" || r["load"].(float64) != 2 || r["draft"] != nil {
		t.Fatalf("row = %v", r)
	}
	refused("not a draft", "-confirmed")

	out, _ := e.cli("item", "show", id)
	for _, want := range []string{`title: \"Renew the domain\" -\u003e \"Renew two domains\"`, `due: none -\u003e 2031-03-04 soft`, `due: 2031-04-05 hard -\u003e none`, `draft confirmed`,
		`plan: none -\u003e from 2031-02, months`, `plan: from 2031-02, long -\u003e none`} {
		if !strings.Contains(out, want) {
			t.Errorf("item log lacks %s:\n%s", want, out)
		}
	}
	if log := e.gitLog(); strings.Count(log, "khodam: edit "+id) != 8 {
		t.Errorf("edits are not committed one by one:\n%s", log)
	}

	// Raising the weight is a priority choice: at the limit it needs a reason.
	if out, err := edit("-weight", "light"); err != nil {
		t.Fatalf("lower the weight: %v\n%s", err, out)
	}
	for _, task := range []string{"one", "two", "three"} {
		e.mustPost("/api/items", item("alpha", task, "heavy"))
	} // load 7
	refused("a reason is required", "-weight", "heavy")
	if out, err := edit("-weight", "heavy", "-reason", "the registrar changed its terms"); err != nil {
		t.Fatalf("raise the weight with a reason: %v\n%s", err, out)
	}
	log, _ := os.ReadFile(filepath.Join(e.data, "log", "priority.jsonl"))
	if !strings.Contains(string(log), `"action":"reweighted","reason":"the registrar changed its terms","load_before":7,"load_after":8`) {
		t.Fatalf("priority log lacks the weight change:\n%s", log)
	}

	e.mustPost("/api/items/"+id+"/close", m{"outcome": "renewed"})
	if out, err := edit("-title", "Later"); err == nil || !strings.Contains(out, "closed") {
		t.Errorf("editing a closed item: %v %q", err, out)
	}
}

func TestServerRefusesToStartWithoutItsSettings(t *testing.T) {
	root := t.TempDir()
	gitRepo(t, filepath.Join(root, "ws", "notes"))
	os.MkdirAll(filepath.Join(root, "up"), 0o755)
	os.WriteFile(filepath.Join(root, "c.md"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "rules.json"), []byte(exampleRules(t)), 0o644)
	full := map[string]string{"-listen": "127.0.0.1:0", "-workspace": filepath.Join(root, "ws"), "-data": filepath.Join(root, "ws", "notes"),
		"-uploads": filepath.Join(root, "up"), "-uploads-keep": "1h", "-usage": filepath.Join(root, "usage.json"), "-usage-probe": "off", "-coordinator-repo": "notes", "-coordinator-instructions": filepath.Join(root, "c.md"),
		"-coordinator-context": filepath.Join(root, "context.txt"), "-rules": filepath.Join(root, "rules.json")}
	try := func(change func(map[string]string)) string {
		args := []string{"serve"}
		set := map[string]string{}
		for k, v := range full {
			set[k] = v
		}
		change(set)
		for k, v := range set {
			args = append(args, k, v)
		}
		cmd := exec.Command(filepath.Join(binDir, "khodam"), args...)
		cmd.Env = append(os.Environ(), "PATH="+binDir+":"+os.Getenv("PATH"))
		done := make(chan []byte, 1)
		go func() { out, _ := cmd.CombinedOutput(); done <- out }()
		select {
		case out := <-done:
			return string(out)
		case <-time.After(3 * time.Second):
			cmd.Process.Kill()
			return "STARTED"
		}
	}
	for flag := range full {
		if out := try(func(s map[string]string) { delete(s, flag) }); !strings.Contains(out, flag+" is required") {
			t.Errorf("without %s: %q", flag, out)
		}
	}
	if out := try(func(s map[string]string) { s["-listen"] = "0.0.0.0:7070" }); !strings.Contains(out, "must be a loopback address") {
		t.Errorf("non-loopback listen: %q", out)
	}
	for _, every := range []string{"often", "0s", "-10m"} {
		if out := try(func(s map[string]string) { s["-usage-probe"] = every }); !strings.Contains(out, "-usage-probe") || out == "STARTED" {
			t.Errorf("-usage-probe %s: %q", every, out)
		}
	}
	for _, keep := range []string{"soon", "0s", "-1h"} {
		if out := try(func(s map[string]string) { s["-uploads-keep"] = keep }); !strings.Contains(out, "-uploads-keep") || out == "STARTED" {
			t.Errorf("-uploads-keep %s: %q", keep, out)
		}
	}
	if out := try(func(s map[string]string) { s["-data"] = filepath.Join(root, "up") }); !strings.Contains(out, "not inside a git repository") {
		t.Errorf("data outside a repository: %q", out)
	}
	if out := try(func(s map[string]string) { s["-coordinator-repo"] = "missing" }); !strings.Contains(out, "is not a git repository under the workspace") {
		t.Errorf("missing coordinator repository: %q", out)
	}
}

// exampleRules is the rules file the repository ships as an example.
func exampleRules(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "examples", "rules.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestTheRulesFileSetsLimitWeightsFadeAndValues(t *testing.T) {
	e := start(t, func(e *env) {
		e.rules = `{"loadLimit": 4, "loadHigh": 2, "weights": {"heavy": 3, "light": 1}, "lateHour": 21, "lateRun": 2,
			"fadeAfter": ["1h", "2h", "100h"], "values": ["billable", "own"]}`
	})
	b := e.board()
	if b["limit"].(float64) != 4 || b["high"].(float64) != 2 || fmt.Sprint(b["weights"]) != "map[heavy:3 light:1]" || fmt.Sprint(b["values"]) != "[billable own]" {
		t.Fatalf("board does not carry the rules: %v %v %v %v", b["limit"], b["high"], b["weights"], b["values"])
	}
	if code, v := e.post("/api/items", item("alpha", "a", "heavy")); code != 422 || !strings.Contains(fmt.Sprint(v), "invalid value \"own-product\": one of billable, own") {
		t.Fatalf("a value outside the rules: %d %v", code, v)
	}
	e.mustPost("/api/items", with(item("alpha", "big", "heavy"), m{"value": "billable", "instruction": "OLD3D look at it"}))
	b = e.board()
	// Three days idle is past the second fade time and short of the third.
	if r := find(rows(b, "items"), "id", "alpha-big"); b["load"].(float64) != 3 || r["load"].(float64) != 3 || r["fade"].(float64) != 2 {
		t.Fatalf("load %v, row %v", b["load"], r)
	}
	code, v := e.post("/api/items", with(item("alpha", "small", "light"), m{"value": "own"}))
	if code != 409 || !strings.Contains(fmt.Sprint(v["reasonRequired"]), "load to 4 of 4") {
		t.Fatalf("reaching the limit of the rules without a reason: %d %v", code, v)
	}
}

func TestAnIncompleteOrInvalidRulesFileStopsTheStart(t *testing.T) {
	root := t.TempDir()
	gitRepo(t, filepath.Join(root, "ws", "notes"))
	os.MkdirAll(filepath.Join(root, "up"), 0o755)
	os.WriteFile(filepath.Join(root, "c.md"), []byte("x"), 0o644)
	rulesFile := filepath.Join(root, "rules.json")
	try := func(rules string) string {
		os.WriteFile(rulesFile, []byte(rules), 0o644)
		cmd := exec.Command(filepath.Join(binDir, "khodam"), "serve", "-listen", "127.0.0.1:0", "-workspace", filepath.Join(root, "ws"),
			"-data", filepath.Join(root, "ws", "notes"), "-uploads", filepath.Join(root, "up"), "-uploads-keep", "1h",
			"-usage", filepath.Join(root, "usage.json"), "-usage-probe", "off", "-coordinator-repo", "notes",
			"-coordinator-instructions", filepath.Join(root, "c.md"), "-coordinator-context", filepath.Join(root, "context.txt"), "-rules", rulesFile)
		cmd.Env = append(os.Environ(), "PATH="+binDir+":"+os.Getenv("PATH"))
		done := make(chan []byte, 1)
		go func() { out, _ := cmd.CombinedOutput(); done <- out }()
		select {
		case out := <-done:
			return string(out)
		case <-time.After(3 * time.Second):
			cmd.Process.Kill()
			return "STARTED"
		}
	}
	var full map[string]any
	if err := json.Unmarshal([]byte(exampleRules(t)), &full); err != nil {
		t.Fatal(err)
	}
	change := func(key string, value any) string {
		rules := map[string]any{}
		for k, v := range full {
			rules[k] = v
		}
		if value == nil {
			delete(rules, key)
		} else {
			rules[key] = value
		}
		data, _ := json.Marshal(rules)
		return string(data)
	}
	for key := range full {
		if out := try(change(key, nil)); !strings.Contains(out, "-rules: ") || !strings.Contains(out, key) || !strings.Contains(out, "required") {
			t.Errorf("without %s: %q", key, out)
		}
	}
	for _, c := range []struct {
		key   string
		value any
		want  string
	}{
		{"colour", "red", "unknown field"},
		{"weights", m{"heavy": 2}, "weights.heavy and weights.light are required"},
		{"weights", m{"heavy": 1, "light": 1}, "heavy more than light"},
		{"loadLimit", 1, "less than one heavy item"},
		{"loadHigh", 8, "below loadLimit"},
		{"lateHour", 24, "from 0 to 23"},
		{"lateRun", 0, "from 1 to 14"},
		{"fadeAfter", []string{"4h", "24h"}, "must hold 3 durations"},
		{"fadeAfter", []string{"4h", "2h", "72h"}, "rising"},
		{"fadeAfter", []string{"soon", "24h", "72h"}, "fadeAfter"},
		{"values", []string{}, "at least one value"},
		{"values", []string{"Paid Work"}, "invalid value"},
		{"values", []string{"own", "own"}, "listed twice"},
	} {
		if out := try(change(c.key, c.value)); !strings.Contains(out, "-rules: ") || !strings.Contains(out, c.want) {
			t.Errorf("%s = %v: %q", c.key, c.value, out)
		}
	}
	if out := try(exampleRules(t)); out != "STARTED" {
		t.Errorf("the example rules: %q", out)
	}
}
