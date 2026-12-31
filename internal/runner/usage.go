package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Window is one of the plan's rate-limit windows.
type Window struct {
	// UsedPercentage is from 0 to 100.
	UsedPercentage float64 `json:"usedPercentage"`
	// ResetsAt is in Unix seconds.
	ResetsAt int64 `json:"resetsAt"`
}

// Usage is the plan usage a session last reported. A window is nil when the
// session did not report it or its reset time has passed.
type Usage struct {
	FiveHour *Window `json:"fiveHour"`
	SevenDay *Window `json:"sevenDay"`
	// ReportedAt is in Unix seconds.
	ReportedAt int64 `json:"reportedAt"`
}

// statusLineSettings is the --settings value that makes a session report its
// plan usage: the runner gives usage figures only to a status line command.
func (c Claude) statusLineSettings() (string, error) {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	settings := map[string]any{"statusLine": map[string]string{
		"type": "command", "command": quote(c.Self) + " statusline -out " + quote(c.UsageFile)}}
	data, err := json.Marshal(settings)
	return string(data), err
}

// RecordUsage reads what the runner passes to a status line command and, when
// it carries plan usage, writes that to the file. It returns the text for the
// status line. Input without usage, as before a session's first reply, leaves
// the file as it is.
func RecordUsage(in io.Reader, file string, now time.Time) (string, error) {
	var input struct {
		RateLimits *struct {
			FiveHour *struct {
				UsedPercentage float64 `json:"used_percentage"`
				ResetsAt       int64   `json:"resets_at"`
			} `json:"five_hour"`
			SevenDay *struct {
				UsedPercentage float64 `json:"used_percentage"`
				ResetsAt       int64   `json:"resets_at"`
			} `json:"seven_day"`
		} `json:"rate_limits"`
	}
	if err := json.NewDecoder(in).Decode(&input); err != nil {
		return "", fmt.Errorf("status line input: %w", err)
	}
	if input.RateLimits == nil || (input.RateLimits.FiveHour == nil && input.RateLimits.SevenDay == nil) {
		return "", nil
	}
	u := Usage{ReportedAt: now.Unix()}
	var parts []string
	if w := input.RateLimits.FiveHour; w != nil {
		u.FiveHour = &Window{UsedPercentage: w.UsedPercentage, ResetsAt: w.ResetsAt}
		parts = append(parts, fmt.Sprintf("5h %.0f%%", w.UsedPercentage))
	}
	if w := input.RateLimits.SevenDay; w != nil {
		u.SevenDay = &Window{UsedPercentage: w.UsedPercentage, ResetsAt: w.ResetsAt}
		parts = append(parts, fmt.Sprintf("7d %.0f%%", w.UsedPercentage))
	}
	data, err := json.Marshal(u)
	if err != nil {
		return "", err
	}
	// Several sessions report at once; a rename keeps the file whole.
	tmp, err := os.CreateTemp(filepath.Dir(file), filepath.Base(file)+".*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), file); err != nil {
		return "", err
	}
	return strings.Join(parts, " · "), nil
}

// Usage returns the plan usage last reported, or nil when no session has
// reported any yet.
func (c Claude) Usage(now time.Time) (*Usage, error) {
	data, err := os.ReadFile(c.UsageFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var u Usage
	if err := json.Unmarshal(data, &u); err != nil {
		return nil, fmt.Errorf("usage file %s: %w", c.UsageFile, err)
	}
	// A window that has reset no longer says anything about the current one.
	if u.FiveHour != nil && u.FiveHour.ResetsAt <= now.Unix() {
		u.FiveHour = nil
	}
	if u.SevenDay != nil && u.SevenDay.ResetsAt <= now.Unix() {
		u.SevenDay = nil
	}
	return &u, nil
}
