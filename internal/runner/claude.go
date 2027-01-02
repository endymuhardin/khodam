// Package runner is the only place that talks to the agent runner
// (Claude Code). Everything else in the app goes through it.
package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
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
	// Workspace is the directory under which every repository lives. Workers
	// are only started in git repositories below it.
	Workspace string
	// ProjectsDir is where the runner keeps its transcripts.
	ProjectsDir string
	// Self is this program's executable and UsageFile the file in which
	// started sessions report the plan's usage through `Self statusline`.
	Self      string
	UsageFile string
}

var (
	idPattern      = regexp.MustCompile(`^[0-9a-f]{8}$`)
	taskPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	startedPattern = regexp.MustCompile(`backgrounded · ([0-9a-f]{8}) · `)
)

// run executes claude and returns its standard output. On failure the error
// carries what claude printed, since that text says what to do.
func (c Claude) run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, c.Bin, args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		said := strings.TrimSpace(stderr.String() + "\n" + stdout.String())
		return nil, fmt.Errorf("claude %s: %w: %s", args[0], err, said)
	}
	return stdout.Bytes(), nil
}

// List returns every session the runner knows: interactive ones, running
// background ones, and background ones that have finished or been stopped.
func (c Claude) List(ctx context.Context) ([]Session, error) {
	out, err := c.run(ctx, "", "agents", "--json", "--all")
	if err != nil {
		return nil, err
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
			cmd := exec.Command(c.Bin, "attach", id)
			// Run the client in the session's own folder, which is already
			// trusted, and not in the folder the server was started from.
			cmd.Dir = s.Cwd
			return cmd, nil
		}
	}
	return nil, fmt.Errorf("no background session with id %q", id)
}

// Ended reports whether a session has no running process.
func (s Session) Ended() bool {
	return s.State == "stopped" || s.State == "failed" || s.Status == ""
}

// Running reports whether the background session with this id still has a
// running process.
func (c Claude) Running(ctx context.Context, id string) (bool, error) {
	sessions, err := c.List(ctx)
	if err != nil {
		return false, err
	}
	for _, s := range sessions {
		if s.ID == id {
			return !s.Ended(), nil
		}
	}
	return false, nil
}

// Repos returns the git repositories under the workspace, as paths relative
// to it, down to two levels.
func (c Claude) Repos() ([]string, error) {
	var repos []string
	for _, pattern := range []string{"*/.git", "*/*/.git"} {
		matches, err := filepath.Glob(filepath.Join(c.Workspace, pattern))
		if err != nil {
			return nil, err
		}
		for _, m := range matches {
			rel, err := filepath.Rel(c.Workspace, filepath.Dir(m))
			if err != nil {
				return nil, err
			}
			repos = append(repos, rel)
		}
	}
	return repos, nil
}

// WorkerName is the name given to the worker for a task in a repository.
func WorkerName(repo, task string) string {
	return filepath.Base(repo) + ":" + task
}

// ValidTask reports whether a task name is acceptable.
func ValidTask(task string) bool { return taskPattern.MatchString(task) }

// RepoOf returns the repository a session belongs to, relative to the
// workspace. A session that works in a worktree reports the worktree's
// folder, so the folder is walked upwards until a repository's main checkout
// is found.
func (c Claude) RepoOf(cwd string) string {
	dir := cwd
	if i := strings.Index(dir, "/.claude/worktrees/"); i >= 0 {
		dir = dir[:i]
	}
	rel, err := filepath.Rel(c.Workspace, dir)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return ""
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		return ""
	}
	return rel
}

// Start begins a background session in a repository. The worker is named
// "<repository folder>:<task>". It returns the new session.
func (c Claude) Start(ctx context.Context, repo, task, instruction string) (Session, error) {
	return c.startWith(ctx, repo, task, instruction, "")
}

// StartWithContext starts a session like Start does. The session is given
// the text of the context file again each time its conversation is cleared
// or compacted. The file is read at that moment, not now.
func (c Claude) StartWithContext(ctx context.Context, repo, task, instruction, contextFile string) (Session, error) {
	if contextFile == "" {
		return Session{}, fmt.Errorf("a context file is required")
	}
	return c.startWith(ctx, repo, task, instruction, contextFile)
}

// ProbeModel is the model of a session that exists only to take a
// one-word turn now and then.
const ProbeModel = "haiku"

// StartProbe starts a session like Start does, on the small model.
func (c Claude) StartProbe(ctx context.Context, repo, task, instruction string) (Session, error) {
	return c.startWith(ctx, repo, task, instruction, "", "--model", ProbeModel)
}

func (c Claude) startWith(ctx context.Context, repo, task, instruction, contextFile string, options ...string) (Session, error) {
	id, err := c.start(ctx, repo, task, instruction, contextFile, options...)
	if err != nil {
		return Session{}, err
	}
	sessions, err := c.List(ctx)
	if err != nil {
		return Session{}, err
	}
	for _, s := range sessions {
		if s.ID == id {
			return s, nil
		}
	}
	return Session{}, fmt.Errorf("session %s was started but is not listed", id)
}

func (c Claude) start(ctx context.Context, repo, task, instruction, contextFile string, options ...string) (string, error) {
	if !taskPattern.MatchString(task) {
		return "", fmt.Errorf("invalid task %q: lowercase letters, digits and hyphens only", task)
	}
	if strings.TrimSpace(instruction) == "" {
		return "", fmt.Errorf("an instruction is required to start a worker")
	}
	if strings.HasPrefix(strings.TrimSpace(instruction), "-") {
		return "", fmt.Errorf("an instruction must not start with a hyphen: claude would read it as an option")
	}
	dir := filepath.Join(c.Workspace, repo)
	rel, err := filepath.Rel(c.Workspace, dir)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("repository %q is not under the workspace", repo)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		return "", fmt.Errorf("%q is not a git repository: %w", dir, err)
	}
	name := WorkerName(repo, task)
	sessions, err := c.List(ctx)
	if err != nil {
		return "", err
	}
	for _, s := range sessions {
		if s.Name == name && !s.Ended() {
			return "", fmt.Errorf("a worker named %q is already running (%s)", name, s.ID)
		}
	}
	settings, err := c.settings(contextFile)
	if err != nil {
		return "", err
	}
	args := append([]string{"--bg", "--name", name, "--settings", settings}, options...)
	out, err := c.run(ctx, dir, append(args, instruction)...)
	if err != nil {
		return "", err
	}
	m := startedPattern.FindSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("claude --bg did not report a session id: %s", strings.TrimSpace(string(out)))
	}
	return string(m[1]), nil
}

// Stop ends a background session's process. Its conversation is kept and
// attaching to it again resumes it.
func (c Claude) Stop(ctx context.Context, id string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("invalid session id %q", id)
	}
	_, err := c.run(ctx, "", "stop", id)
	return err
}

// Remove takes an ended background session off the runner's list. Its
// conversation is kept by the runner.
func (c Claude) Remove(ctx context.Context, id string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("invalid session id %q", id)
	}
	_, err := c.run(ctx, "", "rm", id)
	return err
}
