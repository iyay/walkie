package app

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"walkie/internal/buildinfo"
	"walkie/internal/cmdline"
	"walkie/internal/harnesskit"
	"walkie/internal/report"
)

// telemetryCLIRig turns telemetry on for this test only, as a release build would.
func telemetryCLIRig(t *testing.T) string {
	t.Helper()
	clearHarnessEnv(t)
	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("WALKIE_TELEMETRY", "")
	old := buildinfo.TelemetryEndpoint
	buildinfo.TelemetryEndpoint = telemetryTestEndpoint
	t.Cleanup(func() { buildinfo.TelemetryEndpoint = old })
	return t.TempDir()
}

func telemetryToday(t *testing.T, dir string) report.TelemetryReport {
	t.Helper()
	r, _ := report.NewTelemetryStore(dir).Today()
	return r
}

func TestTelemetryCLICountsCommandNamesOnly(t *testing.T) {
	dir := telemetryCLIRig(t)
	runTestCLI(t, dir, "ls")
	runTestCLI(t, dir, "ls")
	runTestCLI(t, dir, "no-such-command", "private-argument")
	r := telemetryToday(t, dir)
	if r.Commands["ls"] != 2 || r.Commands["other"] != 1 || len(r.Commands) != 2 {
		t.Fatalf("commands = %v, want ls 2 and other 1", r.Commands)
	}
	filepath.Walk(filepath.Join(dir, "telemetry"), func(path string, info os.FileInfo, err error) error {
		if data, _ := os.ReadFile(path); err == nil && !info.IsDir() && strings.Contains(string(data), "private-argument") {
			t.Fatalf("%s holds a command argument", path)
		}
		return nil
	})
}

func TestTelemetryCLINoticeOnceOnStderrAndCommandStillCounts(t *testing.T) {
	dir := telemetryCLIRig(t)
	// A hook's stderr reaches no person, so a hook command must not use up the notice.
	if _, out, errOut := runTestCLI(t, dir, "watch-target"); strings.Contains(out+errOut, "telemetry off") {
		t.Fatalf("a hook command printed the notice: %q %q", out, errOut)
	}
	_, out, errOut := runTestCLI(t, dir, "ls")
	if !strings.Contains(errOut, "walkie telemetry off") || !strings.Contains(errOut, "DO_NOT_TRACK=1") || strings.Contains(out, "telemetry") {
		t.Fatalf("first command: stdout %q stderr %q, want the notice on stderr only", out, errOut)
	}
	if _, _, errOut := runTestCLI(t, dir, "ls"); strings.Contains(errOut, "telemetry off") {
		t.Fatalf("the notice came back: %q", errOut)
	}
	if r := telemetryToday(t, dir); r.Commands["ls"] != 2 {
		t.Fatalf("commands = %v, want the noticed ls counted too", r.Commands)
	}
}

func TestTelemetryCLIOnOffStatus(t *testing.T) {
	dir := telemetryCLIRig(t)
	runTestCLI(t, dir, "ls")
	code, out, _ := runTestCLI(t, dir, "telemetry", "status")
	if code != 0 || !strings.Contains(out, "telemetry: on (setting)") || !strings.Contains(out, "daemon: unknown") ||
		!strings.Contains(out, "today (not finished):") || !strings.Contains(out, `"kind":"telemetry"`) || !strings.Contains(out, `"ls":1`) {
		t.Fatalf("status = %d %q", code, out)
	}
	if code, _, _ := runTestCLI(t, dir, "telemetry", "off"); code != 0 {
		t.Fatalf("off exit %d", code)
	}
	if _, out, _ := runTestCLI(t, dir, "telemetry", "status"); !strings.Contains(out, "telemetry: off (setting)") || strings.Contains(out, `"ls"`) {
		t.Fatalf("status after off = %q", out)
	}
	t.Setenv("DO_NOT_TRACK", "1")
	if _, out, _ := runTestCLI(t, dir, "telemetry", "status"); !strings.Contains(out, "telemetry: off (environment)") {
		t.Fatalf("status with DO_NOT_TRACK = %q", out)
	}
	t.Setenv("DO_NOT_TRACK", "")
	runTestCLI(t, dir, "telemetry", "on")
	if _, out, _ := runTestCLI(t, dir, "telemetry", "status"); !strings.Contains(out, "telemetry: on (setting)") {
		t.Fatalf("status after on = %q", out)
	}
	if code, _, errOut := runTestCLI(t, dir, "telemetry", "maybe"); code != 2 || !strings.Contains(errOut, "usage: walkie telemetry") {
		t.Fatalf("bad word = %d %q", code, errOut)
	}
}

