package app

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/cmdline"
	"walkie/internal/daemonapi"
	"walkie/internal/installer"
	"walkie/internal/platform"
	"walkie/internal/statedir"
)

func TestSetupCommandStoresTheAccount(t *testing.T) {
	noPushEnv(t)
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)

	code, out, errOut := runTestCLI(t, dir, "setup", "62800000001", "--accept-risk")
	if code != 0 {
		t.Fatalf("setup: exit %d (%q %q)", code, out, errOut)
	}
	if got := strings.TrimSpace(statedir.SessionFile(dir, "self")); got != "62800000001" {
		t.Fatalf("self is %q", got)
	}
	// The topic is random, since anyone who knows it can read the pushes.
	if topic := strings.TrimSpace(statedir.SessionFile(dir, "topic")); !regexp.MustCompile(`^walkie-[a-z0-9]{16}$`).MatchString(topic) {
		t.Fatalf("topic is %q, want a random walkie- topic", topic)
	}
	for _, want := range []string{"self chat: 62800000001@s.whatsapp.net", "ntfy topic: walkie-", "community: Walkie"} {
		if !strings.Contains(out, want) {
			t.Fatalf("setup should print %q, got %q", want, out)
		}
	}
	// The community carries the product's name, so the user finds it next to its groups.
	if len(wa.madeNames) != 1 || wa.madeNames[0] != "Walkie" {
		t.Fatalf("setup made %q, want one community named Walkie", wa.madeNames)
	}
	// A linked daemon is reused: no pairing code, no second community.
	if strings.Contains(out, "pairing code") {
		t.Fatalf("a linked account should not get a pairing code: %q", out)
	}
	// The same number again needs no flag: it was accepted on the first run.
	code, out, errOut = runTestCLI(t, dir, "setup", "62800000001")
	if code != 0 || !strings.Contains(out, "community: Walkie") {
		t.Fatalf("a second setup for the stored number: exit %d (%q %q)", code, out, errOut)
	}
}

func TestSetupCommandWritesNothingForABadPhone(t *testing.T) {
	noPushEnv(t)
	// A good number is the base, and each bad one is derived from it, so this file holds no
	// long number the share guard would read as a real phone number.
	good := "62812345678"
	// A number that slips through must fail loudly here, never start a second copy of the
	// test binary as a daemon.
	old := platform.SpawnDaemon
	platform.SpawnDaemon = func(string) error { return daemonapi.ErrNoDaemon }
	t.Cleanup(func() { platform.SpawnDaemon = old })
	// Sixteen digits is past the longest number, so the derivation adds five.
	// A typo in the flag or a second phone is a usage error too, so it can never pass for
	// consent.
	for _, args := range [][]string{
		{"0" + good[2:]}, {good[:7]}, {good + "01234"}, {"a" + good}, {""}, {"hello"},
		{good, "--accept"}, {good, good, "--accept-risk"}, {"--accept-risk"},
	} {
		dir := t.TempDir()
		code, out, errOut := runTestCLI(t, dir, append([]string{"setup"}, args...)...)
		if code != 2 {
			t.Fatalf("setup %q: exit %d, want 2 (out %q err %q)", args, code, out, errOut)
		}
		if !strings.Contains(errOut, "usage: walkie setup") || !strings.Contains(errOut, "--accept-risk") {
			t.Fatalf("setup %q should print the usage with the flag, got %q", args, errOut)
		}
		// Nothing is written before the number is known good.
		if _, err := os.Stat(filepath.Join(dir, "self")); !os.IsNotExist(err) {
			t.Fatalf("setup %q wrote self: %v", args, err)
		}
	}
}

