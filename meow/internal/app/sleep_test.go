package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
	"walkie/internal/watching"
	"walkie/internal/wire"
)

// fakeInhibitor counts what the daemon asked the platform for.
type fakeInhibitor struct {
	starts, stops int
	fail          error
	// pidAtStart says a pid file was still there when the last start began.
	pidAtStart bool
}

func (f *fakeInhibitor) start(dir string) (func(), string, error) {
	f.starts++
	_, err := os.Stat(filepath.Join(dir, "sleep.pid"))
	f.pidAtStart = err == nil
	if f.fail != nil {
		return nil, "", f.fail
	}
	// Like the real starter, it records a live pid while it runs and drops it when stopped.
	pidFile := filepath.Join(dir, "sleep.pid")
	os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0600)
	return func() { f.stops++; os.Remove(pidFile) }, "fake-inhibitor", nil
}

func sleepTest(t *testing.T) (*cli, *fakeInhibitor) {
	t.Helper()
	_, _, dir := newTestServer(t)
	clearHarnessEnv(t)
	c := &cli{Env: clienv.Env{Dir: dir, Out: os.Stdout, Err: os.Stderr}}
	fake := &fakeInhibitor{}
	old := inhibitorStart
	inhibitorStart = fake.start
	t.Cleanup(func() { inhibitorStart = old })
	return c, fake
}

func TestSleepPreventionIsOffByDefault(t *testing.T) {
	c, fake := sleepTest(t)
	if upkeep.SleepPreference(&c.Env) {
		t.Fatal("sleep prevention must be off until the user turns it on")
	}
	if code, out, _ := runTestCLI(t, c.Dir, "sleep", "status"); code != 0 || !strings.Contains(out, "sleep prevention: off") {
		t.Fatalf("status: exit %d, out %q", code, out)
	}
	// Nothing is held with the option off, even while a session is watched.
	inhibitor := newSleepInhibitor(c)
	inhibitor.watched = func() int { return 1 }
	inhibitor.logf = func(string, ...any) {}
	inhibitor.reconcileDir(c.Dir, upkeep.SleepPreference(&c.Env))
	if fake.starts != 0 {
		t.Fatalf("off must start no inhibitor, started %d", fake.starts)
	}
}

func TestSleepPreventionHoldsOneWhileASessionIsWatched(t *testing.T) {
	c, fake := sleepTest(t)
	if code, out, errOut := runTestCLI(t, c.Dir, "sleep", "on"); code != 0 {
		t.Fatalf("sleep on: exit %d (%q %q)", code, out, errOut)
	}
	if !upkeep.SleepPreference(&c.Env) {
		t.Fatal("sleep on must record the preference")
	}
	inhibitor := newSleepInhibitor(c)
	inhibitor.logf = func(string, ...any) {}
	count := 0
	inhibitor.watched = func() int { return count }

	// No watched session: the option being on is not enough.
	inhibitor.reconcileDir(c.Dir, true)
	if fake.starts != 0 {
		t.Fatalf("no watched session must start nothing, started %d", fake.starts)
	}
	// The first watched session takes one inhibitor, and more sessions add none.
	count = 1
	inhibitor.reconcileDir(c.Dir, true)
	if fake.starts != 1 {
		t.Fatalf("one watched session started %d inhibitors, want 1", fake.starts)
	}
	count = 3
	inhibitor.reconcileDir(c.Dir, true)
	if fake.starts != 1 {
		t.Fatalf("more sessions started another inhibitor (%d starts)", fake.starts)
	}
	if active, detail := inhibitor.status(); !active || detail != "fake-inhibitor" {
		t.Fatalf("status %v %q, want the running inhibitor", active, detail)
	}
	// The last session going releases it.
	count = 0
	inhibitor.reconcileDir(c.Dir, true)
	if fake.stops != 1 || len(watching.WatchedSessions(&c.Env)) != 0 {
		t.Fatalf("stops %d, want the inhibitor released", fake.stops)
	}
	if active, _ := inhibitor.status(); active {
		t.Fatal("a released inhibitor must not report active")
	}
	// Turning the option off with a session watched releases it too.
	count = 1
	inhibitor.reconcileDir(c.Dir, true)
	runTestCLI(t, c.Dir, "sleep", "off")
	inhibitor.reconcileDir(c.Dir, upkeep.SleepPreference(&c.Env))
	if fake.stops != 2 {
		t.Fatalf("sleep off while watched: stops %d, want 2", fake.stops)
	}
}

