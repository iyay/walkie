package app

import (
	"context"
	"sync"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/wire"
)

func TestFeedbackInviteReservation(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	ctx := context.Background()
	var wg sync.WaitGroup
	wins := make(chan bool, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := reserveFeedbackInvite(ctx, dir, "account", now)
			if err != nil {
				t.Error(err)
			}
			wins <- ok
		}()
	}
	wg.Wait()
	close(wins)
	count := 0
	for ok := range wins {
		if ok {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("concurrent invitations: %d", count)
	}
	for _, tc := range []struct {
		at   time.Time
		want bool
	}{{now.Add(7*24*time.Hour - time.Nanosecond), false}, {now.Add(7 * 24 * time.Hour), true}} {
		ok, err := reserveFeedbackInvite(ctx, dir, "account", tc.at)
		if err != nil || ok != tc.want {
			t.Fatalf("boundary %v: %v %v", tc.at, ok, err)
		}
	}
	if ok, err := reserveFeedbackInvite(ctx, dir, "other-account", now); err != nil || !ok {
		t.Fatalf("separate account: %v %v", ok, err)
	}
}

func TestFeedbackInviteQuestionSurvivesRestart(t *testing.T) {
	s, wa, dir, g := feedbackRoutingRig(t, true)
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "Which option?", Parts: map[string]string{"ask": "1", "progress": "move", "close": "ask"}})
	if !r.OK {
		t.Fatal(r.Error)
	}
	restarted := newServer(dir, s.phone, wa, delivery.NewLimiter(60, 20, 60))
	if !restarted.perms.FeedbackInterrupted(restarted.dir, wa.user) {
		t.Fatal("restart lost pending question")
	}
}
