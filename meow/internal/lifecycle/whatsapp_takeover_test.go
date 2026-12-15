package lifecycle

import (
	"testing"
	"time"

	"walkie/internal/wsops"
)

// fakeClock stands in for TakeoverTimer. The test fires the clock by hand and sees whether it
// was stopped.
type fakeClock struct {
	fire    func()
	stopped bool
}

func useFakeClock(t *testing.T) *fakeClock {
	t.Helper()
	c := &fakeClock{}
	old := TakeoverTimer
	TakeoverTimer = func(_ time.Duration, f func()) func() {
		c.fire = f
		return func() { c.stopped = true }
	}
	t.Cleanup(func() { TakeoverTimer = old })
	return c
}

func TestTakeovers(t *testing.T) {
	claim := wsops.TakeoverClaim{Session: 1, Token: "a1"}

	t.Run("an end with another token changes nothing", func(t *testing.T) {
		var tk Takeovers
		tk.Register(1, "a1")
		if tk.End(1, "b2") || !tk.Running(1) || tk.Token(1) != "a1" {
			t.Fatalf("running %v, token %q, want the first takeover still running", tk.Running(1), tk.Token(1))
		}
	})

	t.Run("a clock started after its takeover ended stops at once", func(t *testing.T) {
		c := useFakeClock(t)
		var tk Takeovers
		tk.Register(1, "a1")
		tk.End(1, "a1")
		told := 0
		tk.StartClock(claim, func() { told++ })
		if !c.stopped || told != 0 {
			t.Fatalf("stopped %v, told %d, want the clock stopped and nothing told", c.stopped, told)
		}
	})

	t.Run("a clock that runs out tells once and ends the takeover", func(t *testing.T) {
		c := useFakeClock(t)
		var tk Takeovers
		tk.Register(1, "a1")
		told := 0
		tk.StartClock(claim, func() { told++ })
		c.fire()
		c.fire()
		if told != 1 || tk.Running(1) {
			t.Fatalf("told %d, running %v, want one notice and the takeover ended", told, tk.Running(1))
		}
	})

	t.Run("an end before the clock runs out stops it", func(t *testing.T) {
		c := useFakeClock(t)
		var tk Takeovers
		tk.Register(1, "a1")
		told := 0
		tk.StartClock(claim, func() { told++ })
		if !tk.End(1, "a1") || !c.stopped {
			t.Fatalf("stopped %v, want the end to stop the clock", c.stopped)
		}
		c.fire()
		if told != 0 {
			t.Fatalf("told %d, want nothing told after the takeover ended", told)
		}
	})
}
