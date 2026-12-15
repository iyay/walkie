package report

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/buildinfo"
)

// The collector stores any name it does not know as other, so both lists must stay the same.
func TestTelemetryNamesMatchCollector(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "collector")
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		// The public repo has no collector: it is the maintainer's own server.
		t.Skip("no collector folder here, so there is no list to compare")
	}
	data, err := os.ReadFile(filepath.Join(dir, "worker.js"))
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)const TELEMETRY_NAMES = \{(.*?)\};`).FindStringSubmatch(string(data))
	if block == nil {
		t.Fatal("worker.js has no TELEMETRY_NAMES")
	}
	collector := map[string][]string{}
	for _, m := range regexp.MustCompile(`(?s)(\w+): \[(.*?)\]`).FindAllStringSubmatch(block[1], -1) {
		for _, name := range regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(m[2], -1) {
			collector[m[1]] = append(collector[m[1]], name[1])
		}
	}
	for kind, names := range TelemetryNames {
		got, want := append([]string(nil), names...), append([]string(nil), collector[kind]...)
		sort.Strings(got)
		sort.Strings(want)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: walkie has %v, collector has %v", kind, got, want)
		}
	}
	if len(collector) != len(TelemetryNames) {
		t.Errorf("collector lists %d kinds, walkie lists %d", len(collector), len(TelemetryNames))
	}
}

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

func TestTelemetryStoreCapsEveryCount(t *testing.T) {
	dir := t.TempDir()
	clock := telemetryTestDay(9)
	s := newTestTelemetryStore(t, dir, map[string]string{}, clock)
	s.Count("commands", "send")
	path := filepath.Join(dir, "telemetry", "days", "2026-11-09.json")
	if err := os.WriteFile(path, []byte(`{"sessions":{},"commands":{"send":100000},"errors":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	s.Count("commands", "send")
	clock.at = clock.at.AddDate(0, 0, 1)
	got, _ := s.Pending()
	if len(got) != 1 || got[0].Commands["send"] != 100000 {
		t.Fatalf("pending = %+v, want send capped at 100000", got)
	}
}

func TestTelemetryStoreConcurrentCountsLeaveValidFile(t *testing.T) {
	dir := t.TempDir()
	clock := telemetryTestDay(9)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			newTestTelemetryStore(t, dir, map[string]string{}, clock).Count("commands", "watch")
		}()
	}
	wg.Wait()
	s := newTestTelemetryStore(t, dir, map[string]string{}, &telemetryClock{at: clock.at.AddDate(0, 0, 1)})
	got, err := s.Pending()
	if err != nil || len(got) != 1 || got[0].Commands["watch"] < 1 || got[0].Commands["watch"] > 20 {
		t.Fatalf("pending = %+v, %v; want one parsable day with 1 to 20 watch counts", got, err)
	}
}

func TestTelemetryStoreDropsUnreadableDay(t *testing.T) {
	dir := t.TempDir()
	clock := telemetryTestDay(9)
	s := newTestTelemetryStore(t, dir, map[string]string{}, clock)
	s.Count("commands", "send")
	path := filepath.Join(dir, "telemetry", "days", "2026-11-09.json")
	if err := os.WriteFile(path, []byte(`{"commands":`), 0600); err != nil {
		t.Fatal(err)
	}
	clock.at = clock.at.AddDate(0, 0, 1)
	if got, _ := s.Pending(); len(got) != 0 {
		t.Fatalf("a broken day was offered for sending: %+v", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a broken day file stayed: %v", err)
	}
}

func TestTelemetryStoreKeepsSevenFinishedDaysAndNeverToday(t *testing.T) {
	dir := t.TempDir()
	clock := telemetryTestDay(1)
	s := newTestTelemetryStore(t, dir, map[string]string{}, clock)
	for day := 1; day <= 10; day++ {
		clock.at = telemetryTestDay(day).at
		s.Count("commands", "send")
	}
	got, _ := s.Pending()
	var days []string
	for _, r := range got {
		days = append(days, r.Day)
	}
	want := []string{"2026-11-03", "2026-11-04", "2026-11-05", "2026-11-06", "2026-11-07", "2026-11-08", "2026-11-09"}
	if strings.Join(days, ",") != strings.Join(want, ",") {
		t.Fatalf("pending days = %v, want %v", days, want)
	}
	if err := s.MarkSent("2026-11-03"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Pending(); len(got) != 6 {
		t.Fatalf("a sent day came back: %d days pending", len(got))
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
