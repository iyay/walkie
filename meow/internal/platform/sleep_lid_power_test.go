package platform

import (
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

	// Power from a UPS counts as battery too.
	ups := lidTest(t)
	q := pslogTest(t)
	ups.holder.FollowPower(true)
	ups.holder.Reconcile(ups.dir, true)
	q.onLine("Now drawing from 'UPS Power'")
	ups.clock = ups.clock.Add(5 * time.Second)
	ups.holder.Reconcile(ups.dir, true)
	if ups.recorded() || ups.pmsetCalls[len(ups.pmsetCalls)-1] != 0 {
		t.Fatalf("after the UPS line: recorded %v pmset %v", ups.recorded(), ups.pmsetCalls)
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