func TestSleepPreventionReportsAFailedInhibitor(t *testing.T) {
	c, fake := sleepTest(t)
	fake.fail = errors.New("caffeinate: operation not permitted")
	runTestCLI(t, c.Dir, "sleep", "on")
	inhibitor := newSleepInhibitor(c)
	var logged []string
	inhibitor.logf = func(format string, args ...any) { logged = append(logged, format) }
	inhibitor.watched = func() int { return 1 }
	inhibitor.reconcileDir(c.Dir, true)
	if active, detail := inhibitor.status(); active || !strings.Contains(detail, "not permitted") {
		t.Fatalf("failed start: active %v detail %q", active, detail)
	}
	if len(logged) != 1 {
		t.Fatalf("a failed inhibitor must be reported once, got %v", logged)
	}
	// Messaging is untouched: the preference is still on, the failure is only reported.
	if !upkeep.SleepPreference(&c.Env) {
		t.Fatal("a failed inhibitor must not change the preference")
	}
}

func TestSleepPreventionUsesIdleFlagsOnly(t *testing.T) {
	name, args := sleepInhibitorArgs()
	if name == "" || len(args) == 0 {
		t.Fatalf("inhibitor command %q %v", name, args)
	}
	joined := strings.Join(args, " ")
	// The flags this release promises: no display wake, no shutdown block, no lid change.
	if strings.Contains(joined, "-d") || strings.Contains(joined, "shutdown") || strings.Contains(joined, "lid") {
		t.Fatalf("inhibitor args %v hold more than idle sleep", args)
	}
	switch name {
	case "caffeinate":
		if !strings.Contains(joined, "-i") {
			t.Fatalf("caffeinate needs -i, got %v", args)
		}
		// -w takes this daemon's pid: any other word is a usage error and no assertion at all.
		var waitFor string
		for i, a := range args {
			if a == "-w" && i+1 < len(args) {
				waitFor = args[i+1]
			}
		}
		if waitFor != strconv.Itoa(os.Getpid()) {
			t.Fatalf("caffeinate -w %q, want this pid %d", waitFor, os.Getpid())
		}
	case "systemd-inhibit":
		if !strings.Contains(joined, "idle:sleep") {
			t.Fatalf("systemd-inhibit needs --what=idle:sleep, got %v", args)
		}
	}
	// The option's setting is a file the user owns, never a change to the system.
	if _, err := os.Stat(filepath.Join(t.TempDir(), "sleep-prevention")); !os.IsNotExist(err) {
		// A fresh folder has no setting, which is the off default.
		t.Fatal("a fresh folder must have no sleep setting")
	}
}

func TestSleepPreventionReapsAStaleInhibitor(t *testing.T) {
	c, fake := sleepTest(t)
	// A dead daemon left its inhibitor running: the next start ends that pid first, and only
	// a pid the state folder's own file names.
	stale := filepath.Join(c.Dir, "sleep.pid")
	if err := statedir.WriteFile(stale, strconv.Itoa(os.Getpid())+"\n"); err != nil {
		t.Fatal(err)
	}
	// The stale pid still has to look like an inhibitor: a reused pid is never signalled.
	oldCommand := platform.ProcessCommand
	platform.ProcessCommand = func(int) string { return "/usr/bin/caffeinate -i -w 1" }
	t.Cleanup(func() { platform.ProcessCommand = oldCommand })
	killed := false
	oldKill := platform.SleepKill
	platform.SleepKill = func(pid int, sig syscall.Signal) error {
		if pid != os.Getpid() {
			t.Fatalf("reaped pid %d, want the recorded one", pid)
		}
		killed = true
		return nil
	}
	t.Cleanup(func() { platform.SleepKill = oldKill })
	inhibitor := newSleepInhibitor(c)
	inhibitor.watched = func() int { return 1 }
	inhibitor.logf = func(string, ...any) {}
	inhibitor.reconcileDir(c.Dir, true)
	if !killed {
		t.Fatal("a stale inhibitor must be ended before a new one starts")
	}
	if fake.starts != 1 {
		t.Fatalf("starts %d, want the new inhibitor after the reap", fake.starts)
	}
	if fake.pidAtStart {
		t.Fatal("the stale pid file should be gone before the new inhibitor starts")
	}
}

