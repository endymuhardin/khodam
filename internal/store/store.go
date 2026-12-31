// Package store keeps the harness's records as plain files: one JSON file
// per item, append-only JSON Lines logs, and markdown notes. The directory is
// expected to sit inside a git repository; every change is committed.
package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	StateActive  = "active"
	StateWaiting = "waiting"
	StateParked  = "parked"
	StateClosed  = "closed"

	KindItem   = "item"
	KindSystem = "system"

	WeightHeavy = "heavy"
	WeightLight = "light"
)

// Values an item can serve, in the order shown to the user.
var Values = []string{"paid-delivery", "unpaid-pursuit", "obligation", "own-product", "capacity-building", "personal"}

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,79}$`)
var datePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

type Due struct {
	Date     string `json:"date"`
	Hardness string `json:"hardness"`
}

// Plan is a rough intention, not a deadline: the month the work can start
// at the earliest, and about how long it takes.
type Plan struct {
	Earliest string `json:"earliest"`
	Length   string `json:"length"`
}

// PlanLength is one coarse size of work, as a range of months.
type PlanLength struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	MinMonths int    `json:"minMonths"`
	MaxMonths int    `json:"maxMonths"`
}

// PlanLengths are the sizes a plan can have, shortest first.
var PlanLengths = []PlanLength{
	{"weeks", "under a month", 1, 1},
	{"months", "2 to 5 months", 2, 5},
	{"long", "6 to 12 months", 6, 12},
}

var monthPattern = regexp.MustCompile(`^\d{4}-\d{2}$`)

func (p Plan) validate() error {
	if !monthPattern.MatchString(p.Earliest) {
		return fmt.Errorf("invalid earliest start %q: YYYY-MM", p.Earliest)
	}
	if _, err := time.Parse("2006-01", p.Earliest); err != nil {
		return fmt.Errorf("invalid earliest start %q", p.Earliest)
	}
	var ids []string
	for _, l := range PlanLengths {
		if l.ID == p.Length {
			return nil
		}
		ids = append(ids, l.ID)
	}
	return fmt.Errorf("invalid plan length %q: one of %s", p.Length, strings.Join(ids, ", "))
}

type Waiting struct {
	On    string `json:"on"`
	Since string `json:"since"`
}

// Item is one unit of work on the board. A system is an item of kind
// "system" that groups other items through their System field.
type Item struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Kind      string   `json:"kind"`
	State     string   `json:"state"`
	Weight    string   `json:"weight,omitempty"`
	Value     string   `json:"value"`
	Due       *Due     `json:"due,omitempty"`
	Plan      *Plan    `json:"plan,omitempty"`
	System    string   `json:"system,omitempty"`
	Repo      string   `json:"repo,omitempty"`
	Task      string   `json:"task,omitempty"`
	SessionID string   `json:"session_id,omitempty"`
	Waiting   *Waiting `json:"waiting,omitempty"`
	Draft     bool     `json:"draft,omitempty"`
	Created   string   `json:"created"`
	Updated   string   `json:"updated"`
}

// Load is what the item adds to the weighted load when it is active.
func (it Item) Load() int {
	if it.Kind == KindSystem || it.State != StateActive {
		return 0
	}
	if it.Weight == WeightHeavy {
		return 2
	}
	return 1
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// Validate reports the first thing wrong with an item.
func (it Item) Validate() error {
	if !idPattern.MatchString(it.ID) {
		return fmt.Errorf("invalid id %q: lowercase letters, digits, dots and hyphens", it.ID)
	}
	if strings.TrimSpace(it.Title) == "" {
		return errors.New("title is required")
	}
	if it.Kind != KindItem && it.Kind != KindSystem {
		return fmt.Errorf("invalid kind %q", it.Kind)
	}
	if !contains([]string{StateActive, StateWaiting, StateParked, StateClosed}, it.State) {
		return fmt.Errorf("invalid state %q", it.State)
	}
	if !contains(Values, it.Value) {
		return fmt.Errorf("invalid value %q: one of %s", it.Value, strings.Join(Values, ", "))
	}
	if it.Kind == KindItem && it.Weight != WeightHeavy && it.Weight != WeightLight {
		return fmt.Errorf("invalid weight %q: heavy or light", it.Weight)
	}
	if it.Kind == KindSystem && (it.Weight != "" || it.Repo != "" || it.Task != "" || it.System != "") {
		return errors.New("a system carries no weight, repo, task or parent system")
	}
	if it.Due != nil {
		if !datePattern.MatchString(it.Due.Date) {
			return fmt.Errorf("invalid due date %q: YYYY-MM-DD", it.Due.Date)
		}
		if _, err := time.Parse("2006-01-02", it.Due.Date); err != nil {
			return fmt.Errorf("invalid due date %q", it.Due.Date)
		}
		if it.Due.Hardness != "hard" && it.Due.Hardness != "soft" {
			return fmt.Errorf("invalid due hardness %q: hard or soft", it.Due.Hardness)
		}
	}
	if it.Plan != nil {
		if it.Kind == KindSystem {
			return errors.New("a system carries no plan; plan its members")
		}
		if err := it.Plan.validate(); err != nil {
			return err
		}
	}
	if (it.Repo == "") != (it.Task == "") {
		return errors.New("repo and task go together")
	}
	if it.State == StateWaiting {
		if it.Waiting == nil || strings.TrimSpace(it.Waiting.On) == "" || !datePattern.MatchString(it.Waiting.Since) {
			return errors.New("a waiting item names who it waits on and since which date")
		}
	} else if it.Waiting != nil {
		return errors.New("only a waiting item carries waiting details")
	}
	if it.Created == "" || it.Updated == "" {
		return errors.New("created and updated are required")
	}
	return nil
}

// Event is one line of the event log.
type Event struct {
	Time   string `json:"time"`
	Item   string `json:"item"`
	Type   string `json:"type"`
	Text   string `json:"text,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// Priority is one line of the priority log: a choice and why it was made.
