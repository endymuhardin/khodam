package runner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var sessionIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type transcriptLine struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	IsMeta    bool   `json:"isMeta"`
	Message   struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// text returns the plain text of a transcript message and whether it
// contains anything other than text, such as a tool result.
func (l transcriptLine) text() (string, bool) {
	var plain string
	if json.Unmarshal(l.Message.Content, &plain) == nil {
		return plain, false
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(l.Message.Content, &blocks) != nil {
		return "", true
	}
	var parts []string
	other := false
	for _, b := range blocks {
		switch b.Type {
		case "text":
			parts = append(parts, b.Text)
		case "image":
		default:
			other = true
		}
	}
	return strings.Join(parts, "\n"), other
}

// typedByUser reports whether a line is something the user entered, as
// opposed to a tool result or text the runner injected.
func (l transcriptLine) typedByUser() bool {
	if l.Type != "user" || l.IsMeta {
		return false
	}
	text, other := l.text()
	if other {
		return false
	}
	text = strings.TrimSpace(text)
	// Text relayed by Send was not typed into this session by the user.
	return !strings.HasPrefix(text, "<") && !strings.HasPrefix(text, RelayPrefix)
}

func (c Claude) transcriptPath(sessionID string) (string, error) {
	if !sessionIDPattern.MatchString(sessionID) {
		return "", fmt.Errorf("invalid session id %q", sessionID)
	}
	matches, err := filepath.Glob(filepath.Join(c.ProjectsDir, "*", sessionID+".jsonl"))
	if err != nil {
		return "", err
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("no transcript for session %s", sessionID)
	}
	return matches[0], nil
}

// Activity is what a session's transcript says about its recent past.
type Activity struct {
	// LastInput is when the user last typed something into the session.
	LastInput time.Time
	// LastReply is the session's most recent text reply.
	LastReply string
}

const tailBytes = 512 * 1024

// Activity reads the end of a session's transcript.
func (c Claude) Activity(sessionID string) (Activity, error) {
	path, err := c.transcriptPath(sessionID)
	if err != nil {
		return Activity{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return Activity{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Activity{}, err
	}
	if info.Size() > tailBytes {
		if _, err := f.Seek(-tailBytes, io.SeekEnd); err != nil {
			return Activity{}, err
		}
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return Activity{}, err
	}
	if info.Size() > tailBytes {
		// Drop the partial first line.
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[i+1:]
		}
	}
	var act Activity
	for _, raw := range bytes.Split(data, []byte("\n")) {
		if !bytes.Contains(raw, []byte(`"type":"user"`)) && !bytes.Contains(raw, []byte(`"type":"assistant"`)) {
			continue
		}
		var line transcriptLine
		if json.Unmarshal(raw, &line) != nil {
			continue
		}
		if line.typedByUser() {
			if t, err := time.Parse(time.RFC3339Nano, line.Timestamp); err == nil {
				act.LastInput = t
			}
		}
		if line.Type == "assistant" {
			if text, _ := line.text(); strings.TrimSpace(text) != "" {
				act.LastReply = strings.TrimSpace(text)
			}
		}
	}
	return act, nil
}

// LateDays returns the local dates, among transcripts changed since the given
// moment, on which the user typed something at or after the given hour.
func (c Claude) LateDays(since time.Time, hour int, loc *time.Location) (map[string]bool, error) {
	paths, err := filepath.Glob(filepath.Join(c.ProjectsDir, "*", "*.jsonl"))
	if err != nil {
		return nil, err
	}
	late := map[string]bool{}
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil || info.ModTime().Before(since) {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1024*1024), 256*1024*1024)
		for sc.Scan() {
			raw := sc.Bytes()
			if !bytes.Contains(raw, []byte(`"type":"user"`)) {
				continue
			}
			var line transcriptLine
			if json.Unmarshal(raw, &line) != nil || !line.typedByUser() {
				continue
			}
			t, err := time.Parse(time.RFC3339Nano, line.Timestamp)
			if err != nil || t.Before(since) {
				continue
			}
			local := t.In(loc)
			if local.Hour() >= hour {
				late[local.Format("2006-01-02")] = true
			}
		}
		err = sc.Err()
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(p), err)
		}
	}
	return late, nil
}