func TestTelemetryCLICountsErrorKeys(t *testing.T) {
	dir := telemetryCLIRig(t)
	// A session with no group yet makes send refuse before it reaches the daemon.
	if err := os.MkdirAll(newCLI(dir).SessionDir(5), 0700); err != nil {
		t.Fatal(err)
	}
	if _, out, _ := runTestCLI(t, dir, "send", "5", "hello"); !strings.Contains(out, "NOT SENT") {
		t.Fatalf("send to a missing session did not fail: %q", out)
	}
	runTestCLI(t, dir, "watch", "not-a-number")
	r := telemetryToday(t, dir)
	if r.Errors["send_not_sent"] != 1 || r.Errors["watch_failed"] != 1 {
		t.Fatalf("errors = %v", r.Errors)
	}
	if key := cmdline.TelemetryErrorKey("start", 1, true, false); key != "group_create_refused" {
		t.Fatalf("a refused group creation gave %q", key)
	}
	if key := cmdline.TelemetryErrorKey("send", 0, false, false); key != "" {
		t.Fatalf("a good send gave %q", key)
	}
}

func TestTelemetryCLISessionHarness(t *testing.T) {
	clearHarnessEnv(t)
	cases := map[string]struct {
		args []string
		env  string
		want string
	}{
		"named":        {args: []string{"--harness", "Codex", "--harness-id", "abc"}, want: "codex"},
		"from the env": {env: "1", want: "claude"},
		"unnamed":      {want: "agent"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CLAUDECODE", c.env)
			if got := cmdline.TelemetrySessionHarness(c.args); got != c.want {
				t.Fatalf("harness = %q, want %q", got, c.want)
			}
		})
	}
}

// walkie runs itself for update's integrations refresh and the daemon's wake. Nobody reads
// those runs' stderr, so they must leave the notice for a command a person sees.
func TestTelemetryCLIChildRunsLeaveTheNotice(t *testing.T) {
	dir := telemetryCLIRig(t)
	for _, args := range [][]string{{"integrations", "no-such-step"}, {"resume", "99", "--harness", "Claude Code", "--harness-id", "abc"}, {"skill-seen"}} {
		if _, out, errOut := runTestCLI(t, dir, args...); strings.Contains(out+errOut, "telemetry off") {
			t.Fatalf("%v printed the notice: %q %q", args, out, errOut)
		}
	}
	if _, _, errOut := runTestCLI(t, dir, "ls"); !strings.Contains(errOut, "walkie telemetry off") {
		t.Fatalf("the first command a person sees has no notice: %q", errOut)
	}
}

// A restore needs a missing or empty state folder, so telemetry must never be the thing that fills it.
func TestTelemetryCLIRestoreAndMissingFolderLeaveNoTelemetry(t *testing.T) {
	telemetryCLIRig(t)
	missing := filepath.Join(t.TempDir(), "state")
	runTestCLI(t, missing, "no-such-command")
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("a command on a missing state folder made it: %v", err)
	}
	for _, args := range [][]string{{"recover", "--backup", filepath.Join(t.TempDir(), "none.tar.gz")}, {"migrate", "--from", filepath.Join(t.TempDir(), "none")}} {
		empty := t.TempDir()
		runTestCLI(t, empty, args...)
		if _, err := os.Stat(filepath.Join(empty, "telemetry")); !os.IsNotExist(err) {
			t.Fatalf("%v left telemetry files in the state folder", args)
		}
	}
}