type Priority struct {
	Time       string `json:"time"`
	Item       string `json:"item"`
	Action     string `json:"action"`
	Reason     string `json:"reason"`
	LoadBefore int    `json:"load_before"`
	LoadAfter  int    `json:"load_after"`
}

// Flags records which raised flags the user has dismissed.
type Flags struct {
	// LoadDismissed is true from the moment the load flag is dismissed until
	// the load drops below the limit again.
	LoadDismissed bool `json:"load_dismissed"`
	// EveningRunDismissed is the first day of the last dismissed run of late
	// evenings.
	EveningRunDismissed string `json:"evening_run_dismissed"`
}

type Store struct {
	Dir string
}

func (s Store) itemsDir() string { return filepath.Join(s.Dir, "items") }
func (s Store) notesDir() string { return filepath.Join(s.Dir, "notes") }
func (s Store) logDir() string   { return filepath.Join(s.Dir, "log") }

// Init creates the directory layout. The directory itself must exist.
func (s Store) Init() error {
	if info, err := os.Stat(s.Dir); err != nil || !info.IsDir() {
		return fmt.Errorf("data directory %q does not exist", s.Dir)
	}
	if _, err := s.git("rev-parse", "--show-toplevel"); err != nil {
		return fmt.Errorf("data directory %q is not inside a git repository: %w", s.Dir, err)
	}
	for _, d := range []string{s.itemsDir(), s.notesDir(), s.logDir()} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// Items reads every item file. A file that cannot be read or is invalid is
// reported in the second result and left out of the first; it is never
// repaired or guessed at.
func (s Store) Items() ([]Item, []string) {
	paths, err := filepath.Glob(filepath.Join(s.itemsDir(), "*.json"))
	if err != nil {
		return nil, []string{err.Error()}
	}
	sort.Strings(paths)
	var items []Item
	var problems []string
	for _, p := range paths {
		it, err := readItem(p)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", filepath.Base(p), err))
			continue
		}
		items = append(items, it)
	}
	return items, problems
}

func readItem(path string) (Item, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Item{}, err
	}
	var it Item
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&it); err != nil {
		return Item{}, err
	}
	if it.ID+".json" != filepath.Base(path) {
		return Item{}, fmt.Errorf("id %q does not match the file name", it.ID)
	}
	if err := it.Validate(); err != nil {
		return Item{}, err
	}
	return it, nil
}

// Item reads one item by id.
func (s Store) Item(id string) (Item, error) {
	if !idPattern.MatchString(id) {
		return Item{}, fmt.Errorf("invalid id %q", id)
	}
	return readItem(filepath.Join(s.itemsDir(), id+".json"))
}

// Exists reports whether an item file with this id is present.
func (s Store) Exists(id string) bool {
	_, err := os.Stat(filepath.Join(s.itemsDir(), id+".json"))
	return err == nil
}

// Save validates and writes an item.
func (s Store) Save(it Item) error {
	if err := it.Validate(); err != nil {
		return fmt.Errorf("item %q: %w", it.ID, err)
	}
	data, err := json.MarshalIndent(it, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.itemsDir(), it.ID+".json"), append(data, '\n'), 0o644)
}

func appendLine(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(data, '\n'))
	return err
}

func (s Store) AppendEvent(e Event) error {
	return appendLine(filepath.Join(s.logDir(), "events.jsonl"), e)
}

