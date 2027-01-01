package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"time"

	"github.com/endymuhardin/khodam/internal/store"
)

// Rules are the figures the harness judges by. They are read from the file
// given with -rules; every one is required.
type Rules struct {
	// LoadLimit is the weighted load at which the load flag is raised and
	// a reason is asked for. LoadHigh is where the page turns amber.
	LoadLimit int
	LoadHigh  int
	// HeavyLoad and LightLoad are what an active item of that weight adds
	// to the load.
	HeavyLoad int
	LightLoad int
	// LateHour is the hour from which input makes an evening late, and
	// LateRun the number of consecutive late evenings that raises a flag.
	LateHour int
	LateRun  int
	// FadeAfter holds the three idle times after which a worker's row is
	// shown fainter, shortest first.
	FadeAfter [3]time.Duration
	// Values an item can serve, in the order shown to the user.
	Values []string
}

// lateWindow is how many days back late evenings are looked for.
const lateWindow = 14

var valuePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// ReadRules reads and checks a rules file. A missing or unknown field is an
// error that names it.
func ReadRules(path string) (Rules, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Rules{}, err
	}
	var file struct {
		LoadLimit *int `json:"loadLimit"`
		LoadHigh  *int `json:"loadHigh"`
		Weights   *struct {
			Heavy *int `json:"heavy"`
			Light *int `json:"light"`
		} `json:"weights"`
		LateHour  *int     `json:"lateHour"`
		LateRun   *int     `json:"lateRun"`
		FadeAfter []string `json:"fadeAfter"`
		Values    []string `json:"values"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		return Rules{}, fmt.Errorf("%s: %w", path, err)
	}
	fail := func(format string, args ...any) (Rules, error) {
		return Rules{}, fmt.Errorf("%s: %s", path, fmt.Sprintf(format, args...))
	}
	switch {
	case file.LoadLimit == nil:
		return fail("loadLimit is required")
	case file.LoadHigh == nil:
		return fail("loadHigh is required")
	case file.Weights == nil || file.Weights.Heavy == nil || file.Weights.Light == nil:
		return fail("weights.heavy and weights.light are required")
	case file.LateHour == nil:
		return fail("lateHour is required")
	case file.LateRun == nil:
		return fail("lateRun is required")
	case file.FadeAfter == nil:
		return fail("fadeAfter is required")
	case file.Values == nil:
		return fail("values is required")
	}
	r := Rules{LoadLimit: *file.LoadLimit, LoadHigh: *file.LoadHigh, HeavyLoad: *file.Weights.Heavy, LightLoad: *file.Weights.Light,
		LateHour: *file.LateHour, LateRun: *file.LateRun, Values: file.Values}
	if r.LightLoad < 1 || r.HeavyLoad <= r.LightLoad {
		return fail("weights: light must be at least 1 and heavy more than light, got heavy %d, light %d", r.HeavyLoad, r.LightLoad)
	}
	if r.LoadLimit < r.HeavyLoad {
		return fail("loadLimit %d is less than one heavy item (%d)", r.LoadLimit, r.HeavyLoad)
	}
	if r.LoadHigh < 1 || r.LoadHigh >= r.LoadLimit {
		return fail("loadHigh %d must be at least 1 and below loadLimit %d", r.LoadHigh, r.LoadLimit)
	}
	if r.LateHour < 0 || r.LateHour > 23 {
		return fail("lateHour %d must be from 0 to 23", r.LateHour)
	}
	if r.LateRun < 1 || r.LateRun > lateWindow {
		return fail("lateRun %d must be from 1 to %d", r.LateRun, lateWindow)
	}
	if len(file.FadeAfter) != len(r.FadeAfter) {
		return fail("fadeAfter must hold %d durations, got %d", len(r.FadeAfter), len(file.FadeAfter))
	}
	for i, text := range file.FadeAfter {
		d, err := time.ParseDuration(text)
		if err != nil {
			return fail("fadeAfter: %v", err)
		}
		if d <= 0 || (i > 0 && d <= r.FadeAfter[i-1]) {
			return fail("fadeAfter must be longer than zero and rising, got %v", file.FadeAfter)
		}
		r.FadeAfter[i] = d
	}
	if len(r.Values) == 0 {
		return fail("values must name at least one value")
	}
	seen := map[string]bool{}
	for _, v := range r.Values {
		if !valuePattern.MatchString(v) {
			return fail("invalid value %q: lowercase letters and digits, parts joined by hyphens", v)
		}
		if seen[v] {
			return fail("value %q is listed twice", v)
		}
		seen[v] = true
	}
	return r, nil
}

// Load is what an item adds to the weighted load when it is active.
func (r Rules) Load(it store.Item) int {
	if it.Kind == store.KindSystem || it.State != store.StateActive {
		return 0
	}
	if it.Weight == store.WeightHeavy {
		return r.HeavyLoad
	}
	return r.LightLoad
}

// TotalLoad is the weighted load of the active items.
func (r Rules) TotalLoad(items []store.Item) int {
	total := 0
	for _, it := range items {
		total += r.Load(it)
	}
	return total
}

func (r Rules) fadeFor(idle time.Duration) int {
	fade := 0
	for i, after := range r.FadeAfter {
		if idle >= after {
			fade = i + 1
		}
	}
	return fade
}
