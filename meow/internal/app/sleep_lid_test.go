package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
)

// fakeLidSetup stands in for sudo and visudo: it records every command, in order, and what
// the machine looked like when each one ran.
type fakeLidSetup struct {
	dir      string
	user     string
	calls    []string
	rules    []string
	switchAt []bool
	recordAt []bool
	// fail makes the command that starts with this text return an error.
	fail string
}

// lidSetupTest swaps the command runner and the user for fakes, so no test runs sudo,
// visudo or install, and no test depends on who runs it.
func lidSetupTest(t *testing.T) *fakeLidSetup {
	t.Helper()
	f := &fakeLidSetup{dir: t.TempDir(), user: "alice"}
	oldCommand, oldUser, oldSupported := upkeep.LidCommand, upkeep.LidCurrentUser, platform.LidSupported
	t.Cleanup(func() {
		upkeep.LidCommand, upkeep.LidCurrentUser, platform.LidSupported = oldCommand, oldUser, oldSupported
	})
	platform.LidSupported = true
	upkeep.LidCurrentUser = func() (string, error) { return f.user, nil }
	upkeep.LidCommand = func(name string, args ...string) error {
		call := strings.Join(append([]string{name}, args...), " ")
		f.calls = append(f.calls, call)
		f.switchAt = append(f.switchAt, f.switchOn())
		f.recordAt = append(f.recordAt, statedir.FileExists(filepath.Join(f.dir, platform.LidHeldFile)))
		if name == "visudo" {
			data, err := os.ReadFile(args[len(args)-1])
			if err != nil {
				t.Errorf("visudo got no rule file: %v", err)
			}
			f.rules = append(f.rules, string(data))
		}
		if f.fail != "" && strings.HasPrefix(call, f.fail) {
			return errors.New(f.fail + " failed")
		}
		return nil
	}
	return f
}

// switchOn reads the saved lid switch from disk, the state file sleep-lid.
func (f *fakeLidSetup) switchOn() bool {
	return statedir.FileExists(filepath.Join(f.dir, "sleep-lid"))
}

func TestLidOnInstallsOnlyTheTwoCommandRule(t *testing.T) {
	f := lidSetupTest(t)
	code, out, errOut := runTestCLI(t, f.dir, "sleep", "lid", "on")
	if code != 0 {
		t.Fatalf("lid on: exit %d (%q %q)", code, out, errOut)
	}
	if len(f.calls) != 2 {
		t.Fatalf("lid on must run visudo then install, ran %q", f.calls)
	}
	temp := strings.TrimPrefix(f.calls[0], "visudo -cf ")
	if temp == f.calls[0] || temp == "" {
		t.Fatalf("first command must be visudo -cf <temp>, got %q", f.calls[0])
	}
	if want := "sudo install -o root -g wheel -m 0440 " + temp + " /etc/sudoers.d/walkie"; f.calls[1] != want {
		t.Fatalf("second command = %q, want %q", f.calls[1], want)
	}
	want := "alice ALL=(root) NOPASSWD: /usr/bin/pmset -a disablesleep 0, /usr/bin/pmset -a disablesleep 1\n"
	if len(f.rules) != 1 || f.rules[0] != want {
		t.Fatalf("rule = %q, want %q", f.rules, want)
	}
	if statedir.FileExists(temp) {
		t.Fatalf("the temp rule file %s must be removed", temp)
	}
	if f.switchAt[1] {
		t.Fatal("the switch must stay off until the rule is installed")
	}
	if !f.switchOn() {
		t.Fatal("lid on must save the switch once the rule is installed")
	}
}

func TestLidOffOrder(t *testing.T) {
	for _, held := range []bool{true, false} {
		f := lidSetupTest(t)
		if err := statedir.WriteFile(filepath.Join(f.dir, "sleep-lid"), "on\n"); err != nil {
			t.Fatal(err)
		}
		record := filepath.Join(f.dir, platform.LidHeldFile)
		if held {
			if err := statedir.WriteFile(record, "held\n"); err != nil {
				t.Fatal(err)
			}
		}
		code, out, errOut := runTestCLI(t, f.dir, "sleep", "lid", "off")
		if code != 0 {
			t.Fatalf("held %v: lid off: exit %d (%q %q)", held, code, out, errOut)
		}
		want := []string{"sudo rm -f /etc/sudoers.d/walkie"}
		if held {
			// The password sudo, not sudo -n: the user is at the terminal to type it.
			want = append([]string{"sudo /usr/bin/pmset -a disablesleep 0"}, want...)
		}
		if strings.Join(f.calls, "\n") != strings.Join(want, "\n") {
			t.Fatalf("held %v: lid off ran %q, want %q", held, f.calls, want)
		}
		for i, on := range f.switchAt {
			if on {
				t.Fatalf("held %v: the switch must be saved off before %q runs", held, f.calls[i])
			}
		}
		if held && f.recordAt[len(f.recordAt)-1] {
			t.Fatal("the record must be gone before the rule is removed")
		}
		if statedir.FileExists(record) {
			t.Fatalf("held %v: lid off must leave no record", held)
		}
	}
}

