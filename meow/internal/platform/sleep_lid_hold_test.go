package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"walkie/internal/statedir"
)

const (
	lidAC      = "Now drawing from 'AC Power'\n -InternalBattery-0 (id=1)\t80%; AC attached; not charging present: true\n"
	lidBattery = "Now drawing from 'Battery Power'\n -InternalBattery-0 (id=1)\t79%; discharging; 5:10 remaining present: true\n"
)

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
	holder      *LidHolder
	dir         string
}

// lidTest swaps every seam for a fake, so no test reads or changes this Mac's power settings.
func lidTest(t *testing.T) *fakeLid {
	t.Helper()
	f := &fakeLid{power: lidAC, clock: time.Unix(1_000_000, 0), dir: t.TempDir()}
	oldSupported, oldPower, oldPmset, oldOff, oldPush := LidSupported, LidPowerSource, LidPmset, LidSleepDisabled, LidPush
	t.Cleanup(func() {
		LidSupported, LidPowerSource, LidPmset, LidSleepDisabled, LidPush = oldSupported, oldPower, oldPmset, oldOff, oldPush
	})
	LidSupported = true
	LidPowerSource = func() (string, error) {
		f.powerReads++
		return f.power, f.powerErr
	}
	LidPmset = func(value int) error {
		f.pmsetCalls = append(f.pmsetCalls, value)
		f.recordAtSet = append(f.recordAtSet, f.recorded())
		f.events = append(f.events, fmt.Sprintf("pmset %d", value))
		return f.pmsetErr
	}
	LidSleepDisabled = func() (bool, error) { return f.sleepOff, nil }
	LidPush = func(dir, text string) error {
		f.pushes = append(f.pushes, text)
		f.events = append(f.events, "push")
		return nil
	}
	f.holder = NewLidHolder()
	f.holder.Now = func() time.Time { return f.clock }
	f.holder.Logf = func(format string, args ...any) { f.logged = append(f.logged, fmt.Sprintf(format, args...)) }
	return f
}

func (f *fakeLid) recorded() bool {
	_, err := os.Stat(filepath.Join(f.dir, LidHeldFile))
	return err == nil
}

func (f *fakeLid) record(t *testing.T) {
	t.Helper()
	if err := statedir.WriteFile(filepath.Join(f.dir, LidHeldFile), "held\n"); err != nil {
		t.Fatal(err)
	}
}

func TestLidHoldSetsOnlyOnClearACWhileWanted(t *testing.T) {
	cases := []struct {
		name     string
		power    string
		powerErr error
		want     bool
		held     bool
		reason   string
	}{
		{"AC and wanted holds", lidAC, nil, true, true, "held"},
		{"battery does not hold", lidBattery, nil, true, false, "not held: on battery"},
		{"a UPS counts as battery", "Now drawing from 'UPS Power'\n -InternalBattery-0 (id=1)\t100%; AC attached; not charging present: true\n", nil, true, false, "not held: on battery"},
		{"unknown output counts as battery", "something new\n", nil, true, false, "not held: on battery"},
		{"empty output counts as battery", "", nil, true, false, "not held: on battery"},
		{"a failed read counts as battery", lidAC, errors.New("pmset: gone"), true, false, "not held: on battery"},
		// The daemon only knows the hold is not wanted; status names which part is missing.
		{"not wanted does not hold on AC", lidAC, nil, false, false, "not held: not wanted"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := lidTest(t)
			f.power, f.powerErr = tc.power, tc.powerErr
			f.holder.Reconcile(f.dir, tc.want)
			wantCalls := 0
			if tc.held {
				wantCalls = 1
			}
			if len(f.pmsetCalls) != wantCalls || (tc.held && f.pmsetCalls[0] != 1) {
				t.Fatalf("pmset calls %v, want %d set to 1", f.pmsetCalls, wantCalls)
			}
			if f.recorded() != tc.held {
				t.Fatalf("record on disk %v, want %v", f.recorded(), tc.held)
			}
			if got := ReadLidReason(f.dir); got != tc.reason {
				t.Fatalf("reason %q, want %q", got, tc.reason)
			}
		})
	}
}

