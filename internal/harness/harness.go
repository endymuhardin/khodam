// Package harness holds the rules: what is on the board, what counts toward
// the load, when a reason is required and when a flag is raised.
package harness

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/endymuhardin/khodam/internal/runner"
	"github.com/endymuhardin/khodam/internal/store"
)

// ReasonRequired is returned when an action is a trade-off and no reason was
// given. The message is the question to put to the user.
type ReasonRequired struct{ Question string }

func (e ReasonRequired) Error() string { return e.Question }

// Runner is what the harness needs from the agent runner.
type Runner interface {
	List(ctx context.Context) ([]runner.Session, error)
	Start(ctx context.Context, repo, task, instruction string) (runner.Session, error)
	StartProbe(ctx context.Context, repo, task, instruction string) (runner.Session, error)
	StartWithContext(ctx context.Context, repo, task, instruction, contextFile string) (runner.Session, error)
	Stop(ctx context.Context, id string) error
	Send(ctx context.Context, id, text string) error
	Remove(ctx context.Context, id string) error
	Activity(sessionID string) (runner.Activity, error)
	LateDays(since time.Time, hour int, loc *time.Location) (map[string]bool, error)
	RepoOf(cwd string) string
	Usage(now time.Time) (*runner.Usage, error)
}

type Harness struct {
	Store  store.Store
	Runner Runner
	// CoordinatorRepo is the repository the coordinator session lives in,
	// relative to the workspace.
	CoordinatorRepo string
	Rules           Rules
	Now             func() time.Time

	mu       sync.Mutex
	sessions []runner.Session
	listedAt time.Time
	late     map[string]bool
	lateAt   time.Time
	lateErr  error
}

const coordinatorTask = "coordinator"

// probeTask names the session that takes a one-word turn at intervals so
// that the plan usage on the board stays current. It lives in the
// coordinator's repository.
const probeTask = "usage-probe"

// The probe's texts start with the relay prefix so that they never count as
// the user's own input.
const (
	probeInstruction = runner.RelayPrefix + "this session only measures the plan usage for the khodam harness. " +
		"Reply with the single word ok to every message. Use no tools."
	probeMessage = "ok"
)

func (h *Harness) ProbeName() string {
	return runner.WorkerName(h.CoordinatorRepo, probeTask)
}

// ProbeUsage gives the probe session one small turn, which makes it report
// the plan usage. It starts the session when none is running and removes
// probe sessions that have ended.
func (h *Harness) ProbeUsage(ctx context.Context) error {
	h.forgetSessions()
	sessions, err := h.Sessions(ctx)
	if err != nil {
		return err
	}
	defer h.forgetSessions()
	var running *runner.Session
	for i, s := range sessions {
		if s.Name != h.ProbeName() || s.Kind != "background" {
			continue
		}
		if !s.Ended() {
			running = &sessions[i]
			continue
		}
		if err := h.Runner.Remove(ctx, s.ID); err != nil {
			return fmt.Errorf("remove ended usage probe %s: %w", s.ID, err)
		}
	}
	if running != nil {
		return h.Runner.Send(ctx, running.ID, probeMessage)
	}
	_, err = h.Runner.StartProbe(ctx, h.CoordinatorRepo, probeTask, probeInstruction)
	return err
}

// ProbeUsageIfStale probes unless a session has reported the plan usage
// within the given time: a session at work reports after each of its turns,
// so a probe then adds nothing.
func (h *Harness) ProbeUsageIfStale(ctx context.Context, within time.Duration) error {
	now := h.Now()
	u, err := h.Runner.Usage(now)
	if err != nil {
		return err
	}
	if u != nil && now.Sub(time.Unix(u.ReportedAt, 0)) < within {
		return nil
	}
	return h.ProbeUsage(ctx)
}

// refreshLimit is how long RefreshUsage waits for the probe's report.
const refreshLimit = time.Minute