func TestSetupCommandKeepsAnExistingTopic(t *testing.T) {
	noPushEnv(t)
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	if err := os.WriteFile(filepath.Join(dir, "topic"), []byte("walkie-keepme\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runTestCLI(t, dir, "setup", "--accept-risk", "62800000001"); code != 0 {
		t.Fatalf("setup: exit %d (%q %q)", code, out, errOut)
	}
	if got := strings.TrimSpace(statedir.SessionFile(dir, "topic")); got != "walkie-keepme" {
		t.Fatalf("setup replaced the topic with %q", got)
	}
}

func TestSetupCommandNamesAPairingCode(t *testing.T) {
	noPushEnv(t)
	s, wa, dir := newTestServer(t)
	wa.user = "" // not linked yet: the daemon is waiting for the phone
	serveTest(t, s, dir)
	t.Setenv("WALKIE_SETUP_WAIT", "5")
	// The daemon writes its pairing code to the alert log while setup waits. A code already
	// in the log belongs to a daemon that is gone, so it must arrive after setup started.
	go func() {
		time.Sleep(200 * time.Millisecond)
		statedir.AppendLine(filepath.Join(dir, "meow-notify.log"), "2026-10-28T08:00:00 link WhatsApp, kode: ABCD-EFGH")
	}()

	code, out, errOut := runTestCLI(t, dir, "setup", "62800000001", "--accept-risk")
	if code != 0 {
		t.Fatalf("setup: exit %d (%q %q)", code, out, errOut)
	}
	if !strings.Contains(out, "pairing code: ABCD-EFGH") {
		t.Fatalf("setup should name the code, got %q", out)
	}
	if !strings.Contains(out, "run /walkie setup again") {
		t.Fatalf("setup should say how to finish, got %q", out)
	}
	if strings.Contains(out, "community:") {
		t.Fatalf("an unlinked daemon has no community yet: %q", out)
	}
}

// A number setup has not stored yet needs --accept-risk, since linking it risks a ban. Without
// the flag setup only shows the warning: no file, no daemon.
func TestSetupWithoutConsentWritesNothing(t *testing.T) {
	noPushEnv(t)
	phone := "62800000001"
	other := phone[:len(phone)-1] + "2"
	var started bool
	old := platform.SpawnDaemon
	platform.SpawnDaemon = func(string) error { started = true; return daemonapi.ErrNoDaemon }
	t.Cleanup(func() { platform.SpawnDaemon = old })

	for _, tc := range []struct {
		name string
		self string // what the self file holds before the run; empty means no file
	}{
		{"new account", ""},
		{"another stored phone", other},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.self != "" {
				if err := os.WriteFile(filepath.Join(dir, "self"), []byte(tc.self+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			code, out, errOut := runTestCLI(t, dir, "setup", phone)
			if code != 3 {
				t.Fatalf("setup without consent: exit %d, want 3 (out %q err %q)", code, out, errOut)
			}
			if !strings.Contains(out, installer.PairingRisk) || !strings.Contains(out, "WhatsApp can ban\nthe number.") {
				t.Fatalf("setup should print the risk, got %q", out)
			}
			// The warning is not an error: an agent reads it from stdout, and stderr is for usage.
			if errOut != "" {
				t.Fatalf("setup without consent wrote to stderr: %q", errOut)
			}
			if want := "Once you accept, run: walkie setup " + phone + " --accept-risk"; !strings.Contains(out, want) {
				t.Fatalf("setup should print %q, got %q", want, out)
			}
			if got := strings.TrimSpace(statedir.SessionFile(dir, "self")); got != tc.self {
				t.Fatalf("self is %q, want %q", got, tc.self)
			}
			if _, err := os.Stat(filepath.Join(dir, "topic")); !os.IsNotExist(err) {
				t.Fatalf("setup wrote a topic before consent: %v", err)
			}
			if started {
				t.Fatal("setup started the daemon before consent")
			}
		})
	}
}

// The off mark keeps walkie setup and the install wizard, which pairs the same way, from
// starting the daemon, whatever the mark holds. Both say what the mark says, and the user's
// own empty mark keeps the words it always had.
func TestSetupCommandRespectsTheKillSwitch(t *testing.T) {
	noPushEnv(t)
	phone := "62800000001"
	now := time.Now().Truncate(time.Second)
	for _, tc := range offCases(now) {
		t.Run(tc.name+", walkie setup", func(t *testing.T) { checkSetupWhileOff(t, tc, phone, now) })
		t.Run(tc.name+", the install wizard", func(t *testing.T) { checkWizardWhileOff(t, tc, phone, now) })
	}
}

// offCase is one mark the off switch can hold. A nil mark is the empty one walkie daemon off
// writes; the others are what the daemon writes when WhatsApp refuses its link.
type offCase struct {
	name string
	mark *platform.OffState
}

// offCases are the user's own off and each reason the daemon writes, with a ban that ends
// ahead and a ban WhatsApp gave no end for.
func offCases(now time.Time) []offCase {
	return []offCase{
		{name: "the user's own off"},
		{name: "replaced", mark: &platform.OffState{Reason: platform.OffReplaced, Stopped: now}},
		{name: "banned with an end ahead", mark: &platform.OffState{Reason: platform.OffBanned, Stopped: now, Until: now.Add(2 * time.Hour)}},
		{name: "banned with no end", mark: &platform.OffState{Reason: platform.OffBanned, Stopped: now}},
		{name: "outdated", mark: &platform.OffState{Reason: platform.OffOutdated, Stopped: now}},
	}
}

// write puts the mark in dir and swaps the daemon start for a recorder, so the test sees any
// start and no real daemon ever runs.
func (oc offCase) write(t *testing.T, dir string) *bool {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	err := os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600)
	if oc.mark != nil {
		err = platform.WriteOffMark(dir, *oc.mark)
	}
	if err != nil {
		t.Fatal(err)
	}
	started := new(bool)
	old := platform.SpawnDaemon
	platform.SpawnDaemon = func(string) error { *started = true; return nil }
	t.Cleanup(func() { platform.SpawnDaemon = old })
	return started
}

// line is what the user must read for this mark: the old off line for their own off, else
// the mark's own line.
func (oc offCase) line(now time.Time) string {
	if oc.mark == nil {
		return platform.ErrMeowOff.Error()
	}
	return oc.mark.Line(now)
}

// banHolds says a ban still keeps walkie daemon on from running, so no line may ask for it.
func (oc offCase) banHolds(now time.Time) bool {
	return oc.mark != nil && oc.mark.BanHolds(now)
}

func checkSetupWhileOff(t *testing.T, tc offCase, phone string, now time.Time) {
	dir := t.TempDir()
	started := tc.write(t, dir)
	code, out, errOut := runTestCLI(t, dir, "setup", phone, "--accept-risk")
	if code != 0 || errOut != "" {
		t.Fatalf("setup with the off mark: exit %d (%q %q)", code, out, errOut)
	}
	if *started {
		t.Fatal("the off mark must keep setup from starting the daemon")
	}
	if want := tc.line(now); !strings.HasSuffix(out, "\n"+want+"\n") {
		t.Fatalf("setup should end with %q, got %q", want, out)
	}
	if tc.banHolds(now) && strings.Contains(out, "daemon on") {
		t.Fatalf("setup asked for walkie daemon on while the ban holds: %q", out)
	}
	if !statedir.FileExists(filepath.Join(dir, "meow-off")) {
		t.Fatal("setup took the off mark away")
	}
}

func checkWizardWhileOff(t *testing.T, tc offCase, phone string, now time.Time) {
	rec, out := shortWizard(t, "\ny\n"+phone+"\n\n", false)
	started := tc.write(t, rec.wizard.StateDir)
	// The pairing walkie install really runs, so the mark is read the way an install reads it.
	rec.wizard.StartPairing = cmdline.NewWizard(&cmdline.CLI{Env: clienv.Env{Dir: rec.wizard.StateDir, Out: io.Discard, Err: io.Discard}}).StartPairing
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{}); err != nil {
		t.Fatalf("wizard: %v\n%s", err, out)
	}
	if *started {
		t.Fatal("the off mark must keep the install wizard from starting the daemon")
	}
	text, line := out.String(), tc.line(now)
	steps := stepsOf(t, text)
	if tc.mark == nil {
		row := installer.MarkLine("    WhatsApp      not started: walkie daemon is off", "✓")
		step := "Turn the daemon on with walkie daemon on, then run walkie link " + phone + "."
		if !strings.Contains(text, row+"\n") || len(steps) == 0 || steps[0] != step {
			t.Fatalf("the user's own off lost its row %q or its step %q:\n%s", row, step, text)
		}
		return
	}
	// The row has no room for the line, so the line goes under it.
	if !strings.Contains(strings.Join(strings.Fields(text), " "), "WhatsApp not started ✓ "+line) {
		t.Fatalf("the WhatsApp row does not say %q:\n%s", line, text)
	}
	// walkie link can do nothing while a ban holds, so the step names it only after.
	if len(steps) == 0 || !strings.HasPrefix(steps[0], line) || strings.Contains(steps[0], "walkie link "+phone) == tc.banHolds(now) {
		t.Fatalf("the first step of %q should say %q, and walkie link only when no ban holds", steps, line)
	}
	if tc.banHolds(now) && strings.Contains(text, "daemon on") {
		t.Fatalf("the wizard asked for walkie daemon on while the ban holds:\n%s", text)
	}
}