func TestLidHoldWritesTheRecordBeforeTheSet(t *testing.T) {
	f := lidTest(t)
	f.holder.Reconcile(f.dir, true)
	if len(f.recordAtSet) != 1 || !f.recordAtSet[0] {
		t.Fatalf("the record must exist when pmset runs, saw %v", f.recordAtSet)
	}
	// A held lid is not set again on every tick.
	f.holder.Reconcile(f.dir, true)
	if len(f.pmsetCalls) != 1 {
		t.Fatalf("pmset calls %v, want one set while held", f.pmsetCalls)
	}
}

func TestLidHoldLeavesSleepDisabledSetByTheUser(t *testing.T) {
	f := lidTest(t)
	f.sleepOff = true
	f.holder.Reconcile(f.dir, true)
	if len(f.pmsetCalls) != 0 || f.recorded() {
		t.Fatalf("a user setting must be left alone: pmset %v, record %v", f.pmsetCalls, f.recorded())
	}
	if got := ReadLidReason(f.dir); got != "not held: SleepDisabled set outside walkie" {
		t.Fatalf("reason %q", got)
	}
	// Ending the want later still runs nothing, since walkie never set it.
	f.holder.Reconcile(f.dir, false)
	if len(f.pmsetCalls) != 0 {
		t.Fatalf("pmset calls %v, want none", f.pmsetCalls)
	}
}

func TestLidHoldClearsOnlyWithARecord(t *testing.T) {
	f := lidTest(t)
	f.holder.Reconcile(f.dir, false)
	if len(f.pmsetCalls) != 0 {
		t.Fatalf("no record must clear nothing, pmset %v", f.pmsetCalls)
	}
	f.record(t)
	// A missing session is waited out for the grace first.
	f.clock = f.clock.Add(LidGrace)
	f.holder.Reconcile(f.dir, false)
	if len(f.pmsetCalls) != 1 || f.pmsetCalls[0] != 0 || f.recorded() {
		t.Fatalf("a record must be cleared: pmset %v, record %v", f.pmsetCalls, f.recorded())
	}
	if len(f.pushes) != 0 {
		t.Fatalf("a release with no charger change sends no push, sent %v", f.pushes)
	}
	if got := ReadLidReason(f.dir); got != "not held: not wanted" {
		t.Fatalf("reason %q", got)
	}
}

func TestLidHoldDoesNothingOffMacOS(t *testing.T) {
	f := lidTest(t)
	LidSupported = false
	f.record(t)
	f.holder.Reconcile(f.dir, true)
	f.holder.Reconcile(f.dir, false)
	if err := ReleaseStaleLid(f.dir); err != nil {
		t.Fatal(err)
	}
	if f.powerReads != 0 || len(f.pmsetCalls) != 0 || !f.recorded() {
		t.Fatalf("off macOS nothing runs: reads %d, pmset %v, record %v", f.powerReads, f.pmsetCalls, f.recorded())
	}
	if got := ReadLidReason(f.dir); got != "" {
		t.Fatalf("no reason file is written off macOS, read %q", got)
	}
}

func TestLidHoldRemovesTheRecordWhenTheSetFails(t *testing.T) {
	f := lidTest(t)
	// sudo can answer on two lines; the reason file still holds one.
	f.pmsetErr = errors.New("sudo: a password is required\nsudo: try again")
	f.holder.Reconcile(f.dir, true)
	if len(f.recordAtSet) != 1 || !f.recordAtSet[0] {
		t.Fatalf("the record must be written before the set, saw %v", f.recordAtSet)
	}
	if f.recorded() {
		t.Fatal("a failed set must take its record back")
	}
	if got := ReadLidReason(f.dir); got != "not held: sudoers rule missing: sudo: a password is required sudo: try again" {
		t.Fatalf("reason %q", got)
	}
}

