// Package runner is the only place that talks to the agent runner
// (Claude Code). Everything else in the app goes through it.
package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
)

// Session is one entry of `claude agents --json`.
type Session struct {
	ID         string `json:"id"`
	SessionID  string `json:"sessionId"`
	Name       string `json:"name"`
	Cwd        string `json:"cwd"`
	Kind       string `json:"kind"`
	Status     string `json:"status"`
	State      string `json:"state"`
	WaitingFor string `json:"waitingFor"`
	StartedAt  int64  `json:"startedAt"`
	Pid        int    `json:"pid"`
}

// Claude wraps the claude executable.
type Claude struct {
	Bin string
}

var idPattern = regexp.MustCompile(`^[0-9a-f]{8}$`)

// List returns the active sessions, interactive and background.
func (c Claude) List(ctx context.Context) ([]Session, error) {
	out, err := exec.CommandContext(ctx, c.Bin, "agents", "--json").Output()
	if err != nil {
		return nil, fmt.Errorf("claude agents --json: %w", err)
	}
	var sessions []Session
	if err := json.Unmarshal(out, &sessions); err != nil {
		return nil, fmt.Errorf("parse claude agents --json: %w", err)
	}
	return sessions, nil
}

// AttachCommand builds the command that opens a background session in a
// terminal. The id must be the short id of a background session that List
// currently reports.
func (c Claude) AttachCommand(ctx context.Context, id string) (*exec.Cmd, error) {
	if !idPattern.MatchString(id) {
		return nil, fmt.Errorf("invalid session id %q", id)
	}
	sessions, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, s := range sessions {
		if s.ID == id && s.Kind == "background" {
			return exec.Command(c.Bin, "attach", id), nil
		}
	}
	return nil, fmt.Errorf("no background session with id %q", id)
}
