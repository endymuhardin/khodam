package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/creack/pty"
)

// RelayPrefix starts every instruction that Send hands to a session, so the
// session and its transcript show that the text was relayed and not typed
// there by the user.
const RelayPrefix = "From the coordinator: "

const (
	sendAcceptLimit  = 20 * time.Second
	sendConfirmLimit = 20 * time.Second
)

// What the runner prints once it has handed a prompt to a background
// session, and when it has declined to, with escape sequences and spaces
// removed: the runner draws its lines with cursor movements.
const (
	sentMark    = "Sentyourprompttothebackgroundsession"
	notSentMark = "notsent"
)

var escapes = regexp.MustCompile(`\x1b\[[0-9;?<>=]*[a-zA-Z]|\x1b\][^\x07]*\x07|\x1b[()][A-Z0-9]|\x1b.`)

func plain(screen []byte) string {
	return strings.Join(strings.Fields(string(escapes.ReplaceAll(screen, nil))), "")
}

// Send hands an instruction to a running background session as its next
// turn and returns once the session's transcript shows it. It runs
// `claude --resume SESSION PROMPT`, which sends the prompt to the running
// session before opening it; Send leaves as soon as the prompt is sent. The
// runner only does this from a terminal, so the command gets a
// pseudo-terminal. A busy session queues the instruction; a session that
// waits on the user's answer is refused by the runner.
func (c Claude) Send(ctx context.Context, id, text string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("invalid session id %q", id)
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return errors.New("an instruction is required")
	}
	for _, r := range text {
		if r != '\n' && r != '\t' && (r < 0x20 || r == 0x7f) {
			return errors.New("an instruction must not contain control characters")
		}
	}
	text = RelayPrefix + text

	sessions, err := c.List(ctx)
	if err != nil {
		return err
	}
	var target *Session
	for i := range sessions {
		if sessions[i].ID == id && sessions[i].Kind == "background" {
			target = &sessions[i]
		}
	}
	switch {
	case target == nil:
		return fmt.Errorf("no background session with id %q", id)
	case target.Ended():
		return fmt.Errorf("session %s has ended; start its worker again", id)
	case target.State == "blocked":
		return fmt.Errorf("session %s is waiting on the user (%s); the runner sends it nothing until that is answered", id, target.WaitingFor)
	}
	sent := time.Now()

	cmd := exec.Command(c.Bin, "--resume", target.SessionID, text)
	// The session's own folder is already trusted.
	cmd.Dir = target.Cwd
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	tty, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 200, Rows: 50})
	if err != nil {
		return fmt.Errorf("send to session %s: %w", id, err)
	}
	// After sending, the command opens the session; closing its terminal
	// ends that client only.
	defer func() {
		tty.Close()
		done := make(chan struct{})
		go func() { cmd.Wait(); close(done) }()
		select {
		case <-done:
			return
		case <-time.After(2 * time.Second):
		}
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			cmd.Process.Kill()
			<-done
		}
	}()

	output := make(chan []byte, 64)
	go func() {
		defer close(output)
		for {
			buf := make([]byte, 32*1024)
			n, err := tty.Read(buf)
			if n > 0 {
				output <- buf[:n]
			}
			if err != nil {
				return
			}
		}
	}()
	var screen []byte
	limit := time.After(sendAcceptLimit)
accepted:
	for {
		select {
		case chunk, open := <-output:
			screen = append(screen, chunk...)
			said := plain(screen)
			switch {
			case strings.Contains(said, sentMark):
				break accepted
			case strings.Contains(said, notSentMark), !open:
				return fmt.Errorf("session %s did not take the instruction: %s", id, strings.Join(strings.Fields(string(escapes.ReplaceAll(screen, []byte(" ")))), " "))
			}
		case <-limit:
			return fmt.Errorf("session %s did not confirm the instruction within %s", id, sendAcceptLimit)
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	deadline := time.Now().Add(sendConfirmLimit)
	for {
		got, err := c.received(target.SessionID, text, sent)
		if err != nil {
			return err
		}
		if got {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("session %s reported the instruction as sent but its transcript does not show it after %s; open the worker and check", id, sendConfirmLimit)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

// received reports whether a session's transcript holds the given text as
// user input, taken or queued, since the given moment.
func (c Claude) received(sessionID, text string, since time.Time) (bool, error) {
	path, err := c.transcriptPath(sessionID)
	if err != nil {
		return false, err
	}
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	want := squash(text)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 256*1024*1024)
	for sc.Scan() {
		raw := sc.Bytes()
		if !bytes.Contains(raw, []byte(`"type":"user"`)) && !bytes.Contains(raw, []byte(`"type":"queue-operation"`)) {
			continue
		}
		var line struct {
			transcriptLine
			Operation string `json:"operation"`
			Content   string `json:"content"`
		}
		if json.Unmarshal(raw, &line) != nil {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, line.Timestamp)
		if err != nil || at.Before(since.Add(-time.Second)) {
			continue
		}
		var got string
		switch {
		case line.Type == "queue-operation" && line.Operation == "enqueue":
			got = line.Content
		case line.Type == "user" && !line.IsMeta:
			got, _ = line.text()
		}
		if strings.Contains(squash(got), want) {
			return true, nil
		}
	}
	return false, sc.Err()
}
