package report

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"walkie/internal/buildinfo"
)

const telemetryTestEndpoint = "https://telemetry.example.workers.dev/"

// telemetryClock lets a test move the day forward without waiting.
type telemetryClock struct{ at time.Time }

func (c *telemetryClock) now() time.Time { return c.at }

func newTestTelemetryStore(t *testing.T, dir string, env map[string]string, clock *telemetryClock) *TelemetryStore {
	t.Helper()
	s := NewTelemetryStore(dir)
	s.Endpoint = telemetryTestEndpoint
	s.Getenv = func(key string) string { return env[key] }
	s.Now = clock.now
	s.Goos, s.Goarch = "darwin", "arm64"
	return s
}

func telemetryTestDay(day int) *telemetryClock {
	return &telemetryClock{at: time.Date(2026, 11, day, 12, 0, 0, 0, time.Local)}
}

// telemetryFiles lists every file the store left behind, so a test can prove it stored nothing.
func telemetryFiles(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	filepath.Walk(filepath.Join(dir, "telemetry"), func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && filepath.Base(path) != "state.lock" {
			files = append(files, path)
		}
		return nil
	})
	return files
}

func TestTelemetryStoreOffPathsCountNothing(t *testing.T) {
	cases := map[string]struct {
		endpoint string
		env      map[string]string
		off      bool
	}{
		"no endpoint in this build": {endpoint: "", env: map[string]string{}},
		"setting off":               {endpoint: telemetryTestEndpoint, env: map[string]string{}, off: true},
		"DO_NOT_TRACK":              {endpoint: telemetryTestEndpoint, env: map[string]string{"DO_NOT_TRACK": "1"}},
		"WALKIE_TELEMETRY":          {endpoint: telemetryTestEndpoint, env: map[string]string{"WALKIE_TELEMETRY": "0"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := newTestTelemetryStore(t, dir, c.env, telemetryTestDay(9))
			s.Endpoint = c.endpoint
			if c.off {
				if err := s.SetEnabled(false); err != nil {
					t.Fatal(err)
				}
			}
			s.Count("commands", "send")
			s.Count("sessions", "claude")
			if s.NoticeDue() {
				t.Fatal("a notice was due while telemetry is off")
			}
			s.Now = telemetryTestDay(10).now
			if got, _ := s.Pending(); len(got) != 0 {
				t.Fatalf("pending = %v, want nothing", got)
			}
			for _, f := range telemetryFiles(t, dir) {
				if c.off && filepath.Base(f) == "state.json" {
					if data, _ := os.ReadFile(f); strings.Contains(string(data), "install_id\":\"") && !strings.Contains(string(data), "install_id\":\"\"") {
						t.Fatalf("off state still holds an install ID: %s", data)
					}
					continue
				}
				t.Fatalf("telemetry stored %s while off", f)
			}
		})
	}
}

func TestTelemetryStoreOffDeletesIDAndDaysButKeepsNotice(t *testing.T) {
	dir := t.TempDir()
	clock := telemetryTestDay(9)
	s := newTestTelemetryStore(t, dir, map[string]string{}, clock)
	if !s.NoticeDue() || s.NoticeDue() {
		t.Fatal("the notice must be due once, then never again")
	}
	s.Count("commands", "send")
	clock.at = clock.at.AddDate(0, 0, 1)
	first, _ := s.Pending()
	if len(first) != 1 || !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(first[0].InstallID) {
		t.Fatalf("pending = %+v, want one day with a 32-hex install ID", first)
	}
	if err := s.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Pending(); len(got) != 0 {
		t.Fatalf("off kept unsent days: %+v", got)
	}
	if err := s.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	if s.NoticeDue() {
		t.Fatal("turning telemetry on again showed the notice a second time")
	}
	s.Count("commands", "send")
	clock.at = clock.at.AddDate(0, 0, 1)
	second, _ := s.Pending()
	if len(second) != 1 || second[0].InstallID == first[0].InstallID || len(second[0].InstallID) != 32 {
		t.Fatalf("on again kept the old install ID: %+v then %+v", first, second)
	}
}

func TestTelemetryStoreUnknownNamesBecomeOther(t *testing.T) {
	dir := t.TempDir()
	clock := telemetryTestDay(9)
	s := newTestTelemetryStore(t, dir, map[string]string{}, clock)
	s.Goos, s.Goarch = "windows", "riscv64"
	s.Count("commands", "send")
	s.Count("commands", "bogus --flag secret")
	s.Count("sessions", "claude")
	s.Count("sessions", "Claude Code")
	s.Count("errors", "send_not_sent")
	s.Count("errors", "disk on fire")
	s.Count("groups", "park")
	s.Count("groups", "link_429")
	clock.at = clock.at.AddDate(0, 0, 1)
	got, _ := s.Pending()
	if len(got) != 1 {
		t.Fatalf("pending = %+v", got)
	}
	r := got[0]
	want := TelemetryReport{Kind: "telemetry", InstallID: r.InstallID, Day: "2026-11-09", Version: buildinfo.Version, OS: "other", Arch: "other",
		Sessions: map[string]int{"claude": 1, "other": 1},
		Commands: map[string]int{"send": 1, "other": 1},
		Errors:   map[string]int{"send_not_sent": 1, "other": 1},
		Groups:   map[string]int{"park": 1, "other": 1}}
	if !telemetryReportsEqual(r, want) {
		t.Fatalf("report = %+v, want %+v", r, want)
	}
}

func telemetryReportsEqual(a, b TelemetryReport) bool {
	same := func(x, y map[string]int) bool {
		if len(x) != len(y) {
			return false
		}
		for k, v := range x {
			if y[k] != v {
				return false
			}
		}
		return true
	}
	return a.Kind == b.Kind && a.InstallID == b.InstallID && a.Day == b.Day && a.Version == b.Version && a.OS == b.OS && a.Arch == b.Arch &&
		same(a.Sessions, b.Sessions) && same(a.Commands, b.Commands) && same(a.Errors, b.Errors) && same(a.Groups, b.Groups)
}
