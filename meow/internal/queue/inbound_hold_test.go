package queue

import (
	"encoding/json"
	"os"
	"testing"

	"walkie/internal/delivery"
	"walkie/internal/wire"
)

func heldTwo(t *testing.T, dir string) delivery.InboundHold {
	t.Helper()
	h := delivery.InboundHold{Active: true, Session: 3, Seen: map[string]bool{},
		Pending: []delivery.Routed{order("m-1", "one"), order("m-2", "two")}}
	if err := delivery.SaveHold(dir, "g", h); err != nil {
		t.Fatal(err)
	}
	return h
}

// FinishHold sends the held prefix as one package, or drops it on cancel, and keeps the rest.
func TestFinishHoldSendsOrCancelsThePrefix(t *testing.T) {
	dir := queueDir(t)
	q := NewQueues()
	h := heldTwo(t, dir)
	notice, err := q.FinishHold(dir, "g", &h, 1, true)
	if err != nil || notice != "Sent 1 held messages." {
		t.Fatalf("send: %q %v", notice, err)
	}
	if got := queuedIDs(t, dir); len(got) != 1 || got[0] != "m-1=one" {
		t.Fatalf("queue %v, want the package m-1", got)
	}
	if notice, err = q.FinishHold(dir, "g", &h, 1, false); err != nil || notice != "Canceled 1 held messages." {
		t.Fatalf("cancel: %q %v", notice, err)
	}
	if got, err := q.ReadHold(dir, "g"); err != nil || got.Active || len(got.Pending) != 0 {
		t.Fatalf("hold after both %+v %v, want an empty inactive hold", got, err)
	}
	if got := queuedIDs(t, dir); len(got) != 1 {
		t.Fatalf("a cancel queued something: %v", got)
	}
	// The hold file is still there but no longer active, so a reaction goes on to the agent.
	react := wire.InMsg{Kind: "reaction", Chat: "g", ID: "r-1", Target: "m-2", Text: "👍"}
	if used, _ := q.HoldReaction(dir, react, delivery.SessionState{Live: []int{3}, Group: map[string]int{"g": 3}}); used {
		t.Fatal("a reaction on a hold that is not active was used")
	}
}

// A release whose package reached the queue is finished by the next ReadHold; one that did
// not stays in the hold file.
func TestReadHoldFinishesAReleaseTheQueueHas(t *testing.T) {
	dir := queueDir(t)
	q := NewQueues()
	h := heldTwo(t, dir)
	pkg := order("m-1", "one")
	h.Release = &delivery.HoldRelease{Item: pkg, Count: 1}
	if err := delivery.SaveHold(dir, "g", h); err != nil {
		t.Fatal(err)
	}
	if known, err := q.HoldQueued(dir, pkg); err != nil || known {
		t.Fatalf("HoldQueued before the write: %v %v", known, err)
	}
	if got, err := q.ReadHold(dir, "g"); err != nil || got.Release == nil || len(got.Pending) != 2 {
		t.Fatalf("hold %+v %v, want the release kept", got, err)
	}
	if err := q.Append(dir, pkg); err != nil {
		t.Fatal(err)
	}
	got, err := q.ReadHold(dir, "g")
	if err != nil || got.Release != nil || len(got.Pending) != 1 || got.Pending[0].ID != "m-2" {
		t.Fatalf("hold %+v %v, want the release done and m-2 left", got, err)
	}
}

// A release whose queue write fails keeps its intent in the hold file.
func TestFinishHoldKeepsTheReleaseWhenTheQueueFails(t *testing.T) {
	dir := queueDir(t)
	q := NewQueues()
	h := heldTwo(t, dir)
	if err := os.Mkdir(delivery.QueuePath(dir, 3), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := q.FinishHold(dir, "g", &h, 2, true); err == nil {
		t.Fatal("FinishHold gave no error for a queue it cannot write")
	}
	// ReadHold would try the broken queue again, so the file is read as it is.
	data, err := os.ReadFile(delivery.HoldPath(dir, "g"))
	if err != nil {
		t.Fatal(err)
	}
	var kept delivery.InboundHold
	if err := json.Unmarshal(data, &kept); err != nil || kept.Release == nil || kept.Release.Count != 2 {
		t.Fatalf("hold file %s (%v), want the release of 2 kept", data, err)
	}
}

// HoldReaction: a seen reaction is quiet, no active hold lets it through, a thumbs up on a
// held message sends up to it.
func TestHoldReactionSendsUpToTheTarget(t *testing.T) {
	dir := queueDir(t)
	q := NewQueues()
	st := delivery.SessionState{Live: []int{3}, Group: map[string]int{"g": 3}}
	react := wire.InMsg{Kind: "reaction", Chat: "g", ID: "r-1", Target: "m-2", Text: "👍"}
	if used, _ := q.HoldReaction(dir, react, st); used {
		t.Fatal("a reaction with no active hold was used")
	}
	heldTwo(t, dir)
	if used, notice := q.HoldReaction(dir, react, st); !used || notice != "Sent 2 held messages." {
		t.Fatalf("thumbs up: %v %q", used, notice)
	}
	if used, notice := q.HoldReaction(dir, react, st); !used || notice != "" {
		t.Fatalf("seen reaction: %v %q, want used and quiet", used, notice)
	}
	if got := queuedIDs(t, dir); len(got) != 1 || got[0] != "m-2=two" {
		t.Fatalf("queue %v, want the package of both", got)
	}
}
