package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/creack/pty"
)

// RelayPrefix starts every instruction that Send types into a session, so
// the session and its transcript show that the text was relayed and not
// typed there by the user.
const RelayPrefix = "From the coordinator: "

const (
	sendReadyQuiet   = 700 * time.Millisecond
	sendReadyLimit   = 20 * time.Second
	sendConfirmLimit = 20 * time.Second
)

// Send types an instruction into a running background session, the way the
// user would in its terminal, and returns once the session's transcript
// shows it. The runner has no command for this, so Send opens the session in
// a pseudo-terminal, pastes the text, presses Enter and leaves again; the
// session keeps running. A session that is busy queues the instruction.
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
		return fmt.Errorf("session %s is waiting on the user (%s); typed text would answer that question", id, target.WaitingFor)
	}
	sent := time.Now()

	cmd, err := c.AttachCommand(ctx, id)
	if err != nil {
		return err
	}
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	tty, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 200, Rows: 50})
	if err != nil {
		return fmt.Errorf("open session %s: %w", id, err)
	}
	// Closing the terminal ends the attach client only.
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

	output := make(chan int, 64)
	go func() {
		defer close(output)
		buf := make([]byte, 32*1024)
		for {
			n, err := tty.Read(buf)
			if n > 0 {
				output <- n
			}
			if err != nil {
				return
			}
		}
	}()

	// The terminal is ready for input once it has drawn itself and gone quiet.
	drawn := false
	limit := time.After(sendReadyLimit)
ready:
	for {
		quiet := time.After(sendReadyQuiet)
		select {
		case _, open := <-output:
			if !open {
				return fmt.Errorf("session %s closed its terminal before the instruction was typed", id)
			}
			drawn = true
		case <-quiet:
			if drawn {
				break ready
			}
		case <-limit:
			return fmt.Errorf("session %s did not show its terminal within %s", id, sendReadyLimit)
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	// A bracketed paste keeps line breaks inside the instruction from
	// submitting it early.
	if _, err := tty.Write([]byte("\x1b[200~" + text + "\x1b[201~")); err != nil {
		return fmt.Errorf("type into session %s: %w", id, err)
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := tty.Write([]byte("\r")); err != nil {
		return fmt.Errorf("submit to session %s: %w", id, err)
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
			return fmt.Errorf("the instruction was typed into session %s but its transcript does not show it after %s; open the worker and check", id, sendConfirmLimit)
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