func (s Store) AppendPriority(p Priority) error {
	return appendLine(filepath.Join(s.logDir(), "priority.jsonl"), p)
}

// Events returns the logged events for one item, oldest first.
func (s Store) Events(item string) ([]Event, error) {
	f, err := os.Open(filepath.Join(s.logDir(), "events.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var events []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	line := 0
	for sc.Scan() {
		line++
		var e Event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("events.jsonl line %d: %w", line, err)
		}
		if e.Item == item {
			events = append(events, e)
		}
	}
	return events, sc.Err()
}

// Note returns an item's handoff note, empty when none was written.
func (s Store) Note(id string) (string, error) {
	data, err := os.ReadFile(filepath.Join(s.notesDir(), id+".md"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return string(data), err
}

func (s Store) WriteNote(id, text string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("invalid id %q", id)
	}
	return os.WriteFile(filepath.Join(s.notesDir(), id+".md"), []byte(strings.TrimRight(text, "\n")+"\n"), 0o644)
}

func (s Store) Flags() (Flags, error) {
	data, err := os.ReadFile(filepath.Join(s.Dir, "flags.json"))
	if errors.Is(err, os.ErrNotExist) {
		return Flags{}, nil
	}
	if err != nil {
		return Flags{}, err
	}
	var f Flags
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return Flags{}, fmt.Errorf("flags.json: %w", err)
	}
	return f, nil
}

func (s Store) SaveFlags(f Flags) error {
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.Dir, "flags.json"), append(data, '\n'), 0o644)
}

func (s Store) git(args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", s.Dir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// CommitPrefix marks the commits this program makes, so the activity feed
// and undo touch nothing else in the repository.
const CommitPrefix = "khodam: "

// Commit records every change under the data directory as one commit. It
// returns an empty hash when there was nothing to commit.
func (s Store) Commit(subject string) (string, error) {
	if _, err := s.git("add", "-A", "--", "."); err != nil {
		return "", err
	}
	status, err := s.git("status", "--porcelain", "--", ".")
	if err != nil {
		return "", err
	}
	if status == "" {
		return "", nil
	}
	if _, err := s.git("commit", "-q", "-m", CommitPrefix+subject, "--", "."); err != nil {
		return "", err
	}
	return s.git("rev-parse", "HEAD")
}

// Filing is one commit made by this program.
type Filing struct {
	Hash    string `json:"hash"`
	Time    string `json:"time"`
	Subject string `json:"subject"`
}

// Feed lists this program's commits since the given moment, newest first.
func (s Store) Feed(since time.Time) ([]Filing, error) {
	out, err := s.git("log", "--since="+since.Format(time.RFC3339), "--grep=^"+CommitPrefix, "--format=%H%x09%cI%x09%s", "--", ".")
	if err != nil {
		return nil, err
	}
	var feed []Filing
	for _, line := range strings.Split(out, "\n") {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		feed = append(feed, Filing{Hash: parts[0], Time: parts[1], Subject: strings.TrimPrefix(parts[2], CommitPrefix)})
	}
	return feed, nil
}

// Undo reverts one of this program's commits with a new commit.
func (s Store) Undo(hash string) error {
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(hash) {
		return fmt.Errorf("invalid commit %q", hash)
	}
	subject, err := s.git("log", "-1", "--format=%s", hash)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(subject, CommitPrefix) {
		return fmt.Errorf("commit %s was not made by khodam", hash[:8])
	}
	if strings.HasPrefix(subject, CommitPrefix+"undo ") {
		return errors.New("an undo is not undone; redo the action instead")
	}
	// Apply the reverse of that commit's changes to items, notes and flags,
	// then commit them as a new change. The logs are append-only: the undo
	// is added to them, the undone lines stay. Nothing else in the
	// repository is touched.
	top, err := s.git("rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	diff := exec.Command("git", "-C", s.Dir, "diff", hash+"~1", hash, "--", ".", ":(exclude)log")
	patch, err := diff.Output()
	if err != nil {
		return fmt.Errorf("git diff: %w", err)
	}
	apply := exec.Command("git", "-C", top, "apply", "-R", "--whitespace=nowarn")
	apply.Stdin = bytes.NewReader(patch)
	if out, err := apply.CombinedOutput(); err != nil {
		return fmt.Errorf("cannot undo, later changes touch the same lines: %s", strings.TrimSpace(string(out)))
	}
	what := strings.TrimPrefix(subject, CommitPrefix)
	if err := s.AppendEvent(Event{Time: time.Now().Format(time.RFC3339), Type: "undone", Text: what}); err != nil {
		return err
	}
	_, err = s.Commit("undo " + what)
	return err
}