func TestLidHoldWaitsAMinuteAfterAFailedSet(t *testing.T) {
	f := lidTest(t)
	errA, errB := errors.New("sudo: a password is required"), errors.New("sudo: no tty")
	f.pmsetErr = errA
	// Ten ticks inside the minute try one set and log one line.
	for i := 0; i < 10; i++ {
		f.holder.Reconcile(f.dir, true)
		f.clock = f.clock.Add(5 * time.Second)
	}
	if len(f.pmsetCalls) != 1 || len(f.logged) != 1 {
		t.Fatalf("inside the minute: pmset %v logs %v, want 1 and 1", f.pmsetCalls, f.logged)
	}
	if got := ReadLidReason(f.dir); got != "not held: sudoers rule missing: "+errA.Error() {
		t.Fatalf("the reason must stay while waiting, got %q", got)
	}
	// After the minute it tries again; the same error is not logged twice.
	f.clock = f.clock.Add(time.Minute)
	f.holder.Reconcile(f.dir, true)
	if len(f.pmsetCalls) != 2 || len(f.logged) != 1 {
		t.Fatalf("after the minute: pmset %v logs %v, want 2 and 1", f.pmsetCalls, f.logged)
	}
	// A new error gets its own line.
	f.pmsetErr = errB
	f.clock = f.clock.Add(2 * time.Minute)
	f.holder.Reconcile(f.dir, true)
	if len(f.pmsetCalls) != 3 || len(f.logged) != 2 {
		t.Fatalf("new error: pmset %v logs %v, want 3 and 2", f.pmsetCalls, f.logged)
	}
	// A set that works holds the lid and clears what was logged.
	f.pmsetErr = nil
	f.clock = f.clock.Add(2 * time.Minute)
	f.holder.Reconcile(f.dir, true)
	if !f.recorded() || ReadLidReason(f.dir) != "held" {
		t.Fatalf("the set after the wait must hold: record %v reason %q", f.recorded(), ReadLidReason(f.dir))
	}
	f.holder.Reconcile(f.dir, false)
	f.clock = f.clock.Add(LidGrace)
	f.holder.Reconcile(f.dir, false)
	f.pmsetErr = errA
	f.holder.Reconcile(f.dir, true)
	if len(f.logged) != 3 {
		t.Fatalf("an error after a success is logged again, logs %v", f.logged)
	}
}

func TestLidHoldReadsThePowerSourceAtMostEveryFiveMinutes(t *testing.T) {
	f := lidTest(t)
	f.holder.Reconcile(f.dir, false)
	if f.powerReads != 1 {
		t.Fatalf("the first reconcile must read the power source, reads %d", f.powerReads)
	}
	// Ticks inside the five minutes use the cached answer, even after the charger is pulled.
	f.power = lidBattery
	for i := 0; i < 59; i++ {
		f.clock = f.clock.Add(5 * time.Second)
		f.holder.Reconcile(f.dir, true)
	}
	if f.powerReads != 1 || !f.recorded() {
		t.Fatalf("inside the cache: reads %d record %v, want 1 and held", f.powerReads, f.recorded())
	}
	f.clock = f.clock.Add(5 * time.Second)
	f.holder.Reconcile(f.dir, true)
	if f.powerReads != 2 || f.recorded() {
		t.Fatalf("after five minutes: reads %d record %v, want 2 and released", f.powerReads, f.recorded())
	}
}

