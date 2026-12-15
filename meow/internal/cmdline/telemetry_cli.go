package cmdline

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"

	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/report"
	"walkie/internal/upkeep"
)

const telemetryNotice = "walkie: this build sends anonymous daily usage counts to its maintainer: command names, harness, error kinds, version and OS. " +
	"It never sends message text, names, paths or phone numbers. Turn it off with walkie telemetry off, or set DO_NOT_TRACK=1."

// telemetryQuiet are commands whose stderr goes to a hook, a log or walkie itself, so nobody
// reads it. update runs integrations, and the daemon's wake runs resume and shows its first
// line on WhatsApp. They still count, but the one notice waits for a command a person sees.
// telemetryWalkieWatch adds the watchers resume starts itself.
var telemetryQuiet = map[string]bool{
	"serve": true, "daemon": true, "ask-guard": true, "permission-guard": true, "watch-guard": true,
	"skill-seen": true, "resume-hint": true, "new-session": true, "channel-hint": true, "watch-target": true, "harness-event": true,
	"integrations": true, "resume": true,
	// install shows usage counts as a row in its own review, so it adds no notice on top.
	"install": true,
}

// telemetrySkipped are commands that get no telemetry at all. A restore or migration needs
// a missing or empty state folder, and a telemetry file in it would make walkie refuse it.
var telemetrySkipped = map[string]bool{"recover": true, "migrate": true}

// TelemetrySpied are the commands whose output can carry a NOT SENT or a refused group creation.
var TelemetrySpied = map[string]bool{"send": true, "say": true, "start": true, "resume": true, "workspace": true, "up": true}

// TelemetrySpy passes output through and only remembers whether a known failure went by.
type TelemetrySpy struct {
	W                 io.Writer
	notSent, RefusedG bool
}

func (s *TelemetrySpy) Write(p []byte) (int, error) {
	s.notSent = s.notSent || bytes.Contains(p, []byte("NOT SENT"))
	// A workspace says the guard refused; a plain start says the group was NOT CREATED.
	s.RefusedG = s.RefusedG || bytes.Contains(bytes.ToLower(p), []byte("group creation refused")) || bytes.Contains(p, []byte("NOT CREATED"))
	return s.W.Write(p)
}

// runCounted runs one command and counts it. Telemetry never changes the exit code or stdout.
func (c *CLI) runCounted(ctx context.Context, args []string) int {
	if telemetrySkipped[args[0]] {
		return c.Run(ctx, args)
	}
	store := report.NewTelemetryStore(c.Dir)
	// Telemetry never makes the state folder. A run that ends with no folder is not counted;
	// a run that makes one is counted after the notice below.
	stateThere := func() bool { st, err := os.Stat(c.Dir); return err == nil && st.IsDir() }
	quiet := telemetryQuiet[args[0]] || telemetryWalkieWatch(args)
	before := stateThere()
	if !quiet && before && store.NoticeDue() {
		fmt.Fprintln(c.Err, telemetryNotice)
	}
	out, errOut := &TelemetrySpy{}, &TelemetrySpy{}
	// Only commands that can print a counted failure get the spy. The rest keep their own
	// writers, so a check such as install's "is this a terminal" still sees the real one.
	if TelemetrySpied[args[0]] && c.Out != nil && c.Err != nil {
		out.W, errOut.W = c.Out, c.Err
		c.Out, c.Err = out, errOut
	}
	code := c.Run(ctx, args)
	// The daemon's own run is not a use to count: the daemon only sends.
	daemonRun := args[0] == "serve" || (args[0] == "daemon" && (len(args) < 2 || !upkeep.IsDaemonSwitchWord(args[1])))
	if daemonRun || !stateThere() {
		return code
	}
	// A run that made the state folder, like install on a new machine, shows the notice now,
	// before its count, since it had no folder to check before it ran.
	if !quiet && !before && store.NoticeDue() {
		fmt.Fprintln(c.Err, telemetryNotice)
	}
	store.Count("commands", args[0])
	if code == 0 && (args[0] == "start" || (args[0] == "resume" && (len(args) < 2 || args[1] != "all"))) {
		store.Count("sessions", TelemetrySessionHarness(args[1:]))
	}
	if key := TelemetryErrorKey(args[0], code, out.RefusedG || errOut.RefusedG, out.notSent || errOut.notSent); key != "" {
		store.Count("errors", key)
	}
	return code
}

// telemetryWalkieWatch says whether this is a watcher that resume starts: a detached one
// writes to watch.log, and a resumed one can run inside the daemon's wake.
func telemetryWalkieWatch(args []string) bool {
	if args[0] != "watch" {
		return false
	}
	for _, a := range args[1:] {
		if a == "--detach-child" || a == "--resumed" {
			return true
		}
	}
	return false
}

// TelemetryErrorKey picks the one error key a finished command earned, or none.
func TelemetryErrorKey(cmd string, code int, groupRefused, notSent bool) string {
	switch {
	case groupRefused:
		return "group_create_refused"
	case (cmd == "send" || cmd == "say") && notSent:
		return "send_not_sent"
	case cmd == "watch" && code != 0:
		return "watch_failed"
	}
	return ""
}

// TelemetrySessionHarness is the short harness word a start or resume bound, like codex.
func TelemetrySessionHarness(args []string) string {
	name, hasName := "", false
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--harness" {
			name, hasName = args[i+1], true
		}
	}
	ident, err := harnessrt.NamedIdentity(name, hasName, "", false)
	if err != nil {
		return "other"
	}
	return harnesskit.HarnessTag(ident.Name)
}