func TestLidOffRemovesTheRuleWhenTheDaemonRemovedTheRecordFirst(t *testing.T) {
	f := lidSetupTest(t)
	record := filepath.Join(f.dir, platform.LidHeldFile)
	for _, path := range []string{filepath.Join(f.dir, "sleep-lid"), record} {
		if err := statedir.WriteFile(path, "on\n"); err != nil {
			t.Fatal(err)
		}
	}
	// A daemon tick sees the switch off while the password pmset runs, and removes the
	// record before lid off gets to it.
	fake := upkeep.LidCommand
	upkeep.LidCommand = func(name string, args ...string) error {
		err := fake(name, args...)
		if strings.Contains(strings.Join(args, " "), "pmset") {
			os.Remove(record)
		}
		return err
	}
	code, out, errOut := runTestCLI(t, f.dir, "sleep", "lid", "off")
	if code != 0 {
		t.Fatalf("lid off: exit %d (%q %q), want 0", code, out, errOut)
	}
	want := []string{"sudo /usr/bin/pmset -a disablesleep 0", "sudo rm -f /etc/sudoers.d/walkie"}
	if strings.Join(f.calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("lid off ran %q, want %q with the rule removed last", f.calls, want)
	}
}

func TestLidOnRefusesAUserNameSudoersReadsSpecially(t *testing.T) {
	// ALL means every user, and a name in capitals, digits and underscore is read as an alias.
	refused := []string{"", "jane doe", "%admin", "a,b", "bob\nALL ALL=(ALL) ALL", "x=y", "a:b", "#0", "café", "ALL", "ADMINS", "A_1"}
	for _, name := range refused {
		f := lidSetupTest(t)
		f.user = name
		code, _, errOut := runTestCLI(t, f.dir, "sleep", "lid", "on")
		if code != 1 || errOut == "" {
			t.Fatalf("user %q: exit %d (%q), want a refusal", name, code, errOut)
		}
		if len(f.calls) != 0 {
			t.Fatalf("user %q: nothing may run, ran %q", name, f.calls)
		}
		if f.switchOn() {
			t.Fatalf("user %q: the switch must stay off", name)
		}
	}
	for _, name := range []string{"jane.doe", "Mary"} {
		f := lidSetupTest(t)
		f.user = name
		if code, _, errOut := runTestCLI(t, f.dir, "sleep", "lid", "on"); code != 0 || len(f.rules) != 1 || !strings.HasPrefix(f.rules[0], name+" ALL=") {
			t.Fatalf("user %q: exit %d (%q) rules %q, want the rule installed for this user", name, code, errOut, f.rules)
		}
	}
}

func TestLidOnLeavesTheSwitchOffWhenAStepFails(t *testing.T) {
	for _, step := range []string{"visudo", "sudo install"} {
		f := lidSetupTest(t)
		f.fail = step
		code, _, errOut := runTestCLI(t, f.dir, "sleep", "lid", "on")
		if code != 1 || !strings.Contains(errOut, step+" failed") {
			t.Fatalf("%s fails: exit %d (%q), want the error printed", step, code, errOut)
		}
		if f.switchOn() {
			t.Fatalf("%s fails: the switch must stay off", step)
		}
		// A rule visudo rejected is never handed to install.
		if step == "visudo" && len(f.calls) != 1 {
			t.Fatalf("visudo fails: nothing may run after it, ran %q", f.calls)
		}
		if temp := strings.TrimPrefix(f.calls[0], "visudo -cf "); statedir.FileExists(temp) {
			t.Fatalf("%s fails: the temp rule file %s must be removed", step, temp)
		}
	}
}

func TestLidOffKeepsTheRecordAndTheRuleWhenPmsetFails(t *testing.T) {
	f := lidSetupTest(t)
	f.fail = "sudo /usr/bin/pmset"
	record := filepath.Join(f.dir, platform.LidHeldFile)
	for _, path := range []string{filepath.Join(f.dir, "sleep-lid"), record} {
		if err := statedir.WriteFile(path, "on\n"); err != nil {
			t.Fatal(err)
		}
	}
	code, _, errOut := runTestCLI(t, f.dir, "sleep", "lid", "off")
	if code != 1 || !strings.Contains(errOut, "pmset failed") {
		t.Fatalf("pmset fails: exit %d (%q), want the error printed", code, errOut)
	}
	if want := "sudo /usr/bin/pmset -a disablesleep 0"; len(f.calls) != 1 || f.calls[0] != want {
		t.Fatalf("pmset fails: the rule must stay, so only %q may run, ran %q", want, f.calls)
	}
	if !statedir.FileExists(record) {
		t.Fatal("pmset fails: the record must stay, so the value can still be cleared")
	}
	if f.switchOn() {
		t.Fatal("pmset fails: the switch is still saved off")
	}
}