func TestLidHoldPushesOnceWhenTheChargerIsPulled(t *testing.T) {
	f := lidTest(t)
	f.holder.Reconcile(f.dir, true)
	f.power = lidBattery
	f.clock = f.clock.Add(LidPowerTTL)
	f.holder.Reconcile(f.dir, true)
	want := []string{"pmset 1", "push", "pmset 0"}
	if fmt.Sprint(f.events) != fmt.Sprint(want) {
		t.Fatalf("events %v, want %v", f.events, want)
	}
	if len(f.pushes) != 1 || f.pushes[0] != "charger pulled; the Mac will sleep with the lid closed" {
		t.Fatalf("pushes %v", f.pushes)
	}
	if f.recorded() || ReadLidReason(f.dir) != "not held: on battery" {
		t.Fatalf("after the pull: record %v reason %q", f.recorded(), ReadLidReason(f.dir))
	}
	// Later ticks on battery send nothing more.
	for i := 0; i < 3; i++ {
		f.clock = f.clock.Add(LidPowerTTL)
		f.holder.Reconcile(f.dir, true)
	}
	if len(f.pushes) != 1 {
		t.Fatalf("one push per pull, sent %v", f.pushes)
	}
	// A record found on battery by a new daemon is cleared with no push: no pull was seen.
	f.record(t)
	f.holder = NewLidHolder()
	f.holder.Now = func() time.Time { return f.clock }
	f.holder.Reconcile(f.dir, true)
	if f.recorded() || len(f.pushes) != 1 {
		t.Fatalf("a stale record on battery: record %v pushes %v, want cleared and no new push", f.recorded(), f.pushes)
	}
}

func TestLidReleaseStaleClearsOnlyARecordedValue(t *testing.T) {
	f := lidTest(t)
	if err := ReleaseStaleLid(f.dir); err != nil || len(f.pmsetCalls) != 0 {
		t.Fatalf("no record must run nothing: err %v pmset %v", err, f.pmsetCalls)
	}
	f.record(t)
	f.pmsetErr = errors.New("sudo: a password is required")
	if err := ReleaseStaleLid(f.dir); err == nil || !f.recorded() {
		t.Fatalf("a failed clear must return its error and keep the record: err %v record %v", err, f.recorded())
	}
	f.pmsetErr = nil
	if err := ReleaseStaleLid(f.dir); err != nil || f.recorded() {
		t.Fatalf("a clear must remove the record: err %v record %v", err, f.recorded())
	}
	if fmt.Sprint(f.pmsetCalls) != "[0 0]" {
		t.Fatalf("pmset calls %v, want two clears", f.pmsetCalls)
	}
}

func TestLidPmsetAcceptsOnlyZeroOrOne(t *testing.T) {
	for _, value := range []int{0, 1} {
		args, err := LidPmsetArgs(value)
		want := fmt.Sprintf("[-n /usr/bin/pmset -a disablesleep %d]", value)
		if err != nil || fmt.Sprint(args) != want {
			t.Fatalf("value %d: args %v err %v, want %s", value, args, err, want)
		}
	}
	for _, value := range []int{-1, 2, 100} {
		if args, err := LidPmsetArgs(value); err == nil {
			t.Fatalf("value %d must be refused, got %v", value, args)
		}
	}
}

func TestLidSleepDisabledReadsOnlyItsOwnLine(t *testing.T) {
	cases := map[string]bool{
		"System-wide power settings:\n SleepDisabled\t\t1\nCurrently in use:\n sleep 0\n": true,
		"System-wide power settings:\n SleepDisabled\t\t0\n":                              false,
		"Currently in use:\n standby 1\n sleep 1\n":                                       false,
		"": false,
	}
	for out, want := range cases {
		if got := SleepDisabledIn(out); got != want {
			t.Fatalf("SleepDisabledIn(%q) = %v, want %v", out, got, want)
		}
	}
}

func TestLidHoldGraceKeepsTheHoldInsideSixtySeconds(t *testing.T) {
	f := lidTest(t)
	f.holder.Reconcile(f.dir, true)
	// A watcher restart: no session is watched for a few seconds, then it is again.
	f.clock = f.clock.Add(5 * time.Second)
	f.holder.Reconcile(f.dir, false)
	f.clock = f.clock.Add(5 * time.Second)
	f.holder.Reconcile(f.dir, true)
	if !f.recorded() || len(f.pmsetCalls) != 1 || len(f.pushes) != 0 {
		t.Fatalf("a short gap touched the hold: recorded %v pmset %v pushes %v", f.recorded(), f.pmsetCalls, f.pushes)
	}
}

