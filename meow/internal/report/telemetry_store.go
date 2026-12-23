package report

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"walkie/internal/buildinfo"
	"walkie/internal/statedir"
)

// TelemetryNames are the only names that leave this machine. Anything else is sent as other.
// They must match TELEMETRY_NAMES in walkie/collector/worker.js; a test checks that where
// the collector folder exists. The public repo does not have it.
var TelemetryNames = map[string][]string{
	"os":       {"darwin", "linux"},
	"arch":     {"arm64", "amd64"},
	"sessions": {"claude", "codex", "omp", "pi", "opencode", "agent"},
	"commands": {"daemon", "serve", "status", "start", "resume", "attach", "pane-state", "workspace", "ls", "stop", "prune",
		"close", "feedback", "onboarding", "send", "say", "agent", "peer", "settle", "notification", "review", "shell",
		"server", "setup", "link", "alert", "sleep", "login", "group-create", "migrate", "install", "update", "integrations",
		"recover", "transcribe", "reroute", "replies", "watch", "exit", "ask-guard", "permission-guard",
		"watch-guard", "skill-seen", "resume-hint", "new-session", "channel-hint", "watch-target", "harness-event", "telemetry", "doctor", "board", "up"},
	"errors": {"send_not_sent", "group_create_refused", "watch_failed"},
	// The hour and day names say how many creates came before a rate-limit answer. Those
	// counts are what later sets the create budget.
	"groups": {"create", "park", "reuse", "create_429",
		"create_429_hour_0", "create_429_hour_1", "create_429_hour_2", "create_429_hour_3plus",
		"create_429_day_0_2", "create_429_day_3_5", "create_429_day_6_8", "create_429_day_9plus"},
}

// telemetryMaxCount stops a loop from growing a counter without end.
const telemetryMaxCount = 100000

// telemetryKeepDays is how many finished days wait for sending before the oldest is dropped.
const telemetryKeepDays = 7

type telemetryCounts struct {
	Sessions map[string]int `json:"sessions"`
	Commands map[string]int `json:"commands"`
	Errors   map[string]int `json:"errors"`
	Groups   map[string]int `json:"groups"`
}

// TelemetryReport is the exact request body the collector takes for one day.
type TelemetryReport struct {
	Kind      string         `json:"kind"`
	InstallID string         `json:"install_id"`
	Day       string         `json:"day"`
	Version   string         `json:"walkie_version"`
	OS        string         `json:"os"`
	Arch      string         `json:"arch"`
	Sessions  map[string]int `json:"sessions"`
	Commands  map[string]int `json:"commands"`
	Errors    map[string]int `json:"errors"`
	Groups    map[string]int `json:"groups"`
}

type telemetrySetting struct {
	InstallID string `json:"install_id"`
	Off       bool   `json:"off"`
	Noticed   bool   `json:"noticed"`
}

type TelemetryStore struct {
	root, Endpoint string
	Getenv         func(string) string
	Now            func() time.Time
	Goos, Goarch   string
}

func NewTelemetryStore(state string) *TelemetryStore {
	return &TelemetryStore{root: filepath.Join(state, "telemetry"), Endpoint: buildinfo.TelemetryEndpoint, Getenv: os.Getenv, Now: time.Now, Goos: runtime.GOOS, Goarch: runtime.GOARCH}
}

// envOff says whether this process's environment turns telemetry off, whatever the setting.
func (s *TelemetryStore) envOff() bool {
	dnt := strings.TrimSpace(s.Getenv("DO_NOT_TRACK"))
	switch strings.ToLower(strings.TrimSpace(s.Getenv("WALKIE_TELEMETRY"))) {
	case "0", "false", "off", "no":
		return true
	}
	return dnt != "" && dnt != "0"
}

// Mode says whether telemetry runs here and why, for status and for every count.
func (s *TelemetryStore) Mode() (on bool, source string) {
	if s.Endpoint == "" {
		return false, "no endpoint in this build"
	}
	if s.envOff() {
		return false, "environment"
	}
	var set telemetrySetting
	FeedbackRead(filepath.Join(s.root, "state.json"), &set)
	if set.Off {
		return false, "setting"
	}
	return true, "setting"
}