func TestLidCommandsAreMacOSOnly(t *testing.T) {
	for _, word := range []string{"on", "off", "status"} {
		f := lidSetupTest(t)
		platform.LidSupported = false
		// A record makes lid off reach for sudo if nothing stops it.
		if err := statedir.WriteFile(filepath.Join(f.dir, platform.LidHeldFile), "held\n"); err != nil {
			t.Fatal(err)
		}
		// The switch starts off for lid on and on for the others, so a change shows.
		switchWas := word != "on"
		if switchWas {
			if err := statedir.WriteFile(filepath.Join(f.dir, "sleep-lid"), "on\n"); err != nil {
				t.Fatal(err)
			}
		}
		code, _, errOut := runTestCLI(t, f.dir, "sleep", "lid", word)
		if code != 1 || !strings.Contains(errOut, "macOS only") {
			t.Fatalf("lid %s off macOS: exit %d (%q), want a macOS only error", word, code, errOut)
		}
		if len(f.calls) != 0 || f.switchOn() != switchWas {
			t.Fatalf("lid %s off macOS: nothing may run and the switch stays %v, ran %q", word, switchWas, f.calls)
		}
	}
}

func TestLidOnWithSleepOffSavesTheSwitchAndSaysNothingIsHeld(t *testing.T) {
	for _, sleepOn := range []bool{false, true} {
		f := lidSetupTest(t)
		if sleepOn {
			if err := statedir.WriteFile(filepath.Join(f.dir, "sleep-prevention"), "on\n"); err != nil {
				t.Fatal(err)
			}
		}
		code, out, errOut := runTestCLI(t, f.dir, "sleep", "lid", "on")
		if code != 0 || !f.switchOn() {
			t.Fatalf("sleep %v: exit %d (%q %q), want the switch saved", sleepOn, code, out, errOut)
		}
		says := strings.Contains(out, "nothing is held until walkie sleep on")
		if says == sleepOn {
			t.Fatalf("sleep %v: out %q, the nothing-is-held line must show only while sleep is off", sleepOn, out)
		}
	}
}

func TestLidStatusPrintsTheSwitchAndUsageNamesLid(t *testing.T) {
	f := lidSetupTest(t)
	if code, out, _ := runTestCLI(t, f.dir, "sleep", "lid", "status"); code != 0 || out != "lid: off\n" {
		t.Fatalf("status with the switch off: exit %d, out %q", code, out)
	}
	if err := statedir.WriteFile(filepath.Join(f.dir, "sleep-lid"), "on\n"); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := runTestCLI(t, f.dir, "sleep", "lid", "status"); code != 0 || out != "lid: on\n" {
		t.Fatalf("status with the switch on: exit %d, out %q", code, out)
	}
	if len(f.calls) != 0 {
		t.Fatalf("status must run nothing, ran %q", f.calls)
	}
	for _, args := range [][]string{{"sleep"}, {"sleep", "lid"}, {"sleep", "lid", "maybe"}} {
		if code, _, errOut := runTestCLI(t, f.dir, args...); code != 2 || !strings.Contains(errOut, "lid on | lid off | lid status") {
			t.Fatalf("%q: exit %d, usage %q must name lid", args, code, errOut)
		}
	}
}

func TestLidSwitchChangesTheSleepOnLidLine(t *testing.T) {
	f := lidSetupTest(t)
	old := "It does not keep the machine awake with the lid closed."
	held := "With the lid closed it stays awake only on the charger while a session is watched."
	if _, out, _ := runTestCLI(t, f.dir, "sleep", "on"); !strings.Contains(out, old) || strings.Contains(out, held) {
		t.Fatalf("lid switch off: out %q, want only the not-with-the-lid-closed line", out)
	}
	if err := statedir.WriteFile(filepath.Join(f.dir, "sleep-lid"), "on\n"); err != nil {
		t.Fatal(err)
	}
	if _, out, _ := runTestCLI(t, f.dir, "sleep", "on"); strings.Contains(out, old) || !strings.Contains(out, held) {
		t.Fatalf("lid switch on: out %q, want only the charger line", out)
	}
}