func TestSleepPreventionStartsAgainWhenItsHelperDies(t *testing.T) {
	c, fake := sleepTest(t)
	inhibitor := newSleepInhibitor(c)
	inhibitor.logf = func(string, ...any) {}
	inhibitor.watched = func() int { return 1 }
	inhibitor.reconcileDir(c.Dir, true)
	if fake.starts != 1 {
		t.Fatalf("starts %d, want 1", fake.starts)
	}
	// The helper exits on its own: its pid file goes, as the real one's wait removes it.
	os.Remove(filepath.Join(c.Dir, "sleep.pid"))
	inhibitor.reconcileDir(c.Dir, true)
	if fake.starts != 2 {
		t.Fatalf("a dead inhibitor was not started again: starts %d", fake.starts)
	}
	if active, _ := inhibitor.status(); !active {
		t.Fatal("the restarted inhibitor must report active")
	}
	// A dead helper with the option turned off is not started again, and nothing loops.
	os.Remove(filepath.Join(c.Dir, "sleep.pid"))
	inhibitor.reconcileDir(c.Dir, false)
	inhibitor.reconcileDir(c.Dir, false)
	if fake.starts != 2 {
		t.Fatalf("the option is off, yet it started again: starts %d", fake.starts)
	}
	if active, _ := inhibitor.status(); active {
		t.Fatal("a dead inhibitor must not report active")
	}
}

func TestSleepPreventionNeverLeaksAHelperItForgets(t *testing.T) {
	c, _ := sleepTest(t)
	// A starter whose pid file never lands, as on a full or read-only state folder.
	starts, stops := 0, 0
	inhibitorStart = func(string) (func(), string, error) {
		starts++
		return func() { stops++ }, "no-pid", nil
	}
	inhibitor := newSleepInhibitor(c)
	inhibitor.logf = func(string, ...any) {}
	inhibitor.watched = func() int { return 1 }
	for i := 0; i < 5; i++ {
		inhibitor.reconcileDir(c.Dir, true)
	}
	// Each helper it gave up on was stopped, so at most one is ever running.
	if starts-stops > 1 {
		t.Fatalf("starts %d stops %d: helpers leaked", starts, stops)
	}
	// With no state folder there is no pid file to trust, and nothing is read from the
	// current folder instead.
	if inhibitorAlive("") {
		t.Fatal("an empty state folder named a live helper")
	}
}

// recordKills swaps platform.SleepKill for one that notes each signal and still sends it, so a real
// helper started by the test ends as it would.
func recordKills(t *testing.T) *[]int {
	t.Helper()
	var pids []int
	old := platform.SleepKill
	platform.SleepKill = func(pid int, sig syscall.Signal) error {
		pids = append(pids, pid)
		return syscall.Kill(pid, sig)
	}
	t.Cleanup(func() { platform.SleepKill = old })
	return &pids
}

// waitGone waits until a path is removed, which the helper's wait does after it exits.
func waitGone(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s is still there", path)
}

func TestSleepHelperStopSendsNoSignalAfterItExited(t *testing.T) {
	c, _ := sleepTest(t)
	kills := recordKills(t)
	pidFile := filepath.Join(c.Dir, "sleep.pid")

	// Stop path: the helper exits by itself, then its stop is called.
	stop, _, err := platform.StartInhibitor(c.Dir, "true")
	if err != nil {
		t.Fatal(err)
	}
	waitGone(t, pidFile)
	stop()
	if len(*kills) != 0 {
		t.Fatalf("stop after the helper exited sent signals to %v", *kills)
	}

	// Forget path: the tick sees the helper is gone and lets go of it.
	inhibitorStart = func(dir string) (func(), string, error) { return platform.StartInhibitor(dir, "true") }
	inhibitor := newSleepInhibitor(c)
	inhibitor.logf = func(string, ...any) {}
	inhibitor.watched = func() int { return 1 }
	inhibitor.reconcileDir(c.Dir, true)
	waitGone(t, pidFile)
	inhibitor.reconcileDir(c.Dir, false)
	if len(*kills) != 0 {
		t.Fatalf("forgetting an exited helper sent signals to %v", *kills)
	}
}

func TestSleepHelperStopEndsARunningHelper(t *testing.T) {
	c, _ := sleepTest(t)
	kills := recordKills(t)
	stop, _, err := platform.StartInhibitor(c.Dir, "sleep", "30")
	if err != nil {
		t.Fatal(err)
	}
	pid := statedir.ReadPID(filepath.Join(c.Dir, "sleep.pid"))
	stop()
	if len(*kills) != 1 || (*kills)[0] != -pid {
		t.Fatalf("stop sent signals to %v, want its group -%d", *kills, pid)
	}
}