func TestLidHoldGraceReleasesAfterSixtySeconds(t *testing.T) {
	f := lidTest(t)
	f.holder.Reconcile(f.dir, true)
	f.holder.Reconcile(f.dir, false)
	f.clock = f.clock.Add(59 * time.Second)
	f.holder.Reconcile(f.dir, false)
	if !f.recorded() {
		t.Fatal("the hold was released before 60 seconds without a watched session")
	}
	f.clock = f.clock.Add(time.Second)
	f.holder.Reconcile(f.dir, false)
	if f.recorded() || f.pmsetCalls[len(f.pmsetCalls)-1] != 0 || len(f.pushes) != 0 {
		t.Fatalf("after 60 seconds: recorded %v pmset %v pushes %v", f.recorded(), f.pmsetCalls, f.pushes)
	}
}

func TestLidHoldGraceDoesNotDelayAPulledCharger(t *testing.T) {
	for _, want := range []bool{true, false} {
		f := lidTest(t)
		p := pslogTest(t)
		f.holder.FollowPower(true)
		f.holder.Reconcile(f.dir, true)
		p.onLine("Now drawing from 'Battery Power'")
		f.clock = f.clock.Add(5 * time.Second)
		f.holder.Reconcile(f.dir, want)
		if f.recorded() || len(f.pushes) != 1 {
			t.Errorf("want %v: a pulled charger waited: recorded %v pushes %v", want, f.recorded(), f.pushes)
		}
	}
}

func TestLidHoldStopReleasesAtOnce(t *testing.T) {
	f := lidTest(t)
	p := pslogTest(t)
	f.holder.FollowPower(true)
	f.holder.Reconcile(f.dir, true)
	f.holder.Stop(f.dir)
	if f.recorded() || f.pmsetCalls[len(f.pmsetCalls)-1] != 0 {
		t.Fatalf("stop left the hold: recorded %v pmset %v", f.recorded(), f.pmsetCalls)
	}
	if p.stops != 1 {
		t.Fatalf("stop left the pslog child running: %d stops", p.stops)
	}
}

func TestLidHoldGraceStartsOverForEachGap(t *testing.T) {
	f := lidTest(t)
	f.holder.Reconcile(f.dir, true)
	f.holder.Reconcile(f.dir, false)
	f.clock = f.clock.Add(5 * time.Second)
	f.holder.Reconcile(f.dir, true)
	// A second watcher restart well after the first must get a fresh 60 seconds.
	f.clock = f.clock.Add(2 * time.Minute)
	f.holder.Reconcile(f.dir, false)
	f.clock = f.clock.Add(5 * time.Second)
	f.holder.Reconcile(f.dir, false)
	if !f.recorded() || len(f.pmsetCalls) != 1 {
		t.Fatalf("the second gap was not given its own 60 seconds: recorded %v pmset %v", f.recorded(), f.pmsetCalls)
	}
}

// A push that hangs for its whole timeout must not hold up lid.Stop, which the SIGTERM
// handler calls. The push still goes out before the hold is released.
func TestLidPushOutsideLock(t *testing.T) {
	f := lidTest(t)
	f.record(t)
	// A pslog line found the charger gone; the cached read keeps the power source unread.
	f.holder.Pulled = true
	f.holder.ReadAt = f.clock
	inPush := make(chan struct{})
	release := make(chan struct{})
	LidPush = func(dir, text string) error {
		close(inPush)
		<-release
		return nil
	}
	done := make(chan struct{})
	go func() { f.holder.Reconcile(f.dir, true); close(done) }()
	select {
	case <-inPush:
	case <-time.After(5 * time.Second):
		t.Fatal("push never started")
	}
	stopped := make(chan struct{})
	go func() { f.holder.Stop(f.dir); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("lid.Stop waited behind the push")
	}
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("reconcile never returned")
	}
	if f.recorded() || len(f.pmsetCalls) != 1 || f.pmsetCalls[0] != 0 {
		t.Fatalf("hold not released: recorded=%v pmset=%v", f.recorded(), f.pmsetCalls)
	}
}