// The daemon only sends; its own run is never a counted command.
func TestTelemetryCLIDaemonRunIsNotCounted(t *testing.T) {
	dir := telemetryCLIRig(t)
	runTestCLI(t, dir, "ls")
	// serve names its own state folder, so its count would land there.
	serveDir := t.TempDir()
	runTestCLI(t, dir, "serve", serveDir)
	runTestCLI(t, dir, "daemon")
	if r := telemetryToday(t, dir); r.Commands["daemon"] != 0 || r.Commands["ls"] != 1 {
		t.Fatalf("commands = %v, want only ls", r.Commands)
	}
	if r := telemetryToday(t, serveDir); len(r.Commands) != 0 {
		t.Fatalf("serve counted itself: %v", r.Commands)
	}
}

func TestTelemetrySpySeesARefusedStartGroup(t *testing.T) {
	spy := &cmdline.TelemetrySpy{W: &strings.Builder{}}
	spy.Write([]byte("walkie start: no session group: NOT CREATED: WhatsApp rate-limited group creation\n"))
	if !spy.RefusedG {
		t.Fatal("a refused start group was not seen")
	}
}

// Every command the CLI knows and every harness it supports must have its own name, or it
// would hide under other.
func TestTelemetryNamesCoverDispatcherAndHarnesses(t *testing.T) {
	data, err := os.ReadFile("../cmdline/cli.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(data)
	start := strings.Index(src, "func (c *CLI) Run(")
	body := src[start : start+strings.Index(src[start:], "\n}\n")]
	known := map[string]bool{}
	for _, n := range report.TelemetryNames["commands"] {
		known[n] = true
	}
	cases := regexp.MustCompile(`case "([a-z-]+)":`).FindAllStringSubmatch(body, -1)
	if len(cases) < 30 {
		t.Fatalf("found only %d dispatcher cases", len(cases))
	}
	for _, m := range cases {
		if !known[m[1]] {
			t.Errorf("command %q is missing from report.TelemetryNames", m[1])
		}
	}
	if len(cases) != len(known) {
		t.Errorf("dispatcher has %d commands, report.TelemetryNames has %d", len(cases), len(known))
	}
	for _, h := range harnesskit.HarnessTags {
		if report.TelemetryName("sessions", harnesskit.HarnessTag(h.Name)) == "other" {
			t.Errorf("harness %q has no telemetry name", h.Name)
		}
	}
}

// resume starts these watchers itself: a detached one logs to watch.log, and a resumed one
// may run inside the daemon's wake. Neither reaches a person, so the notice must wait.
func TestTelemetryCLIWatchersStartedByWalkieLeaveTheNotice(t *testing.T) {
	dir := telemetryCLIRig(t)
	for _, flag := range []string{"--detach-child", "--resumed"} {
		if _, out, errOut := runTestCLI(t, dir, "watch", "98", flag); strings.Contains(out+errOut, "telemetry off") {
			t.Fatalf("watch %s printed the notice: %q %q", flag, out, errOut)
		}
	}
	if _, _, errOut := runTestCLI(t, dir, "watch", "98"); !strings.Contains(errOut, "walkie telemetry off") {
		t.Fatalf("a watch a person runs showed no notice: %q", errOut)
	}
}

// install makes the state folder during its run on a new machine. That first run must still
// show the notice before it is counted.
func TestTelemetryCLINoticeWhenTheRunMakesTheStateFolder(t *testing.T) {
	telemetryCLIRig(t)
	fresh := filepath.Join(t.TempDir(), "state")
	code, _, errOut := runTestCLI(t, fresh, "sleep", "on")
	if code != 0 || !strings.Contains(errOut, "walkie telemetry off") {
		t.Fatalf("first run on a new machine: exit %d, stderr %q, want the notice", code, errOut)
	}
	if r := telemetryToday(t, fresh); r.Commands["sleep"] != 1 {
		t.Fatalf("commands = %v, want sleep counted", r.Commands)
	}
}