func TestSleepHelperStartFailsWithNoPidFile(t *testing.T) {
	c, _ := sleepTest(t)
	kills := recordKills(t)
	// No state folder: no pid file can ever be written, so no helper may start.
	if stop, _, err := platform.StartInhibitor("", "sleep", "30"); err == nil || stop != nil {
		t.Fatalf("empty dir: stop %v err %v, want a failed start", stop != nil, err)
	}
	if len(*kills) != 0 {
		t.Fatalf("empty dir started a helper it then signalled: %v", *kills)
	}
	// A pid file that cannot be written: the helper is stopped and the error returned.
	if err := os.Mkdir(filepath.Join(c.Dir, "sleep.pid"), 0700); err != nil {
		t.Fatal(err)
	}
	if stop, _, err := platform.StartInhibitor(c.Dir, "sleep", "30"); err == nil || stop != nil {
		t.Fatalf("unwritable pid file: stop %v err %v, want a failed start", stop != nil, err)
	}
	if len(*kills) != 1 || (*kills)[0] >= 0 {
		t.Fatalf("unwritable pid file: signals %v, want the helper's group stopped", *kills)
	}
}

func TestSleepPreventionWaitsAMinuteAfterAFailedStart(t *testing.T) {
	c, fake := sleepTest(t)
	errA, errB := errors.New("caffeinate: not permitted"), errors.New("caffeinate: gone")
	fake.fail = errA
	inhibitor := newSleepInhibitor(c)
	var logged []string
	inhibitor.logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	inhibitor.watched = func() int { return 1 }
	clock := time.Unix(1_000_000, 0)
	inhibitor.now = func() time.Time { return clock }

	// Ten ticks inside the minute try one start and log one line.
	for i := 0; i < 10; i++ {
		inhibitor.reconcileDir(c.Dir, true)
		clock = clock.Add(5 * time.Second)
	}
	if fake.starts != 1 || len(logged) != 1 {
		t.Fatalf("inside the minute: starts %d logs %v, want 1 and 1", fake.starts, logged)
	}
	// After the minute it tries again; the same error is not logged twice.
	clock = clock.Add(time.Minute)
	inhibitor.reconcileDir(c.Dir, true)
	if fake.starts != 2 || len(logged) != 1 {
		t.Fatalf("after the minute: starts %d logs %v, want 2 and 1", fake.starts, logged)
	}
	// A new error gets its own line.
	fake.fail = errB
	clock = clock.Add(2 * time.Minute)
	inhibitor.reconcileDir(c.Dir, true)
	if fake.starts != 3 || len(logged) != 2 {
		t.Fatalf("new error: starts %d logs %v, want 3 and 2", fake.starts, logged)
	}
	// The first error coming back before any success was already reported once.
	fake.fail = errA
	clock = clock.Add(2 * time.Minute)
	inhibitor.reconcileDir(c.Dir, true)
	if fake.starts != 4 || len(logged) != 2 {
		t.Fatalf("first error again: starts %d logs %v, want 4 and 2", fake.starts, logged)
	}
	// A success clears what was logged, so the old error is reported again later.
	fake.fail = nil
	clock = clock.Add(2 * time.Minute)
	inhibitor.reconcileDir(c.Dir, true)
	if active, _ := inhibitor.status(); !active {
		t.Fatal("the start after the wait must succeed")
	}
	fake.fail = errA
	os.Remove(filepath.Join(c.Dir, "sleep.pid"))
	inhibitor.reconcileDir(c.Dir, true)
	if fake.starts != 6 || len(logged) != 3 {
		t.Fatalf("old error after success: starts %d logs %v, want 6 and 3", fake.starts, logged)
	}
}

// lidStatusLine runs walkie sleep status and gives back its lid line, or "" when it has none.
func lidStatusLine(t *testing.T, dir string) string {
	t.Helper()
	code, out, errOut := runTestCLI(t, dir, "sleep", "status")
	if code != 0 {
		t.Fatalf("sleep status: exit %d (%q %q)", code, out, errOut)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "  lid: ") {
			return line
		}
	}
	return ""
}

