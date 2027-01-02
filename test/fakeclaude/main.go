// Command fakeclaude stands in for the claude executable in tests. It keeps
// its sessions in a JSON file and behaves like the parts of the real runner
// that the harness uses: listing, starting, stopping, removing, attaching and
// sending a prompt to a running session.
//
// The first instruction steers a started session:
//
//	contains "ASK"    the session waits on the user (blocked)
//	contains "WORK"   the session is working
//	contains "OLD3D"  the user's last input is dated three days ago
//	contains "DIES"   the session's process ends at once (failed)
//
// A status line command given with --settings is run when the session starts
// and after each prompt sent with --resume, the way the real runner runs it
// after a reply, with plan usage of 23.5 and 41.2 percent on its input.
// SessionStart hooks given with --settings are run when the conversation is
// cleared or compacted, if their matcher names that source; what a hook
// prints is recorded in the transcript as the real runner records it.
//
// Typed into an attached session:
//
//	/ask      the session starts waiting on the user
//	/clear    a new conversation under a new session id
//	/compact  the conversation is compacted, under the same session id
//	/exit  the client leaves for the session browser (title "claude agents")
//	/stop  the session ends
package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type session struct {
	ID         string `json:"id,omitempty"`
	SessionID  string `json:"sessionId"`
	Name       string `json:"name"`
	Cwd        string `json:"cwd"`
	Kind       string `json:"kind"`
	Status     string `json:"status,omitempty"`
	State      string `json:"state,omitempty"`
	WaitingFor string `json:"waitingFor,omitempty"`
	StartedAt  int64  `json:"startedAt"`
	Pid        int    `json:"pid"`
	// StatusLine is the session's status line command, if it has one.
	StatusLine string `json:"statusLine,omitempty"`
	// Hooks are the session's SessionStart hooks.
	Hooks []hook `json:"hooks,omitempty"`
}

type hook struct {
	Matcher string `json:"matcher"`
	Command string `json:"command"`
}