// By project gives each Git repository its own community when a session starts there, so
// linking makes no Walkie community and says only that the account is linked.
func TestSetupByProjectMakesNoCommunity(t *testing.T) {
	noPushEnv(t)
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	if err := statedir.WriteFile(installer.LayoutPath(dir), installer.LayoutByProject+"\n"); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTestCLI(t, dir, "setup", "62800000001", "--accept-risk")
	if code != 0 {
		t.Fatalf("setup: exit %d (%q %q)", code, out, errOut)
	}
	if len(wa.madeNames) != 0 || strings.Contains(out, "community") {
		t.Fatalf("By project made %q and printed %q", wa.madeNames, out)
	}
	if !strings.Contains(out, "linked\n") {
		t.Fatalf("setup should say the account is linked, got %q", out)
	}
}

// runLinkCLI runs walkie link with what the person types on stdin.
func runLinkCLI(t *testing.T, dir, typed string, args ...string) (int, string, string) {
	t.Helper()
	t.Setenv("WALKIE_STATE", dir)
	var out, errOut bytes.Buffer
	code := cmdline.RunCLI(context.Background(), append([]string{"link"}, args...), strings.NewReader(typed), &out, &errOut)
	settleDaemon(t, dir)
	return code, out.String(), errOut.String()
}

// walkie link is the name a person sees for linking WhatsApp. With no number it asks, and
// only a typed yes links: consent never has a default.
func TestLinkCommandAsksAndLinksOnlyOnYes(t *testing.T) {
	noPushEnv(t)
	phone := "62800000001"
	t.Run("a typed y links", func(t *testing.T) {
		s, _, dir := newTestServer(t)
		serveTest(t, s, dir)
		code, out, errOut := runLinkCLI(t, dir, phone+"\ny\n")
		if code != 0 || !strings.Contains(out, installer.PairingRisk) || !strings.Contains(out, "community: Walkie") {
			t.Fatalf("link with y: exit %d (%q %q)", code, out, errOut)
		}
		if got := strings.TrimSpace(statedir.SessionFile(dir, "self")); got != phone {
			t.Fatalf("self is %q, want %q", got, phone)
		}
	})
	var started bool
	old := platform.SpawnDaemon
	platform.SpawnDaemon = func(string) error { started = true; return daemonapi.ErrNoDaemon }
	t.Cleanup(func() { platform.SpawnDaemon = old })
	for _, tc := range []struct{ name, typed string }{
		{"Enter", phone + "\n\n"},
		{"n", phone + "\nn\n"},
		{"another word", phone + "\nsure\n"},
		{"input closed after the number", phone + "\n"},
		{"input closed before the number", ""},
	} {
		t.Run(tc.name+" links nothing", func(t *testing.T) {
			dir := t.TempDir()
			code, out, errOut := runLinkCLI(t, dir, tc.typed)
			if code != 0 || !strings.Contains(out, "Nothing was linked.") {
				t.Fatalf("link with %q: exit %d (%q %q)", tc.typed, code, out, errOut)
			}
			if _, err := os.Stat(filepath.Join(dir, "self")); !os.IsNotExist(err) {
				t.Fatalf("link without a yes saved the account: %v", err)
			}
			if started {
				t.Fatal("link without a yes started the daemon")
			}
		})
	}
	t.Run("a bad number gets the usage", func(t *testing.T) {
		code, _, errOut := runLinkCLI(t, t.TempDir(), "123\ny\n")
		if code != 2 || !strings.Contains(errOut, "usage: walkie link") {
			t.Fatalf("link with a bad number: exit %d (%q)", code, errOut)
		}
	})
	t.Run("a number on the line works like setup", func(t *testing.T) {
		dir := t.TempDir()
		code, out, _ := runLinkCLI(t, dir, "", phone)
		if want := "Once you accept, run: walkie link " + phone + " --accept-risk"; code != 3 || !strings.Contains(out, want) {
			t.Fatalf("link %s: exit %d, want 3 and %q in %q", phone, code, want, out)
		}
		if started {
			t.Fatal("link without consent started the daemon")
		}
	})
}