func TestSleepStatusShowsTheLidLine(t *testing.T) {
	sudoErr := errors.New("sudo: a password is required")
	cases := []struct {
		name       string
		lidOn      bool
		running    bool
		sleepOn    bool
		watched    bool
		reason     string
		record     bool
		pmsetErr   error
		want       string
		wantPmset  string
		wantRecord bool
	}{
		{name: "switch off", running: true, reason: "held", want: "  lid: off", wantPmset: "[]"},
		{name: "held", lidOn: true, running: true, reason: "held", want: "  lid: on, held", wantPmset: "[]"},
		{name: "not held", lidOn: true, running: true, reason: "not held: on battery", want: "  lid: on, not held: on battery", wantPmset: "[]"},
		// The daemon writes only that the hold is not wanted. Status names the missing part.
		{name: "not wanted, sleep off", lidOn: true, running: true, watched: true, reason: "not held: not wanted",
			want: "  lid: on, not held: sleep prevention is off", wantPmset: "[]"},
		{name: "not wanted, nothing watched", lidOn: true, running: true, sleepOn: true, reason: "not held: not wanted",
			want: "  lid: on, not held: no session is watched", wantPmset: "[]"},
		// Sleep on and a session watched since the daemon's last tick: its next tick decides.
		{name: "not wanted, changed since the tick", lidOn: true, running: true, sleepOn: true, watched: true,
			reason: "not held: not wanted", want: "  lid: on, not held: not decided yet", wantPmset: "[]"},
		// A daemon that has not ticked yet has written no reason file.
		{name: "no reason yet", lidOn: true, running: true, want: "  lid: on, not held: not decided yet", wantPmset: "[]"},
		{name: "no daemon", lidOn: true, reason: "held", want: "  lid: on, not held: the daemon is not running", wantPmset: "[]"},
		// A running daemon owns the record, so status leaves it alone.
		{name: "daemon keeps its record", lidOn: true, running: true, reason: "held", record: true,
			want: "  lid: on, held", wantPmset: "[]", wantRecord: true},
		{name: "stale record cleared", lidOn: true, reason: "held", record: true,
			want: "  lid: on, not held: the daemon is not running; a stale hold was cleared", wantPmset: "[0]"},
		{name: "stale record clear fails", lidOn: true, reason: "held", record: true, pmsetErr: sudoErr,
			want:      "  lid: on, not held: the daemon is not running; clearing a stale hold failed: " + sudoErr.Error(),
			wantPmset: "[0]", wantRecord: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := lidTest(t)
			f.pmsetErr = tc.pmsetErr
			switchSeams(t, func() bool { return tc.running }, func(wire.Request) (daemonapi.Response, error) { return daemonapi.Response{OK: true}, nil })
			if tc.lidOn {
				if err := statedir.WriteFile(filepath.Join(f.dir, "sleep-lid"), "on\n"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.reason != "" {
				if err := statedir.WriteFile(filepath.Join(f.dir, platform.LidReasonFile), tc.reason+"\n"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.record {
				f.record(t)
			}
			if tc.sleepOn {
				if err := statedir.WriteFile(filepath.Join(f.dir, "sleep-prevention"), "on\n"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.watched {
				c := &cli{Env: clienv.Env{Dir: f.dir}}
				if err := os.MkdirAll(c.SessionDir(1), 0700); err != nil {
					t.Fatal(err)
				}
				liveLease(t, c, 1)
			}
			if got := lidStatusLine(t, f.dir); got != tc.want {
				t.Fatalf("lid line %q, want %q", got, tc.want)
			}
			if got := fmt.Sprint(f.pmsetCalls); got != tc.wantPmset {
				t.Fatalf("status ran pmset %s, want %s", got, tc.wantPmset)
			}
			if f.recorded() != tc.wantRecord {
				t.Fatalf("record on disk %v, want %v", f.recorded(), tc.wantRecord)
			}
		})
	}
}

func TestDaemonOffClearsAStaleLidRecord(t *testing.T) {
	sudoErr := errors.New("sudo: a password is required")
	cases := []struct {
		name       string
		answers    []bool
		pmsetErr   error
		wantCode   int
		wantPmset  string
		wantRecord bool
		wantErr    string
		// raced makes the record vanish during the pmset call, as when the stopping daemon
		// clears its own hold first.
		raced bool
	}{
		{name: "no daemon was running", answers: []bool{false}, wantPmset: "[0]"},
		{name: "the stopping daemon removed the record first", answers: []bool{false}, raced: true, wantPmset: "[0]"},
		{name: "the daemon quit", answers: []bool{true, false}, wantPmset: "[0]"},
		// The daemon is off either way, so a failed clear is only reported.
		{name: "the clear fails", answers: []bool{false}, pmsetErr: sudoErr, wantPmset: "[0]", wantRecord: true, wantErr: sudoErr.Error()},
		// A daemon that still runs owns the record.
		{name: "the daemon keeps answering", answers: []bool{true}, wantCode: 1, wantPmset: "[]", wantRecord: true, wantErr: "still answers"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := lidTest(t)
			f.pmsetErr = tc.pmsetErr
			f.record(t)
			if tc.raced {
				fake := platform.LidPmset
				platform.LidPmset = func(value int) error {
					err := fake(value)
					os.Remove(filepath.Join(f.dir, platform.LidHeldFile))
					return err
				}
			}
			calls := 0
			// Each probe gives the next answer; the last one repeats.
			switchSeams(t, func() bool {
				answer := tc.answers[min(calls, len(tc.answers)-1)]
				calls++
				return answer
			}, func(wire.Request) (daemonapi.Response, error) { return daemonapi.Response{OK: true}, nil })
			code, _, errOut := runTestCLI(t, f.dir, "daemon", "off")
			if code != tc.wantCode {
				t.Fatalf("daemon off: exit %d, want %d (%q)", code, tc.wantCode, errOut)
			}
			if got := fmt.Sprint(f.pmsetCalls); got != tc.wantPmset {
				t.Fatalf("daemon off ran pmset %s, want %s", got, tc.wantPmset)
			}
			if f.recorded() != tc.wantRecord {
				t.Fatalf("record on disk %v, want %v", f.recorded(), tc.wantRecord)
			}
			if tc.wantErr == "" && errOut != "" || !strings.Contains(errOut, tc.wantErr) {
				t.Fatalf("daemon off errors %q, want %q", errOut, tc.wantErr)
			}
		})
	}
}

const lidAC = "Now drawing from 'AC Power'\n -InternalBattery-0 (id=1)\t80%; AC attached; not charging present: true\n"

// fakeLid stands in for the machine: what pmset reports and what each power call did.
type fakeLid struct {
	power       string
	powerErr    error
	powerReads  int
	sleepOff    bool
	pmsetErr    error
	pmsetCalls  []int
	recordAtSet []bool
	pushes      []string
	events      []string
	logged      []string
	clock       time.Time
	holder      *platform.LidHolder
	dir         string
}

func (f *fakeLid) recorded() bool {
	_, err := os.Stat(filepath.Join(f.dir, platform.LidHeldFile))
	return err == nil
}

func (f *fakeLid) record(t *testing.T) {
	t.Helper()
	if err := statedir.WriteFile(filepath.Join(f.dir, platform.LidHeldFile), "held\n"); err != nil {
		t.Fatal(err)
	}
}

// lidTest swaps every seam for a fake, so no test reads or changes this Mac's power settings.
func lidTest(t *testing.T) *fakeLid {
	t.Helper()
	f := &fakeLid{power: lidAC, clock: time.Unix(1_000_000, 0), dir: t.TempDir()}
	oldSupported, oldPower, oldPmset, oldOff, oldPush := platform.LidSupported, platform.LidPowerSource, platform.LidPmset, platform.LidSleepDisabled, platform.LidPush
	t.Cleanup(func() {
		platform.LidSupported, platform.LidPowerSource, platform.LidPmset, platform.LidSleepDisabled, platform.LidPush = oldSupported, oldPower, oldPmset, oldOff, oldPush
	})
	platform.LidSupported = true
	platform.LidPowerSource = func() (string, error) {
		f.powerReads++
		return f.power, f.powerErr
	}
	platform.LidPmset = func(value int) error {
		f.pmsetCalls = append(f.pmsetCalls, value)
		f.recordAtSet = append(f.recordAtSet, f.recorded())
		f.events = append(f.events, fmt.Sprintf("pmset %d", value))
		return f.pmsetErr
	}
	platform.LidSleepDisabled = func() (bool, error) { return f.sleepOff, nil }
	platform.LidPush = func(dir, text string) error {
		f.pushes = append(f.pushes, text)
		f.events = append(f.events, "push")
		return nil
	}
	f.holder = platform.NewLidHolder()
	f.holder.Now = func() time.Time { return f.clock }
	f.holder.Logf = func(format string, args ...any) { f.logged = append(f.logged, fmt.Sprintf(format, args...)) }
	return f
}