// locked runs a change of the state file while holding a lock, since the
// server runs several commands at once.
func locked(change func()) {
	f, err := os.OpenFile(statePath()+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		fail("lock state: %v", err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		fail("lock state: %v", err)
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	change()
}

func statePath() string {
	p := os.Getenv("FAKE_CLAUDE_STATE")
	if p == "" {
		fail("FAKE_CLAUDE_STATE is not set")
	}
	return p
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}

func load() []session {
	data, err := os.ReadFile(statePath())
	if os.IsNotExist(err) {
		return []session{}
	}
	if err != nil {
		fail("read state: %v", err)
	}
	var s []session
	if err := json.Unmarshal(data, &s); err != nil {
		fail("parse state: %v", err)
	}
	return s
}

func save(s []session) {
	data, _ := json.Marshal(s)
	tmp := statePath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		fail("write state: %v", err)
	}
	if err := os.Rename(tmp, statePath()); err != nil {
		fail("write state: %v", err)
	}
}

func hexString(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func transcript(sessionID string) string {
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".claude", "projects", "fake")
	os.MkdirAll(dir, 0o755)
	return filepath.Join(dir, sessionID+".jsonl")
}

func appendTranscript(sessionID, typ, text string, at time.Time) {
	line, _ := json.Marshal(map[string]any{"type": typ, "timestamp": at.UTC().Format(time.RFC3339Nano),
		"message": map[string]any{"role": typ, "content": text}})
	f, err := os.OpenFile(transcript(sessionID), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		fail("transcript: %v", err)
	}
	defer f.Close()
	f.Write(append(line, '\n'))
}

func update(id string, change func(*session)) {
	locked(func() {
		sessions := load()
		for i := range sessions {
			if sessions[i].ID == id {
				change(&sessions[i])
				save(sessions)
				return
			}
		}
		fail("no session %s", id)
	})
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		fail("fakeclaude: no command")
	}
	switch {
	case args[0] == "agents":
		data, _ := json.Marshal(load())
		fmt.Println(string(data))

	case args[0] == "--bg":
		statusLine := ""
		var hooks []hook
		for len(args) >= 6 && (args[3] == "--settings" || args[3] == "--model") {
			if args[3] == "--settings" {
				statusLine, hooks = readSettings(args[4])
			}
			args = append(args[:3:3], args[5:]...)
		}
		if len(args) != 4 || args[1] != "--name" {
			fail("usage: --bg --name NAME [--settings JSON] [--model MODEL] INSTRUCTION")
		}
		cwd, _ := os.Getwd()
		if _, err := os.Stat(filepath.Join(cwd, ".untrusted")); err == nil {
			fail("Workspace not trusted. Run `claude` in %s once and accept the trust prompt, then retry.", cwd)
		}
		id := hexString(4)
		s := session{ID: id, SessionID: id + "-" + hexString(2) + "-" + hexString(2) + "-" + hexString(2) + "-" + hexString(6),
			Name: args[2], Cwd: cwd, Kind: "background", Status: "idle", State: "done", StartedAt: time.Now().UnixMilli(), Pid: os.Getpid(),
			StatusLine: statusLine, Hooks: hooks}
		instruction := args[3]
		if strings.Contains(instruction, "DIES") {
			s.Status, s.State = "", "failed"
		}
		if strings.Contains(instruction, "ASK") {
			s.Status, s.State, s.WaitingFor = "waiting", "blocked", "input needed"
		}
		if strings.Contains(instruction, "WORK") {
			s.Status, s.State = "busy", "working"
		}
		at := time.Now()
		if strings.Contains(instruction, "OLD3D") {
			at = at.Add(-73 * time.Hour)
		}
		appendTranscript(s.SessionID, "user", instruction, at)
		appendTranscript(s.SessionID, "assistant", "Reply to: "+instruction, at.Add(time.Second))
		locked(func() { save(append(load(), s)) })
		runStatusLine(statusLine)
		fmt.Printf("backgrounded · %s · %s\n", id, s.Name)

	case args[0] == "stop" && len(args) == 2:
		update(args[1], func(s *session) {
			s.Status, s.WaitingFor = "", ""
			if s.State != "done" {
				s.State = "stopped"
			}
		})
		fmt.Println("stopped", args[1])

	case args[0] == "rm" && len(args) == 2:
		locked(func() {
			sessions := load()
			kept := sessions[:0]
			found := false
			for _, s := range sessions {
				if s.ID == args[1] {
					found = true
					continue
				}
				kept = append(kept, s)
			}
			if !found {
				fail("no session %s", args[1])
			}
			save(kept)
		})
		fmt.Println("removed", args[1])

	case args[0] == "attach" && len(args) == 2:
		attach(args[1])

	case args[0] == "--resume" && len(args) == 3:
		// A prompt given with --resume goes to the running session as its
		// next turn; then the client opens the session.
		var target *session
		sessions := load()
		for i := range sessions {
			if sessions[i].SessionID == args[1] {
				target = &sessions[i]
			}
		}
		if target == nil || target.Status == "" {
			fail("fakeclaude: --resume with a prompt is supported for a running session only")
		}
		if target.State == "blocked" {
			fail("That session is running in the background (%s). Your prompt was not sent to it: it is waiting on your answer to a question.", target.ID)
		}
		fmt.Printf("Sending your prompt to the background session (%s)…\r\n", target.ID)
		line, _ := json.Marshal(map[string]any{"type": "queue-operation", "operation": "enqueue",
			"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "sessionId": target.SessionID, "content": args[2]})
		f, err := os.OpenFile(transcript(target.SessionID), os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			fail("transcript: %v", err)
		}
		f.Write(append(line, '\n'))
		f.Close()
		runStatusLine(target.StatusLine)
		// Drawn with cursor movements in place of spaces, as the real client does.
		fmt.Printf("Sent\x1b[1Cyour\x1b[1Cprompt to the background session (%s); opening it…\r\n", target.ID)
		attach(target.ID)

	default:
		fail("fakeclaude: unsupported command %v", args)
	}
}

func readSettings(settings string) (string, []hook) {
	var s struct {
		StatusLine struct {
			Type    string `json:"type"`
			Command string `json:"command"`
		} `json:"statusLine"`
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(settings), &s); err != nil || s.StatusLine.Type != "command" || s.StatusLine.Command == "" {
		fail("fakeclaude: --settings without a status line command: %s", settings)
	}
	var hooks []hook
	for event, groups := range s.Hooks {
		if event != "SessionStart" {
			fail("fakeclaude: unsupported hook event %s", event)
		}
		for _, g := range groups {
			for _, h := range g.Hooks {
				if h.Type != "command" || h.Command == "" {
					fail("fakeclaude: hook without a command: %s", settings)
				}
				hooks = append(hooks, hook{Matcher: g.Matcher, Command: h.Command})
			}
		}
	}
	return s.StatusLine.Command, hooks
}

// runHooks runs the session's SessionStart hooks whose matcher names the
// source and records what each printed in the transcript.
func runHooks(id, sessionID, source string) {
	var hooks []hook
	locked(func() {
		for _, s := range load() {
			if s.ID == id {
				hooks = s.Hooks
			}
		}
	})
	for _, h := range hooks {
		matches := false
		for _, m := range strings.Split(h.Matcher, "|") {
			matches = matches || m == source
		}
		if !matches {
			continue
		}
		cmd := exec.Command("sh", "-c", h.Command)
		cmd.Stdin = strings.NewReader(fmt.Sprintf(`{"session_id":%q,"hook_event_name":"SessionStart","source":%q}`, sessionID, source))
		out, err := cmd.Output()
		if err != nil {
			fail("fakeclaude: SessionStart hook: %v", err)
		}
		line, _ := json.Marshal(map[string]any{"type": "attachment", "timestamp": time.Now().UTC().Format(time.RFC3339Nano),
			"attachment": map[string]any{"type": "hook_success", "hookName": "SessionStart:" + source, "hookEvent": "SessionStart",
				"content": strings.TrimSpace(string(out)), "exitCode": 0, "command": h.Command}})
		f, err := os.OpenFile(transcript(sessionID), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			fail("transcript: %v", err)
		}
		f.Write(append(line, '\n'))
		f.Close()
	}
}

func runStatusLine(command string) {
	if command == "" {
		return
	}
	now := time.Now().Unix()
	cmd := exec.Command("sh", "-c", command)
	cmd.Stdin = strings.NewReader(fmt.Sprintf(`{"session_id":"x","rate_limits":{"five_hour":{"used_percentage":23.5,"resets_at":%d},"seven_day":{"used_percentage":41.2,"resets_at":%d}}}`,
		now+3600, now+3*86400))
	if out, err := cmd.CombinedOutput(); err != nil {
		fail("fakeclaude: status line command: %v: %s", err, out)
	}
}

func attach(id string) {
	var name, sessionID string
	update(id, func(s *session) {
		name, sessionID = s.Name, s.SessionID
		if s.Status == "" {
			s.Status, s.State = "idle", "done" // attaching resumes an ended session
		}
	})
	fmt.Printf("FAKE SESSION %s\r\n> ", name)
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		line := in.Text()
		// A bracketed paste arrives as one input, line breaks included.
		if strings.Contains(line, "\x1b[200~") {
			for !strings.Contains(line, "\x1b[201~") && in.Scan() {
				line += "\n" + in.Text()
			}
			line = strings.NewReplacer("\x1b[200~", "", "\x1b[201~", "").Replace(line)
		}
		line = strings.TrimSpace(line)
		switch line {
		case "/exit":
			// The real client leaves the session and shows its session browser.
			fmt.Print("\x1b]0;claude agents\x07")
			fmt.Print("FAKE SESSION BROWSER\r\n")
		case "/stop":
			update(id, func(s *session) { s.Status, s.WaitingFor = "", "" })
			fmt.Print("stopped\r\n")
			return
		case "/clear":
			// The real client starts a new conversation under a new session
			// id; the short id stays.
			sessionID = id + "-" + hexString(2) + "-" + hexString(2) + "-" + hexString(2) + "-" + hexString(6)
			update(id, func(s *session) { s.SessionID = sessionID })
			runHooks(id, sessionID, "clear")
			fmt.Print("cleared\r\n> ")
		case "/compact":
			runHooks(id, sessionID, "compact")
			fmt.Print("compacted\r\n> ")
		case "/ask":
			update(id, func(s *session) { s.Status, s.State, s.WaitingFor = "waiting", "blocked", "input needed" })
			fmt.Print("Which one?\r\n> ")
		case "":
			fmt.Print("> ")
		default:
			update(id, func(s *session) { s.Status, s.State, s.WaitingFor = "idle", "done", "" })
			appendTranscript(sessionID, "user", line, time.Now())
			appendTranscript(sessionID, "assistant", "You said: "+line, time.Now())
			fmt.Printf("You said: %s\r\n> ", line)
		}
	}
}
