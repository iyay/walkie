package platform

import (
	"errors"
	"testing"
	"time"
)

// fakePslog stands in for the pmset -g pslog child: the test feeds its lines and ends it.
type fakePslog struct {
	starts   int
	stops    int
	startErr error
	onLine   func(string)
	onExit   func()
}

// pslogTest swaps the child starter for a fake, so no test starts pmset.
func pslogTest(t *testing.T) *fakePslog {
	t.Helper()
	p := &fakePslog{}
	old := LidPslog
	t.Cleanup(func() { LidPslog = old })
	LidPslog = func(onLine func(string), onExit func()) (func(), error) {
		p.starts++
		if p.startErr != nil {
			return nil, p.startErr
		}
		p.onLine, p.onExit = onLine, onExit
		return func() { p.stops++ }, nil
	}
	return p
}

func TestLidPowerLineReleasesOnTheNextTickWithOnePush(t *testing.T) {
	f := lidTest(t)
	p := pslogTest(t)
	f.holder.FollowPower(true)
	f.holder.Reconcile(f.dir, true)
	if !f.recorded() {
		t.Fatal("the lid was not held on AC")
	}
	reads := f.powerReads
	// Past the five-minute mark too: while the child runs, the timed read must stay off.
	f.clock = f.clock.Add(LidPowerTTL)
	f.holder.Reconcile(f.dir, true)
	p.onLine("Now drawing from 'Battery Power'")
	f.clock = f.clock.Add(5 * time.Second)
	f.holder.Reconcile(f.dir, true)
	if f.recorded() || len(f.pushes) != 1 || f.pmsetCalls[len(f.pmsetCalls)-1] != 0 {
		t.Fatalf("after the battery line: recorded %v pushes %v pmset %v", f.recorded(), f.pushes, f.pmsetCalls)
	}
	if f.powerReads != reads {
		t.Fatalf("pmset -g batt was read %d more times while the child runs", f.powerReads-reads)
	}
}

func TestLidPowerLineOnlyClearACIsTheCharger(t *testing.T) {
	for _, c := range []struct {
		line string
		ac   bool
	}{
		{"Now drawing from 'AC Power'", true},
		{"Now drawing from 'Battery Power'", false},
		{"Now drawing from 'UPS Power'", false},
		{"Now drawing from ''", false},
	} {
		f := lidTest(t)
		pslogTest(t)
		f.holder.FollowPower(true)
		f.holder.PowerLine(c.line)
		f.holder.Reconcile(f.dir, true)
		if f.recorded() != c.ac {
			t.Errorf("%q: held %v, want %v", c.line, f.recorded(), c.ac)
		}
	}
}

func TestLidPowerLineIgnoresOtherLines(t *testing.T) {
	f := lidTest(t)
	p := pslogTest(t)
	f.holder.FollowPower(true)
	f.holder.Reconcile(f.dir, true)
	for _, line := range []string{
		"Logging IORegisterForSystemPower sleep/wake messages",
		" -InternalBattery-0 (id=1)\t80%; discharging; present: true",
		"",
	} {
		p.onLine(line)
	}
	f.clock = f.clock.Add(5 * time.Second)
	f.holder.Reconcile(f.dir, true)
	if !f.recorded() || len(f.pushes) != 0 {
		t.Fatalf("a line with no source changed the hold: recorded %v pushes %v", f.recorded(), f.pushes)
	}
}

func TestLidPowerPollCoversADeadChild(t *testing.T) {
	f := lidTest(t)
	p := pslogTest(t)
	f.holder.FollowPower(true)
	f.holder.Reconcile(f.dir, true)
	p.onExit()
	// The child is gone, so the five-minute read covers again.
	f.power = lidBattery
	f.clock = f.clock.Add(LidPowerTTL)
	f.holder.Reconcile(f.dir, true)
	if f.recorded() || len(f.pushes) != 1 {
		t.Fatalf("the poll did not cover a dead child: recorded %v pushes %v", f.recorded(), f.pushes)
	}
}

func TestLidPowerChildRestartsAfterAMinute(t *testing.T) {
	f := lidTest(t)
	p := pslogTest(t)
	f.holder.FollowPower(true)
	p.onExit()
	f.holder.FollowPower(true)
	f.clock = f.clock.Add(30 * time.Second)
	f.holder.FollowPower(true)
	if p.starts != 1 {
		t.Fatalf("the child started again within a minute: %d starts", p.starts)
	}
	f.clock = f.clock.Add(31 * time.Second)
	f.holder.FollowPower(true)
	if p.starts != 2 {
		t.Fatalf("the child did not start again after a minute: %d starts", p.starts)
	}
}

func TestLidPowerChildThatCannotStartWaitsAMinute(t *testing.T) {
	f := lidTest(t)
	p := pslogTest(t)
	p.startErr = errors.New("no pmset")
	f.holder.FollowPower(true)
	f.holder.FollowPower(true)
	if p.starts != 1 {
		t.Fatalf("a failed start was tried again at once: %d starts", p.starts)
	}
	f.clock = f.clock.Add(time.Minute)
	f.holder.FollowPower(true)
	if p.starts != 2 {
		t.Fatalf("a failed start was not tried again after a minute: %d starts", p.starts)
	}
}

func TestLidPowerChildRunsOnlyWhileTheLidIsOn(t *testing.T) {
	f := lidTest(t)
	p := pslogTest(t)
	f.holder.FollowPower(false)
	if p.starts != 0 {
		t.Fatal("the child started with the lid switch off")
	}
	f.holder.FollowPower(true)
	f.holder.FollowPower(true)
	if p.starts != 1 {
		t.Fatalf("a running child was started again: %d starts", p.starts)
	}
	f.holder.FollowPower(false)
	if p.stops != 1 {
		t.Fatalf("the child was not stopped when the lid switch went off: %d stops", p.stops)
	}
}