// withLock runs fn under the telemetry lock. A busy lock skips the work: losing one count is
// fine, and telemetry must never slow a command down.
func (s *TelemetryStore) withLock(fn func(set *telemetrySetting) error) error {
	for _, p := range []string{s.root, filepath.Join(s.root, "days")} {
		if err := os.MkdirAll(p, 0700); err != nil {
			return err
		}
		os.Chmod(p, 0700)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	unlock, err := statedir.LockPathCtx(ctx, filepath.Join(s.root, "state.lock"), "telemetry")
	if err != nil {
		return err
	}
	defer unlock()
	path := filepath.Join(s.root, "state.json")
	var set telemetrySetting
	FeedbackRead(path, &set)
	before := set
	if err := fn(&set); err != nil {
		return err
	}
	if set == before {
		return nil
	}
	return feedbackWrite(path, set)
}

func TelemetryName(kind, name string) string {
	for _, known := range TelemetryNames[kind] {
		if name == known {
			return name
		}
	}
	return "other"
}

func (s *TelemetryStore) dayPath(day string) string {
	return filepath.Join(s.root, "days", day+".json")
}

// readDay loads one day. A file that does not parse is deleted, so broken data is never sent.
func (s *TelemetryStore) readDay(day string) (telemetryCounts, bool) {
	c := telemetryCounts{Sessions: map[string]int{}, Commands: map[string]int{}, Errors: map[string]int{}, Groups: map[string]int{}}
	err := FeedbackRead(s.dayPath(day), &c)
	if err != nil && !os.IsNotExist(err) {
		os.Remove(s.dayPath(day))
		return telemetryCounts{Sessions: map[string]int{}, Commands: map[string]int{}, Errors: map[string]int{}, Groups: map[string]int{}}, false
	}
	for _, m := range []*map[string]int{&c.Sessions, &c.Commands, &c.Errors, &c.Groups} {
		if *m == nil {
			*m = map[string]int{}
		}
	}
	return c, err == nil
}

// Count adds one use of name to today's counters. It never fails loudly: the error is only
// there for a caller that wants to log it.
func (s *TelemetryStore) Count(kind, name string) error {
	if on, _ := s.Mode(); !on {
		return nil
	}
	return s.withLock(func(set *telemetrySetting) error {
		if set.Off {
			return nil
		}
		if set.InstallID == "" {
			id, err := FeedbackRandomID()
			if err != nil {
				return err
			}
			set.InstallID = id
		}
		day := s.Now().Format("2006-01-02")
		c, _ := s.readDay(day)
		m := map[string]map[string]int{"sessions": c.Sessions, "commands": c.Commands, "errors": c.Errors, "groups": c.Groups}[kind]
		if m == nil {
			return nil
		}
		key := TelemetryName(kind, name)
		m[key] = min(m[key]+1, telemetryMaxCount)
		if err := feedbackWrite(s.dayPath(day), c); err != nil {
			return err
		}
		s.dropOldDays()
		return nil
	})
}

// finishedDays lists the stored days before today, oldest first.
func (s *TelemetryStore) finishedDays() []string {
	today := s.Now().Format("2006-01-02")
	entries, _ := os.ReadDir(filepath.Join(s.root, "days"))
	var days []string
	for _, e := range entries {
		day, ok := strings.CutSuffix(e.Name(), ".json")
		if _, err := time.Parse("2006-01-02", day); ok && err == nil && day < today {
			days = append(days, day)
		}
	}
	sort.Strings(days)
	return days
}

func (s *TelemetryStore) dropOldDays() {
	days := s.finishedDays()
	for len(days) > telemetryKeepDays {
		os.Remove(s.dayPath(days[0]))
		days = days[1:]
	}
}

func (s *TelemetryStore) report(id, day string, c telemetryCounts) TelemetryReport {
	return TelemetryReport{Kind: "telemetry", InstallID: id, Day: day, Version: buildinfo.Version, OS: TelemetryName("os", s.Goos), Arch: TelemetryName("arch", s.Goarch),
		Sessions: c.Sessions, Commands: c.Commands, Errors: c.Errors, Groups: c.Groups}
}

// Pending lists the finished days that still wait for a receipt, oldest first.
func (s *TelemetryStore) Pending() ([]TelemetryReport, error) {
	if on, _ := s.Mode(); !on {
		return nil, nil
	}
	var out []TelemetryReport
	err := s.withLock(func(set *telemetrySetting) error {
		s.dropOldDays()
		for _, day := range s.finishedDays() {
			if c, ok := s.readDay(day); ok && set.InstallID != "" {
				out = append(out, s.report(set.InstallID, day, c))
			}
		}
		return nil
	})
	return out, err
}

// Today shows what has been counted so far today, for status. It is not sent until tomorrow.
func (s *TelemetryStore) Today() (TelemetryReport, bool) {
	var set telemetrySetting
	FeedbackRead(filepath.Join(s.root, "state.json"), &set)
	day := s.Now().Format("2006-01-02")
	c, ok := s.readDay(day)
	return s.report(set.InstallID, day, c), ok && set.InstallID != ""
}

func (s *TelemetryStore) MarkSent(day string) error {
	err := os.Remove(s.dayPath(day))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// SetEnabled turns telemetry on or off. Off forgets the install ID and every unsent day, so
// rows from before and after can never be linked. The notice record stays.
func (s *TelemetryStore) SetEnabled(on bool) error {
	if s.Endpoint == "" {
		return errors.New("telemetry is not part of this build")
	}
	return s.withLock(func(set *telemetrySetting) error {
		set.Off = !on
		if on {
			return nil
		}
		set.InstallID = ""
		entries, _ := os.ReadDir(filepath.Join(s.root, "days"))
		for _, e := range entries {
			os.Remove(filepath.Join(s.root, "days", e.Name()))
		}
		return nil
	})
}

// NoticeDue is true once per machine, the first time telemetry runs, and records that it was.
func (s *TelemetryStore) NoticeDue() bool {
	if on, _ := s.Mode(); !on {
		return false
	}
	due := false
	s.withLock(func(set *telemetrySetting) error {
		due = !set.Noticed
		set.Noticed = true
		return nil
	})
	return due
}

// telemetryOutcome says what to do with one day after a send.
type telemetryOutcome int

const (
	telemetryKeep telemetryOutcome = iota // try again at the next check
	TelemetryDone                         // the collector saved it, or will never take it
)