// RefreshUsage probes now and returns the plan usage once a session has
// reported it.
func (h *Harness) RefreshUsage(ctx context.Context) (*runner.Usage, error) {
	asked := h.Now().Unix()
	if err := h.ProbeUsage(ctx); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(refreshLimit)
	for {
		u, err := h.Runner.Usage(h.Now())
		if err != nil {
			return nil, err
		}
		if u != nil && u.ReportedAt >= asked {
			return u, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the usage probe took its turn but nothing was reported within %s", refreshLimit)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (h *Harness) CoordinatorName() string {
	return runner.WorkerName(h.CoordinatorRepo, coordinatorTask)
}

// Sessions returns the runner's session list, at most two seconds old.
func (h *Harness) Sessions(ctx context.Context) ([]runner.Session, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sessions != nil && h.Now().Sub(h.listedAt) < 2*time.Second {
		return h.sessions, nil
	}
	sessions, err := h.Runner.List(ctx)
	if err != nil {
		return nil, err
	}
	if sessions == nil {
		sessions = []runner.Session{}
	}
	h.sessions, h.listedAt = sessions, h.Now()
	return sessions, nil
}

func (h *Harness) forgetSessions() {
	h.mu.Lock()
	h.sessions = nil
	h.mu.Unlock()
}

// Worker is the session serving an item, as the page needs it.
type Worker struct {
	ID         string `json:"id"`
	SessionID  string `json:"sessionId"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Cwd        string `json:"cwd"`
	Status     string `json:"status"`
	State      string `json:"state"`
	WaitingFor string `json:"waitingFor"`
	Running    bool   `json:"running"`
	// Attachable is true when the session can be shown in the page.
	Attachable bool `json:"attachable"`
}

func toWorker(s runner.Session) *Worker {
	return &Worker{ID: s.ID, SessionID: s.SessionID, Name: s.Name, Kind: s.Kind, Cwd: s.Cwd, Status: s.Status,
		State: s.State, WaitingFor: s.WaitingFor, Running: !s.Ended(), Attachable: s.Kind == "background"}
}

// Row is one item on the board with what is computed for it.
type Row struct {
	store.Item
	Name     string  `json:"name"`
	Worker   *Worker `json:"worker"`
	NeedsYou bool    `json:"needsYou"`
	Load     int     `json:"load"`
	// Fade is 0 to 3: how long the worker has gone without input.
	Fade      int    `json:"fade"`
	LastInput string `json:"lastInput,omitempty"`
	// WaitingDays is the number of days since a waiting item's last contact.
	WaitingDays int `json:"waitingDays"`
	// DueDays is the number of days until the due date.
	DueDays int `json:"dueDays"`
	// DerivedState is true for a system with members: its state is that of
	// its most active member, not the one stored for it.
	DerivedState bool `json:"derivedState"`
}

// activity orders the states a member can give its system.
var activity = map[string]int{store.StateParked: 1, store.StateWaiting: 2, store.StateActive: 3}

type Flag struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type Deadline struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Date     string `json:"date"`
	Hardness string `json:"hardness"`
	Days     int    `json:"days"`
}

type Board struct {
	Now             string   `json:"now"`
	CoordinatorName string   `json:"coordinatorName"`
	Coordinator     *Worker  `json:"coordinator"`
	Items           []Row    `json:"items"`
	Untracked       []Worker `json:"untracked"`
	Load            int      `json:"load"`
	Limit           int      `json:"limit"`
	// High is the load from which the page shows the load as getting high.
	High int `json:"high"`
	// Weights is what an active item of each weight adds to the load.
	Weights      map[string]int     `json:"weights"`
	NextDeadline *Deadline          `json:"nextDeadline"`
	Deadlines    []Deadline         `json:"deadlines"`
	Filed        []store.Filing     `json:"filed"`
	Flags        []Flag             `json:"flags"`
	Problems     []string           `json:"problems"`
	Values       []string           `json:"values"`
	PlanLengths  []store.PlanLength `json:"planLengths"`
	// Usage is the Claude plan usage last reported by a session, nil when
	// none has reported yet.
	Usage *runner.Usage `json:"usage"`
}

// Name is how an item is shown: its worker name when it has one.
func Name(it store.Item) string {
	if it.Repo != "" {
		return runner.WorkerName(it.Repo, it.Task)
	}
	return it.Title
}

// sessionFor finds the session serving an item: by recorded session id, or
// else the newest session carrying the worker's name. /clear gives a
// background session a new session id and leaves its short id, which is the
// start of the id it was started with; such a session still serves the item.
func sessionFor(it store.Item, sessions []runner.Session) (runner.Session, bool) {
	if it.SessionID != "" {
		for _, s := range sessions {
			if s.SessionID == it.SessionID {
				return s, true
			}
		}
		for _, s := range sessions {
			if s.Kind == "background" && s.ID != "" && strings.HasPrefix(it.SessionID, s.ID+"-") {
				return s, true
			}
		}
		return runner.Session{}, false
	}
	if it.Repo == "" {
		return runner.Session{}, false
	}
	name := runner.WorkerName(it.Repo, it.Task)
	var best runner.Session
	found := false
	for _, s := range sessions {
		if s.Name == name && s.Kind == "background" && (!found || s.StartedAt > best.StartedAt) {
			best, found = s, true
		}
	}
	return best, found
}

func daysBetween(from, to time.Time) int {
	y1, m1, d1 := from.Date()
	y2, m2, d2 := to.Date()
	a := time.Date(y1, m1, d1, 0, 0, 0, 0, time.UTC)
	b := time.Date(y2, m2, d2, 0, 0, 0, 0, time.UTC)
	return int(b.Sub(a).Hours() / 24)
}

// Board assembles everything the page shows.
func (h *Harness) Board(ctx context.Context) (Board, error) {
	now := h.Now()
	items, problems := h.Store.Items()
	sessions, err := h.Sessions(ctx)
	if err != nil {
		return Board{}, err
	}
	b := Board{Now: now.Format(time.RFC3339), CoordinatorName: h.CoordinatorName(), Limit: h.Rules.LoadLimit, High: h.Rules.LoadHigh,
		Weights: map[string]int{store.WeightHeavy: h.Rules.HeavyLoad, store.WeightLight: h.Rules.LightLoad},
		Items:   []Row{}, Untracked: []Worker{}, Deadlines: []Deadline{}, Filed: []store.Filing{}, Flags: []Flag{},
		Problems: problems, Values: h.Rules.Values, PlanLengths: store.PlanLengths, Load: h.Rules.TotalLoad(items)}
	if b.Problems == nil {
		b.Problems = []string{}
	}
	if b.Usage, err = h.Runner.Usage(now); err != nil {
		b.Problems = append(b.Problems, "Claude usage: "+err.Error())
	}

	claimed := map[string]bool{}
	var coordinator runner.Session
	haveCoordinator := false
	for _, s := range sessions {
		if s.Name == b.CoordinatorName && s.Kind == "background" && (!haveCoordinator || s.StartedAt > coordinator.StartedAt) {
			coordinator, haveCoordinator = s, true
		}
	}
	for _, s := range sessions {
		// The coordinator and the usage probe are the server's own sessions.
		if (s.Name == b.CoordinatorName || s.Name == h.ProbeName()) && s.Kind == "background" {
			claimed[s.SessionID] = true
		}
	}
	if haveCoordinator {
		b.Coordinator = toWorker(coordinator)
	}

	for _, it := range items {
		if it.State == store.StateClosed {
			if s, ok := sessionFor(it, sessions); ok {
				claimed[s.SessionID] = true
			}
			continue
		}
		row := Row{Item: it, Name: Name(it), Load: h.Rules.Load(it)}
		if s, ok := sessionFor(it, sessions); ok {
			claimed[s.SessionID] = true
			row.Worker = toWorker(s)
			if it.State == store.StateActive {
				row.NeedsYou = s.State == "blocked" || s.Status == "waiting"
				if act, err := h.Runner.Activity(s.SessionID); err == nil && !act.LastInput.IsZero() {
					row.LastInput = act.LastInput.Format(time.RFC3339)
					row.Fade = h.Rules.fadeFor(now.Sub(act.LastInput))
				}
			}
		}
		if it.Waiting != nil {
			if since, err := time.ParseInLocation("2006-01-02", it.Waiting.Since, now.Location()); err == nil {
				row.WaitingDays = daysBetween(since, now)
			}
		}
		if it.Due != nil {
			if due, err := time.ParseInLocation("2006-01-02", it.Due.Date, now.Location()); err == nil {
				row.DueDays = daysBetween(now, due)
				d := Deadline{ID: it.ID, Name: row.Name, Date: it.Due.Date, Hardness: it.Due.Hardness, Days: row.DueDays}
				if row.DueDays <= 14 {
					b.Deadlines = append(b.Deadlines, d)
				}
				if it.Due.Hardness == "hard" && (b.NextDeadline == nil || d.Date < b.NextDeadline.Date) {
					next := d
					b.NextDeadline = &next
				}
			}
		}
		b.Items = append(b.Items, row)
	}
	// A system's load is the sum of its members'.
	for i := range b.Items {
		if b.Items[i].Kind != store.KindSystem {
			continue
		}
		for _, other := range b.Items {
			if other.System == b.Items[i].ID {
				b.Items[i].Load += other.Load
				b.Items[i].NeedsYou = b.Items[i].NeedsYou || other.NeedsYou
				if !b.Items[i].DerivedState || activity[other.State] > activity[b.Items[i].State] {
					b.Items[i].State, b.Items[i].Waiting, b.Items[i].DerivedState = other.State, nil, true
				}
			}
		}
	}
	sort.SliceStable(b.Deadlines, func(i, j int) bool {
		if (b.Deadlines[i].Hardness == "hard") != (b.Deadlines[j].Hardness == "hard") {
			return b.Deadlines[i].Hardness == "hard"
		}
		return b.Deadlines[i].Date < b.Deadlines[j].Date
	})

	// An ended session that belongs to no item has nothing left to track.
	// The list keeps ended sessions because an item shows its worker's result.
	for _, s := range sessions {
		if !claimed[s.SessionID] && !s.Ended() {
			b.Untracked = append(b.Untracked, *toWorker(s))
		}
	}

	y, m, d := now.Date()
	feed, err := h.Store.Feed(time.Date(y, m, d, 0, 0, 0, 0, now.Location()))
	if err != nil {
		b.Problems = append(b.Problems, "activity feed: "+err.Error())
	} else if feed != nil {
		b.Filed = feed
	}

	flags, err := h.flags(b.Load, now)
	if err != nil {
		b.Problems = append(b.Problems, "flags: "+err.Error())
	}
	b.Flags = append(b.Flags, flags...)
	return b, nil
}

// lateDays returns the late evenings of the last two weeks, refreshed at
// most every five minutes because it reads every recent transcript.
func (h *Harness) lateDays(now time.Time) (map[string]bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.late != nil && now.Sub(h.lateAt) < 5*time.Minute {
		return h.late, h.lateErr
	}
	late, err := h.Runner.LateDays(now.AddDate(0, 0, -lateWindow), h.Rules.LateHour, now.Location())
	if late == nil {
		late = map[string]bool{}
	}
	h.late, h.lateErr, h.lateAt = late, err, now
	return late, err
}

// lateRun returns the first day and the length of the run of consecutive
// late evenings that ends today or yesterday.
func lateRun(late map[string]bool, now time.Time) (string, int) {
	day := now
	if !late[day.Format("2006-01-02")] {
		day = day.AddDate(0, 0, -1)
	}
	n, first := 0, ""
	for late[day.Format("2006-01-02")] {
		n++
		first = day.Format("2006-01-02")
		day = day.AddDate(0, 0, -1)
	}
	return first, n
}

func (h *Harness) flags(load int, now time.Time) ([]Flag, error) {
	state, err := h.Store.Flags()
	if err != nil {
		return nil, err
	}
	var flags []Flag
	if load < h.Rules.LoadLimit && state.LoadDismissed {
		// The load dropped below the limit: the flag may be raised again.
		state.LoadDismissed = false
		if err := h.Store.SaveFlags(state); err != nil {
			return nil, err
		}
		if _, err := h.Store.Commit("load back under the limit"); err != nil {
			return nil, err
		}
	}
	if load >= h.Rules.LoadLimit && !state.LoadDismissed {
		flags = append(flags, Flag{ID: "load", Text: fmt.Sprintf("Load is %d of %d. Too many heavy items at once is what leads to late evenings.", load, h.Rules.LoadLimit)})
	}
	late, err := h.lateDays(now)
	if err != nil {
		return flags, err
	}
	if first, n := lateRun(late, now); n >= h.Rules.LateRun && state.EveningRunDismissed != first {
		flags = append(flags, Flag{ID: "evenings", Text: fmt.Sprintf("%d evenings in a row past %d:00, since %s.", n, h.Rules.LateHour, first)})
	}
	return flags, nil
}

// DismissFlag records that the user has seen a flag.
func (h *Harness) DismissFlag(id string) error {
	now := h.Now()
	state, err := h.Store.Flags()
	if err != nil {
		return err
	}
	switch id {
	case "load":
		state.LoadDismissed = true
	case "evenings":
		late, err := h.lateDays(now)
		if err != nil {
			return err
		}
		first, n := lateRun(late, now)
		if n < h.Rules.LateRun {
			return errors.New("there is no run of late evenings to dismiss")
		}
		state.EveningRunDismissed = first
	default:
		return fmt.Errorf("unknown flag %q", id)
	}
	if err := h.Store.SaveFlags(state); err != nil {
		return err
	}
	_, err = h.Store.Commit("flag dismissed: " + id)
	return err
}

func (h *Harness) stamp() string { return h.Now().Format(time.RFC3339) }

func (h *Harness) record(it store.Item, typ, text, reason string) error {
	return h.Store.AppendEvent(store.Event{Time: h.stamp(), Item: it.ID, Type: typ, Text: text, Reason: reason})
}

func (h *Harness) prioritise(it store.Item, action, reason string, before, after int) error {
	return h.Store.AppendPriority(store.Priority{Time: h.stamp(), Item: it.ID, Action: action, Reason: reason, LoadBefore: before, LoadAfter: after})
}

func (h *Harness) currentLoad() int {
	items, _ := h.Store.Items()
	return h.Rules.TotalLoad(items)
}

var slugUnsafe = regexp.MustCompile(`[^a-z0-9.]+`)

// Slug turns free text into an item id.
func Slug(text string) string {
	s := strings.Trim(slugUnsafe.ReplaceAllString(strings.ToLower(text), "-"), "-.")
	if len(s) > 80 {
		s = strings.Trim(s[:80], "-.")
	}
	return s
}

// NewItem is what is needed to create an item.
type NewItem struct {
	Title       string `json:"title"`
	Kind        string `json:"kind"`
	State       string `json:"state"`
	Weight      string `json:"weight"`
	Value       string `json:"value"`
	DueDate     string `json:"dueDate"`
	DueHardness string `json:"dueHardness"`
	System      string `json:"system"`
	Repo        string `json:"repo"`
	Task        string `json:"task"`
	WaitingOn   string `json:"waitingOn"`
	// Instruction, when given, starts the item's worker.
	Instruction string `json:"instruction"`
	Reason      string `json:"reason"`
	Draft       bool   `json:"draft"`
}

// Create adds an item and, when an instruction is given, starts its worker.
func (h *Harness) Create(ctx context.Context, n NewItem) (store.Item, error) {
	now := h.stamp()
	it := store.Item{Title: strings.TrimSpace(n.Title), Kind: n.Kind, State: n.State, Weight: n.Weight, Value: n.Value,
		System: n.System, Repo: strings.Trim(n.Repo, "/"), Task: n.Task, Draft: n.Draft, Created: now, Updated: now}
	if it.Kind == "" {
		return it, errors.New("kind is required: item or system")
	}
	if it.State == "" {
		return it, errors.New("state is required: active, waiting or parked")
	}
	if it.State == store.StateClosed {
		return it, errors.New("an item cannot be created closed")
	}
	if it.Repo != "" {
		if !runner.ValidTask(it.Task) {
			return it, fmt.Errorf("invalid task %q: lowercase letters, digits and hyphens only", it.Task)
		}
		it.ID = Slug(runner.WorkerName(it.Repo, it.Task))
		if it.Title == "" {
			it.Title = runner.WorkerName(it.Repo, it.Task)
		}
	} else {
		it.ID = Slug(it.Title)
	}
	if n.DueDate != "" {
		it.Due = &store.Due{Date: n.DueDate, Hardness: n.DueHardness}
	}
	if it.State == store.StateWaiting {
		it.Waiting = &store.Waiting{On: strings.TrimSpace(n.WaitingOn), Since: h.Now().Format("2006-01-02")}
	}
	if err := it.Validate(h.Rules.Values); err != nil {
		return it, err
	}
	if h.Store.Exists(it.ID) {
		return it, fmt.Errorf("an item with id %q already exists", it.ID)
	}
	if it.System != "" {
		parent, err := h.Store.Item(it.System)
		if err != nil || parent.Kind != store.KindSystem {
			return it, fmt.Errorf("%q is not a system", it.System)
		}
	}
	if n.Instruction != "" && (it.Repo == "" || it.State != store.StateActive) {
		return it, errors.New("a worker is started only for an active item that has a repository and task")
	}
	before := h.currentLoad()
	after := before + h.Rules.Load(it)
	reason := strings.TrimSpace(n.Reason)
	if h.Rules.Load(it) > 0 && after >= h.Rules.LoadLimit && reason == "" {
		return it, ReasonRequired{fmt.Sprintf("Starting this brings the load to %d of %d. What is being traded off, and why?", after, h.Rules.LoadLimit)}
	}
	if n.Instruction != "" {
		s, err := h.Runner.Start(ctx, it.Repo, it.Task, n.Instruction)
		if err != nil {
			return it, err
		}
		h.forgetSessions()
		it.SessionID = s.SessionID
	}
	if err := h.Store.Save(it); err != nil {
		return it, err
	}
	if err := h.record(it, "created", it.State, reason); err != nil {
		return it, err
	}
	if h.Rules.Load(it) > 0 {
		if err := h.prioritise(it, "activated", reason, before, after); err != nil {
			return it, err
		}
	}
	_, err := h.Store.Commit("new item " + it.ID)
	return it, err
}

// Started is an item with the worker that was just started for it.
type Started struct {
	store.Item
	Worker *Worker `json:"worker"`
}

// StartWorker starts the worker of an existing item. Starting a worker says
// the item is being worked on, so a parked or waiting item is activated
// first, under the rules of Activate. Nothing is changed when a reason is
// required or the worker does not come up.
func (h *Harness) StartWorker(ctx context.Context, id, instruction, reason string) (Started, error) {
	it, err := h.Store.Item(id)
	if err != nil {
		return Started{Item: it}, err
	}
	if it.Repo == "" {
		return Started{Item: it}, errors.New("this item has no repository and task, so it has no worker")
	}
	if it.State == store.StateClosed {
		return Started{Item: it}, errors.New("item is closed")
	}
	activate := it.State != store.StateActive
	reason = strings.TrimSpace(reason)
	before := h.currentLoad()
	after := before
	if activate {
		it.State, it.Waiting = store.StateActive, nil
		after = before + h.Rules.Load(it)
		if h.Rules.Load(it) > 0 && after >= h.Rules.LoadLimit && reason == "" {
			return Started{Item: it}, ReasonRequired{fmt.Sprintf("Activating this brings the load to %d of %d. What is being traded off, and why?", after, h.Rules.LoadLimit)}
		}
	}
	s, err := h.Runner.Start(ctx, it.Repo, it.Task, instruction)
	if err != nil {
		return Started{Item: it}, err
	}
	h.forgetSessions()
	if s.Ended() {
		return Started{Item: it}, fmt.Errorf("worker %s (%s) was started but is not running: state %q", s.Name, s.ID, s.State)
	}
	it.SessionID, it.Updated = s.SessionID, h.stamp()
	started := Started{Item: it, Worker: toWorker(s)}
	if err := h.Store.Save(it); err != nil {
		return started, err
	}
	if activate {
		if err := h.record(it, "activated", "", reason); err != nil {
			return started, err
		}
		if err := h.prioritise(it, "activated", reason, before, after); err != nil {
			return started, err
		}
	}
	if err := h.record(it, "worker-started", "", ""); err != nil {
		return started, err
	}
	_, err = h.Store.Commit("worker started for " + it.ID)
	return started, err
}

// Send relays an instruction to the running worker of an item.
func (h *Harness) Send(ctx context.Context, id, instruction string) (store.Item, error) {
	it, err := h.Store.Item(id)
	if err != nil {
		return it, err
	}
	if it.Repo == "" {
		return it, errors.New("this item has no repository and task, so it has no worker")
	}
	h.forgetSessions()
	sessions, err := h.Sessions(ctx)
	if err != nil {
		return it, err
	}
	s, ok := sessionFor(it, sessions)
	if !ok {
		return it, errors.New("this item has no worker; start one")
	}
	if err := h.Runner.Send(ctx, s.ID, instruction); err != nil {
		return it, err
	}
	h.forgetSessions()
	if err := h.record(it, "instruction-sent", strings.TrimSpace(instruction), ""); err != nil {
		return it, err
	}
	_, err = h.Store.Commit("instruction sent to " + it.ID)
	return it, err
}

// Sent records an instruction that reached an item's worker by another
// route, a message from the coordinator's own session, so that the item's
// log holds it like one relayed by Send.
func (h *Harness) Sent(ctx context.Context, id, text string) (store.Item, error) {
	it, err := h.Store.Item(id)
	if err != nil {
		return it, err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return it, errors.New("the text that was sent is required")
	}
	h.forgetSessions()
	sessions, err := h.Sessions(ctx)
	if err != nil {
		return it, err
	}
	if s, ok := sessionFor(it, sessions); !ok || s.Ended() {
		return it, errors.New("this item has no running worker, so nothing can have been sent to it")
	}
	if err := h.record(it, "instruction-sent", text, ""); err != nil {
		return it, err
	}
	_, err = h.Store.Commit("instruction sent to " + it.ID)
	return it, err
}

// ownState refuses a change of state for a system that has members: its
// state is derived from theirs.
func (h *Harness) ownState(it store.Item) error {
	if it.Kind != store.KindSystem {
		return nil
	}
	items, _ := h.Store.Items()
	for _, other := range items {
		if other.System == it.ID && other.State != store.StateClosed {
			return errors.New("a system with members takes its state from them; change the members")
		}
	}
	return nil
}

// Activate moves a parked or waiting item to active.
func (h *Harness) Activate(ctx context.Context, id, reason string) (store.Item, error) {
	it, err := h.Store.Item(id)
	if err != nil {
		return it, err
	}
	if err := h.ownState(it); err != nil {
		return it, err
	}
	if it.State != store.StateParked && it.State != store.StateWaiting {
		return it, fmt.Errorf("item is %s; only a parked or waiting item is activated", it.State)
	}
	reason = strings.TrimSpace(reason)
	before := h.currentLoad()
	it.State, it.Waiting, it.Updated = store.StateActive, nil, h.stamp()
	after := before + h.Rules.Load(it)
	if h.Rules.Load(it) > 0 && after >= h.Rules.LoadLimit && reason == "" {
		return it, ReasonRequired{fmt.Sprintf("Activating this brings the load to %d of %d. What is being traded off, and why?", after, h.Rules.LoadLimit)}
	}
	if err := h.Store.Save(it); err != nil {
		return it, err
	}
	if err := h.record(it, "activated", "", reason); err != nil {
		return it, err
	}
	if err := h.prioritise(it, "activated", reason, before, after); err != nil {
		return it, err
	}
	_, err = h.Store.Commit("activate " + it.ID)
	return it, err
}

// handoff stops an item's worker and keeps its last reply as the item's
// handoff note.
func (h *Harness) handoff(ctx context.Context, it store.Item) error {
	sessions, err := h.Sessions(ctx)
	if err != nil {
		return err
	}
	s, ok := sessionFor(it, sessions)
	if !ok {
		return nil
	}
	if act, err := h.Runner.Activity(s.SessionID); err != nil {
		slog.Error("read worker's last reply", "item", it.ID, "error", err)
	} else if act.LastReply != "" {
		note := fmt.Sprintf("Worker's last reply when it was set aside on %s:\n\n%s", h.Now().Format("2006-01-02 15:04"), act.LastReply)
		if err := h.Store.WriteNote(it.ID, note); err != nil {
			return err
		}
	}
	if !s.Ended() && s.Kind == "background" {
		if err := h.Runner.Stop(ctx, s.ID); err != nil {
			return err
		}
		h.forgetSessions()
	}
	return nil
}

// Park sets an active item aside, stopping its worker.
func (h *Harness) Park(ctx context.Context, id, reason string) (store.Item, error) {
	it, err := h.Store.Item(id)
	if err != nil {
		return it, err
	}
	if err := h.ownState(it); err != nil {
		return it, err
	}
	if it.State != store.StateActive {
		return it, fmt.Errorf("item is %s; only an active item is parked", it.State)
	}
	reason = strings.TrimSpace(reason)
	if it.Due != nil && it.Due.Hardness == "hard" && reason == "" {
		return it, ReasonRequired{fmt.Sprintf("This item has a hard deadline on %s. Why is it being parked?", it.Due.Date)}
	}
	if err := h.handoff(ctx, it); err != nil {
		return it, err
	}
	before := h.currentLoad()
	it.State, it.Updated = store.StateParked, h.stamp()
	if err := h.Store.Save(it); err != nil {
		return it, err
	}
	if err := h.record(it, "parked", "", reason); err != nil {
		return it, err
	}
	if err := h.prioritise(it, "parked", reason, before, before-h.Rules.Load(store.Item{Kind: it.Kind, State: store.StateActive, Weight: it.Weight})); err != nil {
		return it, err
	}
	_, err = h.Store.Commit("park " + it.ID)
	return it, err
}

// Wait marks an item as waiting on someone else.
func (h *Harness) Wait(ctx context.Context, id, on string) (store.Item, error) {
	it, err := h.Store.Item(id)
	if err != nil {
		return it, err
	}
	if it.State == store.StateClosed {
		return it, errors.New("item is closed")
	}
	if err := h.ownState(it); err != nil {
		return it, err
	}
	if it.State == store.StateActive {
		if err := h.handoff(ctx, it); err != nil {
			return it, err
		}
	}
	it.State, it.Updated = store.StateWaiting, h.stamp()
	it.Waiting = &store.Waiting{On: strings.TrimSpace(on), Since: h.Now().Format("2006-01-02")}
	if err := h.Store.Save(it); err != nil {
		return it, err
	}
	if err := h.record(it, "waiting", "on "+it.Waiting.On, ""); err != nil {
		return it, err
	}
	_, err = h.Store.Commit("waiting " + it.ID)
	return it, err
}

// Close ends an item with its outcome and takes its session off the list.
func (h *Harness) Close(ctx context.Context, id, outcome string) (store.Item, error) {
	it, err := h.Store.Item(id)
	if err != nil {
		return it, err
	}
	if it.State == store.StateClosed {
		return it, errors.New("item is already closed")
	}
	outcome = strings.TrimSpace(outcome)
	if outcome == "" {
		return it, errors.New("an outcome is required to close an item")
	}
	if err := h.handoff(ctx, it); err != nil {
		return it, err
	}
	sessions, err := h.Sessions(ctx)
	if err != nil {
		return it, err
	}
	if s, ok := sessionFor(it, sessions); ok && s.Kind == "background" {
		if err := h.Runner.Remove(ctx, s.ID); err != nil {
			return it, err
		}
		h.forgetSessions()
	}
	it.State, it.Waiting, it.Updated = store.StateClosed, nil, h.stamp()
	if err := h.Store.Save(it); err != nil {
		return it, err
	}
	if err := h.record(it, "closed", outcome, ""); err != nil {
		return it, err
	}
	_, err = h.Store.Commit("close " + it.ID)
	return it, err
}

// Note adds a line to an item's log.
func (h *Harness) Note(id, text string) (store.Item, error) {
	it, err := h.Store.Item(id)
	if err != nil {
		return it, err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return it, errors.New("a note needs text")
	}
	if err := h.record(it, "note", text, ""); err != nil {
		return it, err
	}
	_, err = h.Store.Commit("note on " + it.ID)
	return it, err
}

// Changes are the fields an edit sets. A nil field is left as it is.
type Changes struct {
	Title       *string `json:"title"`
	Weight      *string `json:"weight"`
	Value       *string `json:"value"`
	DueDate     *string `json:"dueDate"`
	DueHardness *string `json:"dueHardness"`
	// ClearDue removes the due date.
	ClearDue bool `json:"clearDue"`
	// PlanEarliest (YYYY-MM) and PlanLength place the item in the plan.
	PlanEarliest *string `json:"planEarliest"`
	PlanLength   *string `json:"planLength"`
	// ClearPlan takes the item out of the plan.
	ClearPlan bool `json:"clearPlan"`
	// Confirmed removes the draft mark.
	Confirmed bool   `json:"confirmed"`
	Reason    string `json:"reason"`
}

func planText(p *store.Plan) string {
	if p == nil {
		return "none"
	}
	return "from " + p.Earliest + ", " + p.Length
}

func dueText(d *store.Due) string {
	if d == nil {
		return "none"
	}
	return d.Date + " " + d.Hardness
}

// Edit changes an item's title, weight, value, due date or draft mark. The
// id stays as it is.
func (h *Harness) Edit(id string, c Changes) (store.Item, error) {
	it, err := h.Store.Item(id)
	if err != nil {
		return it, err
	}
	if it.State == store.StateClosed {
		return it, errors.New("item is closed; a closed item is not edited")
	}
	old := it
	var changed []string
	set := func(name string, field *string, to *string) {
		if to == nil {
			return
		}
		if v := strings.TrimSpace(*to); v != *field {
			changed = append(changed, fmt.Sprintf("%s: %q -> %q", name, *field, v))
			*field = v
		}
	}
	set("title", &it.Title, c.Title)
	set("weight", &it.Weight, c.Weight)
	set("value", &it.Value, c.Value)
	switch {
	case c.ClearDue && (c.DueDate != nil || c.DueHardness != nil):
		return it, errors.New("a due date is either cleared or set, not both")
	case c.ClearDue:
		if it.Due == nil {
			return it, errors.New("item has no due date to clear")
		}
		it.Due = nil
	case c.DueDate != nil || c.DueHardness != nil:
		due := store.Due{}
		if it.Due != nil {
			due = *it.Due
		} else if c.DueDate == nil {
			return it, errors.New("item has no due date; a hardness needs a date")
		}
		if c.DueDate != nil {
			due.Date = *c.DueDate
		}
		if c.DueHardness != nil {
			due.Hardness = *c.DueHardness
		}
		it.Due = &due
	}
	if was, is := dueText(old.Due), dueText(it.Due); was != is {
		changed = append(changed, "due: "+was+" -> "+is)
	}
	switch {
	case c.ClearPlan && (c.PlanEarliest != nil || c.PlanLength != nil):
		return it, errors.New("a plan is either cleared or set, not both")
	case c.ClearPlan:
		if it.Plan == nil {
			return it, errors.New("item has no plan to clear")
		}
		it.Plan = nil
	case c.PlanEarliest != nil || c.PlanLength != nil:
		plan := store.Plan{}
		if it.Plan != nil {
			plan = *it.Plan
		} else if c.PlanEarliest == nil || c.PlanLength == nil {
			return it, errors.New("item has no plan; a plan needs both an earliest start and a length")
		}
		if c.PlanEarliest != nil {
			plan.Earliest = *c.PlanEarliest
		}
		if c.PlanLength != nil {
			plan.Length = *c.PlanLength
		}
		it.Plan = &plan
	}
	if was, is := planText(old.Plan), planText(it.Plan); was != is {
		changed = append(changed, "plan: "+was+" -> "+is)
	}
	if c.Confirmed {
		if !it.Draft {
			return it, errors.New("item is not a draft")
		}
		it.Draft = false
		changed = append(changed, "draft confirmed")
	}
	if len(changed) == 0 {
		return it, errors.New("nothing changes: the item already has these values")
	}
	it.Updated = h.stamp()
	if err := it.Validate(h.Rules.Values); err != nil {
		return it, err
	}
	reason := strings.TrimSpace(c.Reason)
	before := h.currentLoad()
	after := before - h.Rules.Load(old) + h.Rules.Load(it)
	if after > before && after >= h.Rules.LoadLimit && reason == "" {
		return it, ReasonRequired{fmt.Sprintf("This change brings the load to %d of %d. What is being traded off, and why?", after, h.Rules.LoadLimit)}
	}
	if err := h.Store.Save(it); err != nil {
		return it, err
	}
	if err := h.record(it, "edited", strings.Join(changed, "; "), reason); err != nil {
		return it, err
	}
	if after != before {
		if err := h.prioritise(it, "reweighted", reason, before, after); err != nil {
			return it, err
		}
	}
	_, err = h.Store.Commit("edit " + it.ID)
	return it, err
}

// Adopt turns an untracked session into an item.
func (h *Harness) Adopt(ctx context.Context, sessionID string, n NewItem) (store.Item, error) {
	sessions, err := h.Sessions(ctx)
	if err != nil {
		return store.Item{}, err
	}
	var s runner.Session
	found := false
	for _, x := range sessions {
		if x.SessionID == sessionID {
			s, found = x, true
		}
	}
	if !found {
		return store.Item{}, fmt.Errorf("no session %q", sessionID)
	}
	items, _ := h.Store.Items()
	for _, it := range items {
		if it.SessionID == sessionID {
			return it, fmt.Errorf("session already belongs to item %q", it.ID)
		}
	}
	now := h.stamp()
	title := strings.TrimSpace(n.Title)
	if title == "" {
		title = s.Name
	}
	it := store.Item{ID: Slug(title), Title: title, Kind: store.KindItem, State: store.StateActive, Weight: n.Weight,
		Value: n.Value, SessionID: sessionID, Created: now, Updated: now}
	if repo := h.Runner.RepoOf(s.Cwd); repo != "" && runner.ValidTask(n.Task) {
		it.Repo, it.Task = repo, n.Task
		it.ID = Slug(runner.WorkerName(repo, n.Task))
	}
	if err := it.Validate(h.Rules.Values); err != nil {
		return it, err
	}
	if h.Store.Exists(it.ID) {
		return it, fmt.Errorf("an item with id %q already exists", it.ID)
	}
	before := h.currentLoad()
	after := before + h.Rules.Load(it)
	reason := strings.TrimSpace(n.Reason)
	if after >= h.Rules.LoadLimit && reason == "" {
		return it, ReasonRequired{fmt.Sprintf("Adopting this brings the load to %d of %d. What is being traded off, and why?", after, h.Rules.LoadLimit)}
	}
	if err := h.Store.Save(it); err != nil {
		return it, err
	}
	if err := h.record(it, "adopted", s.Name, reason); err != nil {
		return it, err
	}
	if err := h.prioritise(it, "activated", reason, before, after); err != nil {
		return it, err
	}
	_, err = h.Store.Commit("adopt session as " + it.ID)
	return it, err
}

// StopWorker stops a background session without changing any item.
func (h *Harness) StopWorker(ctx context.Context, shortID string) error {
	if err := h.Runner.Stop(ctx, shortID); err != nil {
		return err
	}
	h.forgetSessions()
	return nil
}

// Detail is one item with its narrative.
type Detail struct {
	Row       Row           `json:"item"`
	Note      string        `json:"note"`
	LastReply string        `json:"lastReply"`
	Log       []store.Event `json:"log"`
	// StateSince is when the item entered its current state, empty when the
	// log holds no such event.
	StateSince string `json:"stateSince"`
	// Notes are the newest notes, newest first. They are the item's summary.
	Notes []store.Event `json:"notes"`
}

// latestNotes is how many notes the detail carries in full.
const latestNotes = 3

var stateEvents = map[string]bool{"created": true, "adopted": true, "activated": true, "parked": true, "waiting": true}

func (h *Harness) Detail(ctx context.Context, id string) (Detail, error) {
	board, err := h.Board(ctx)
	if err != nil {
		return Detail{}, err
	}
	for _, row := range board.Items {
		if row.ID != id {
			continue
		}
		d := Detail{Row: row, Log: []store.Event{}, Notes: []store.Event{}}
		if d.Note, err = h.Store.Note(id); err != nil {
			return d, err
		}
		events, err := h.Store.Events(id)
		if err != nil {
			return d, err
		}
		for i := len(events) - 1; i >= 0; i-- {
			if events[i].Type == "note" && len(d.Notes) < latestNotes {
				d.Notes = append(d.Notes, events[i])
			}
			if stateEvents[events[i].Type] && d.StateSince == "" && !row.DerivedState {
				d.StateSince = events[i].Time
			}
		}
		if len(events) > 20 {
			events = events[len(events)-20:]
		}
		if events != nil {
			d.Log = events
		}
		if row.Worker != nil {
			if act, err := h.Runner.Activity(row.Worker.SessionID); err == nil {
				d.LastReply = act.LastReply
			}
		}
		return d, nil
	}
	return Detail{}, fmt.Errorf("no open item %q", id)
}

// EnsureCoordinator starts the coordinator session when none exists. The
// session is given the text of the context file again after each clearing
// or compaction of its conversation.
func (h *Harness) EnsureCoordinator(ctx context.Context, instruction, contextFile string) error {
	sessions, err := h.Sessions(ctx)
	if err != nil {
		return err
	}
	for _, s := range sessions {
		if s.Name == h.CoordinatorName() && s.Kind == "background" {
			return nil
		}
	}
	_, err = h.Runner.StartWithContext(ctx, h.CoordinatorRepo, coordinatorTask, instruction, contextFile)
	h.forgetSessions()
	return err
}
