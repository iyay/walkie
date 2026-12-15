package app

import (
	"os"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/orderbook"
)

// progressBase is a fixed time, so a boundary test never depends on the wall clock.
var progressBase = time.Date(2026, 11, 8, 11, 0, 0, 0, time.UTC)

const (
	progressChat  = "120363000000000071@g.us"
	progressOther = "120363000000000072@g.us"
)

func TestProgressCadenceWaitsFiveMinutes(t *testing.T) {
	s, _, _ := newTestServer(t)

	if ok, _, err := orderbook.ProgressAllowed(s.dir, progressChat, progressBase); !ok || err != nil {
		t.Fatalf("the chat's first message should pass: ok=%v err=%v", ok, err)
	}
	if err := orderbook.NoteProgress(s.dir, progressChat, progressBase); err != nil {
		t.Fatal(err)
	}
	ok, wait, err := orderbook.ProgressAllowed(s.dir, progressChat, progressBase.Add(orderbook.ProgressWindow-time.Second))
	if ok || err != nil {
		t.Fatalf("a second before the window should be held back: ok=%v err=%v", ok, err)
	}
	if wait != time.Second {
		t.Fatalf("wait %v, want one second", wait)
	}
	if ok, _, err := orderbook.ProgressAllowed(s.dir, progressChat, progressBase.Add(orderbook.ProgressWindow)); !ok || err != nil {
		t.Fatalf("exactly five minutes should pass: ok=%v err=%v", ok, err)
	}
}

func TestProgressCadenceKeepsGroupsApart(t *testing.T) {
	s, _, _ := newTestServer(t)
	if err := orderbook.NoteProgress(s.dir, progressChat, progressBase); err != nil {
		t.Fatal(err)
	}
	if ok, _, err := orderbook.ProgressAllowed(s.dir, progressOther, progressBase); !ok || err != nil {
		t.Fatalf("another group has its own cadence: ok=%v err=%v", ok, err)
	}
}

func TestProgressCadenceSurvivesRestart(t *testing.T) {
	s, _, dir := newTestServer(t)
	if err := orderbook.NoteProgress(s.dir, progressChat, progressBase); err != nil {
		t.Fatal(err)
	}
	// A restarted daemon reads the same state folder, so it must not hand out a fresh window.
	again := newServer(dir, "62800000001", s.wa, delivery.NewLimiter(60, 10, 60))
	if ok, _, err := orderbook.ProgressAllowed(again.dir, progressChat, progressBase.Add(time.Minute)); ok || err != nil {
		t.Fatalf("the window should survive a restart: ok=%v err=%v", ok, err)
	}
}

func TestProgressCadenceStartOncePerOrder(t *testing.T) {
	s, _, _ := newTestServer(t)
	if err := orderbook.RecordProgressOrder(s.dir, progressChat); err != nil {
		t.Fatal(err)
	}
	if ok, err := orderbook.StartAllowed(s.dir, progressChat); !ok || err != nil {
		t.Fatalf("the first start for an order should pass: ok=%v err=%v", ok, err)
	}
	if err := orderbook.AckStart(s.dir, progressChat); err != nil {
		t.Fatal(err)
	}
	if ok, err := orderbook.StartAllowed(s.dir, progressChat); ok || err != nil {
		t.Fatalf("a second start for the same order should be held back: ok=%v err=%v", ok, err)
	}
	if err := orderbook.RecordProgressOrder(s.dir, progressChat); err != nil {
		t.Fatal(err)
	}
	if ok, err := orderbook.StartAllowed(s.dir, progressChat); !ok || err != nil {
		t.Fatalf("a new order admits its own start: ok=%v err=%v", ok, err)
	}
}

func TestProgressCadenceStartPassesWithNoOrderYet(t *testing.T) {
	s, _, _ := newTestServer(t)
	// Work can start from the terminal, with no order in the group to answer.
	if ok, err := orderbook.StartAllowed(s.dir, progressChat); !ok || err != nil {
		t.Fatalf("the first start should pass: ok=%v err=%v", ok, err)
	}
	if err := orderbook.AckStart(s.dir, progressChat); err != nil {
		t.Fatal(err)
	}
	if ok, err := orderbook.StartAllowed(s.dir, progressChat); ok || err != nil {
		t.Fatalf("a repeated start should be held back: ok=%v err=%v", ok, err)
	}
}

func TestProgressCadenceUnreadableStateBlocksOnlyProgress(t *testing.T) {
	cases := []struct{ name, record string }{
		{"malformed", "{not json"},
		{"null", "null"},
		{"array", "[]"},
		{"empty object", "{}"},
		{"missing last", `{"order":1,"ack":0}`},
		{"missing order", `{"last":1,"ack":0}`},
		{"missing ack", `{"last":1,"order":1}`},
		{"null last", `{"last":null,"order":1,"ack":0}`},
		{"null order", `{"last":1,"order":null,"ack":0}`},
		{"null ack", `{"last":1,"order":1,"ack":null}`},
		{"wrong type", `{"last":"yesterday","order":1,"ack":0}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := newTestServer(t)
			if err := orderbook.NoteProgress(s.dir, progressChat, progressBase); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(orderbook.ProgressPath(s.dir, progressChat), []byte(tc.record), 0600); err != nil {
				t.Fatal(err)
			}
			if ok, _, err := orderbook.ProgressAllowed(s.dir, progressChat, progressBase.Add(time.Minute)); ok || err == nil {
				t.Fatalf("routine progress accepted invalid state: ok=%v err=%v", ok, err)
			}
			if _, err := orderbook.StartAllowed(s.dir, progressChat); err == nil {
				t.Fatal("start gate must report the invalid state so its caller can preserve the bypass")
			}
		})
	}
}

// A stamp in the future, from a clock that was set back, must not hold progress back until
// the clock catches up: it counts as missing.
func TestProgressCadenceIgnoresAStampInTheFuture(t *testing.T) {
	s, _, _ := newTestServer(t)
	if err := orderbook.NoteProgress(s.dir, progressChat, progressBase.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if ok, wait, err := orderbook.ProgressAllowed(s.dir, progressChat, progressBase); !ok || err != nil {
		t.Fatalf("a stamp a day ahead held progress back: ok=%v wait=%v err=%v", ok, wait, err)
	}
	// The text that goes writes the real time, so the window runs from now again.
	if err := orderbook.NoteProgress(s.dir, progressChat, progressBase); err != nil {
		t.Fatal(err)
	}
	if st, err := orderbook.ReadProgress(s.dir, progressChat); err != nil || st.Last != progressBase.Unix() {
		t.Fatalf("stamp %+v %v, want it rewritten to now", st, err)
	}
	if ok, _, _ := orderbook.ProgressAllowed(s.dir, progressChat, progressBase.Add(time.Minute)); ok {
		t.Fatal("a minute after the rewrite, progress passed the window")
	}
}
