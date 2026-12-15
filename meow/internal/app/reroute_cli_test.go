package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/outbound"
)

// rerouteFixture is a state folder with one held reply from dead session #2 and one offer
// naming live Codex session #1.
type rerouteFixture struct {
	dir    string
	rs     *delivery.RerouteStore
	item   delivery.RerouteItem
	offer  delivery.RerouteOffer
	target delivery.RerouteCandidate
	runs   [][]string
	homes  []string
	answer func() (string, error)
	alive  map[string]bool
}

func codexSessionFolder(t *testing.T, dir string, n int, thread, home string) {
	t.Helper()
	d := filepath.Join(dir, "sessions", strconv.Itoa(n))
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"harness": "Codex", "harness-id": thread, "codex-home": home, "label": "live work"} {
		if err := os.WriteFile(filepath.Join(d, name), []byte(body+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func newRerouteFixture(t *testing.T) *rerouteFixture {
	t.Helper()
	f := &rerouteFixture{dir: t.TempDir(), alive: map[string]bool{"thread-1": true}}
	f.rs = delivery.NewRerouteStore(f.dir)
	f.target = delivery.RerouteCandidate{Session: 1, Label: "live work", Thread: "thread-1", Home: "/h1"}
	codexSessionFolder(t, f.dir, 1, f.target.Thread, f.target.Home)
	var err error
	if f.item, err = f.rs.Hold(heldItem("src-a", "please fix it"), testOrigin); err != nil {
		t.Fatal(err)
	}
	if f.offer, err = f.rs.Offer(f.item.ID, []delivery.RerouteCandidate{f.target}); err != nil {
		t.Fatal(err)
	}
	f.answer = func() (string, error) { return "", nil }
	oldRun, oldAlive := outbound.RerouteRun, outbound.RerouteAlive
	outbound.RerouteRun = func(_ context.Context, home string, args ...string) (string, error) {
		f.runs = append(f.runs, args)
		f.homes = append(f.homes, home)
		return f.answer()
	}
	outbound.RerouteAlive = func(home, thread string) (bool, error) { return f.alive[thread], nil }
	t.Cleanup(func() { outbound.RerouteRun, outbound.RerouteAlive = oldRun, oldAlive })
	return f
}

func (f *rerouteFixture) run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	return runTestCLI(t, f.dir, append([]string{"reroute"}, args...)...)
}

func (f *rerouteFixture) state(t *testing.T) delivery.RerouteItem {
	t.Helper()
	it, err := f.rs.Load(f.item.ID)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

func TestRerouteHandoffChecksItsArguments(t *testing.T) {
	f := newRerouteFixture(t)
	for _, args := range [][]string{
		{},
		{f.item.ID},
		{f.item.ID, "--offer", f.offer.ID},
		{f.item.ID, "--to", "1"},
		{f.item.ID, "--offer", "", "--to", "1"},
		{f.item.ID, "--offer", f.offer.ID, "--to", "0"},
		{f.item.ID, "--offer", f.offer.ID, "--to", "-1"},
		{f.item.ID, "--offer", f.offer.ID, "--to", "99999999999999999999"},
		{f.item.ID, "--offer", f.offer.ID, "--to", "1", "--to", "1"},
		{f.item.ID, "--offer", f.offer.ID, "--to", "1", "--force"},
		{"../x", "--offer", f.offer.ID, "--to", "1"},
	} {
		if code, _, _ := f.run(t, args...); code == 0 {
			t.Errorf("args %q passed", args)
		}
	}
	if len(f.runs) != 0 {
		t.Fatalf("a bad call reached codex: %q", f.runs)
	}
}

func TestRerouteHandoffHandsOverOnce(t *testing.T) {
	f := newRerouteFixture(t)
	store := delivery.NewStore(f.dir)
	if err := store.Begin(delivery.Record{Session: 2, Source: f.item.Source, Harness: "Codex", Text: "please fix it"}); err != nil {
		t.Fatal(err)
	}
	other, _ := f.rs.Hold(heldItem("src-b", "another"), testOrigin)
	code, out, errOut := f.run(t, f.item.ID, "--offer", f.offer.ID, "--to", "1")
	if code != 0 {
		t.Fatalf("exit %d (%q %q)", code, out, errOut)
	}
	if len(f.runs) != 1 || f.homes[0] != "/h1" {
		t.Fatalf("runs %q homes %q, want one queue call in the target's home", f.runs, f.homes)
	}
	call := strings.Join(f.runs[0], "\x00")
	if !strings.Contains(call, "queue\x00--thread\x00thread-1\x00--message=") || !strings.Contains(call, "please fix it") {
		t.Fatalf("queue call %q", f.runs[0])
	}
	it := f.state(t)
	if it.State != delivery.RerouteDone || it.Payload.Text != "" || len(it.Attempts) != 1 || it.Attempts[0].Target.Thread != "thread-1" {
		t.Fatalf("after the handoff: %+v, want done, payload consumed, one attempt to thread-1", it)
	}
	// The origin's record says it went elsewhere, so its watcher lets it go.
	if rec, _ := store.Load(2, f.item.Source); rec.State != delivery.AdmissionConfirmed {
		t.Fatalf("origin record %s, want confirmed", rec.State)
	}
	// The other held reply is untouched.
	if b, err := f.rs.Load(other.ID); err != nil || b.State != delivery.RerouteHeld || b.Payload.Text != "another" {
		t.Fatalf("the other item: %+v %v", b, err)
	}
	// A repeated reply reports the known result and queues nothing.
	if code, out, _ := f.run(t, f.item.ID, "--offer", f.offer.ID, "--to", "1"); code != 0 || !strings.Contains(out, "already") || len(f.runs) != 1 {
		t.Fatalf("repeat: exit %d out %q runs %d", code, out, len(f.runs))
	}
}

func TestRerouteHandoffRefusesAStaleOrWrongTarget(t *testing.T) {
	for name, setup := range map[string]func(f *rerouteFixture, t *testing.T) []string{
		"superseded offer": func(f *rerouteFixture, t *testing.T) []string {
			f.rs.Offer(f.item.ID, []delivery.RerouteCandidate{f.target})
			return []string{f.item.ID, "--offer", f.offer.ID, "--to", "1"}
		},
		"target not offered": func(f *rerouteFixture, t *testing.T) []string {
			codexSessionFolder(t, f.dir, 3, "thread-3", "/h3")
			f.alive["thread-3"] = true
			return []string{f.item.ID, "--offer", f.offer.ID, "--to", "3"}
		},
		"recycled number": func(f *rerouteFixture, t *testing.T) []string {
			codexSessionFolder(t, f.dir, 1, "thread-new", "/h1")
			f.alive["thread-new"] = true
			return []string{f.item.ID, "--offer", f.offer.ID, "--to", "1"}
		},
		"changed home": func(f *rerouteFixture, t *testing.T) []string {
			codexSessionFolder(t, f.dir, 1, "thread-1", "/other-home")
			return []string{f.item.ID, "--offer", f.offer.ID, "--to", "1"}
		},
		"dead target": func(f *rerouteFixture, t *testing.T) []string {
			f.alive["thread-1"] = false
			return []string{f.item.ID, "--offer", f.offer.ID, "--to", "1"}
		},
		"unknown offer": func(f *rerouteFixture, t *testing.T) []string {
			return []string{f.item.ID, "--offer", "o-nothing", "--to", "1"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRerouteFixture(t)
			args := setup(f, t)
			before := len(f.state(t).Offers)
			if code, _, _ := f.run(t, args...); code == 0 {
				t.Fatal("passed")
			}
			if len(f.runs) != 0 {
				t.Fatalf("reached codex: %q", f.runs)
			}
			it := f.state(t)
			if it.State != delivery.RerouteHeld || it.Payload.Text == "" {
				t.Fatalf("item %+v, want it still held with its payload", it)
			}
			// A refused target is asked about again with the sessions alive now; a late or
			// unknown offer is only pointed at the offer that still counts.
			fresh := len(it.Offers) == before+1 && len(it.ActiveOffers()) == 1
			wantFresh := map[string]bool{"target not offered": true, "recycled number": true, "changed home": true}[name]
			if name == "dead target" {
				// Nothing is alive to offer it to, so the old offer stays.
				wantFresh = false
			}
			if fresh != wantFresh {
				t.Fatalf("offers %+v: fresh %v, want %v", it.Offers, fresh, wantFresh)
			}
		})
	}
}

func TestRerouteHandoffOutcomes(t *testing.T) {
	t.Run("refusal with exit 0 keeps it held", func(t *testing.T) {
		f := newRerouteFixture(t)
		f.answer = func() (string, error) { return "Error: failed to queue message: thread busy", nil }
		if code, _, _ := f.run(t, f.item.ID, "--offer", f.offer.ID, "--to", "1"); code == 0 {
			t.Fatal("a refusal passed")
		}
		if it := f.state(t); it.State != delivery.RerouteHeld || it.Payload.Text == "" {
			t.Fatalf("after a refusal: %+v, want held", it)
		}
	})
	t.Run("lost answer is uncertain and never retried", func(t *testing.T) {
		f := newRerouteFixture(t)
		f.answer = func() (string, error) { return "", errors.New("signal: killed") }
		if code, _, _ := f.run(t, f.item.ID, "--offer", f.offer.ID, "--to", "1"); code == 0 {
			t.Fatal("a lost answer passed")
		}
		if it := f.state(t); it.State != delivery.RerouteUncertain || it.Payload.Text == "" {
			t.Fatalf("after a lost answer: %+v, want uncertain with its payload", it)
		}
		if code, out, errOut := f.run(t, f.item.ID, "--offer", f.offer.ID, "--to", "1"); code == 0 || len(f.runs) != 1 || !strings.Contains(out+errOut, "walkie replies") {
			t.Fatalf("second try: exit %d runs %d (%q %q)", code, len(f.runs), out, errOut)
		}
	})
	t.Run("target dies during the call is uncertain", func(t *testing.T) {
		f := newRerouteFixture(t)
		f.answer = func() (string, error) { f.alive["thread-1"] = false; return "", nil }
		if code, _, _ := f.run(t, f.item.ID, "--offer", f.offer.ID, "--to", "1"); code == 0 {
			t.Fatal("passed with a dead target after the call")
		}
		if it := f.state(t); it.State != delivery.RerouteUncertain {
			t.Fatalf("after a failed post-check: %+v, want uncertain", it)
		}
	})
	t.Run("a held claim refuses a second reply", func(t *testing.T) {
		f := newRerouteFixture(t)
		release, err := delivery.NewStore(f.dir).Claim(f.item.Origin.Session, f.item.Source)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if code, _, _ := f.run(t, f.item.ID, "--offer", f.offer.ID, "--to", "1"); code == 0 || len(f.runs) != 0 {
			t.Fatalf("a claimed item was handed over: exit %d runs %d", code, len(f.runs))
		}
	})
}

func TestRerouteHandoffRecovery(t *testing.T) {
	f := newRerouteFixture(t)
	f.answer = func() (string, error) { return "", errors.New("timed out") }
	f.run(t, f.item.ID, "--offer", f.offer.ID, "--to", "1")

	// A retry warns about a duplicate and puts the item back to a choice, never to the origin.
	code, out, errOut := runTestCLI(t, f.dir, "replies", "2", "retry", f.item.Source)
	if code != 0 || !strings.Contains(out, "duplicate") {
		t.Fatalf("retry: exit %d (%q %q)", code, out, errOut)
	}
	if it := f.state(t); it.State != delivery.RerouteHeld || len(it.Attempts) != 1 {
		t.Fatalf("after retry: %+v, want held with its attempt history", it)
	}

	f.answer = func() (string, error) { return "", errors.New("timed out") }
	f.run(t, f.item.ID, "--offer", f.offer.ID, "--to", "1")
	if code, out, errOut := runTestCLI(t, f.dir, "replies", "2", "accepted", f.item.Source); code != 0 {
		t.Fatalf("accepted: exit %d (%q %q)", code, out, errOut)
	}
	if it := f.state(t); it.State != delivery.RerouteDone || len(it.Attempts) != 2 {
		t.Fatalf("after accepted: %+v, want done with both attempts", it)
	}
}

func TestRerouteHandoffSurvivesALostOutcomeWrite(t *testing.T) {
	// Codex took the reply but the result cannot be written: the attempt saved before the
	// call stays, so the reply is never lost and never sent again on its own.
	f := newRerouteFixture(t)
	f.answer = func() (string, error) {
		os.Chmod(f.rs.Dir, 0500)
		return "", nil
	}
	t.Cleanup(func() { os.Chmod(f.rs.Dir, 0700) })
	if code, _, _ := f.run(t, f.item.ID, "--offer", f.offer.ID, "--to", "1"); code == 0 {
		t.Fatal("a lost outcome write passed")
	}
	os.Chmod(f.rs.Dir, 0700)
	it := f.state(t)
	if it.State != delivery.RerouteAttempting || it.Payload.Text == "" || len(it.Attempts) != 1 {
		t.Fatalf("after a lost write: %+v, want the attempt on record with its payload", it)
	}
	if code, _, _ := f.run(t, f.item.ID, "--offer", f.offer.ID, "--to", "1"); code == 0 || len(f.runs) != 1 {
		t.Fatalf("an unsettled attempt was sent again: runs %d", len(f.runs))
	}
}

func TestRerouteHandoffRecoveryWaitsForTheClaim(t *testing.T) {
	f := newRerouteFixture(t)
	f.answer = func() (string, error) { return "", errors.New("timed out") }
	f.run(t, f.item.ID, "--offer", f.offer.ID, "--to", "1")
	release, err := delivery.NewStore(f.dir).Claim(f.item.Origin.Session, f.item.Source)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if code, _, _ := runTestCLI(t, f.dir, "replies", "2", "accepted", f.item.Source); code == 0 {
		t.Fatal("recovery ran while another process held the item")
	}
	if it := f.state(t); it.State != delivery.RerouteUncertain {
		t.Fatalf("state %s, want it untouched", it.State)
	}
}

func TestRerouteHandoffRefusesARepeatedFlag(t *testing.T) {
	f := newRerouteFixture(t)
	for _, args := range [][]string{
		{f.item.ID, "--offer", "", "--offer", f.offer.ID, "--to", "1"},
		{f.item.ID, "--to", "", "--to", "1", "--offer", f.offer.ID},
	} {
		if code, _, _ := runTestCLI(t, f.dir, append([]string{"reroute"}, args...)...); code != 2 {
			t.Errorf("args %q: exit %d, want 2", args, code)
		}
	}
}

func TestRerouteHandoffRecoverReheldsAnUnclearRecord(t *testing.T) {
	// A watcher cut off while holding the reply leaves its delivery record uncertain; settling
	// it says the reply is still held and marks the record held again, sending nothing.
	f := newRerouteFixture(t)
	store := delivery.NewStore(f.dir)
	if err := store.Begin(delivery.Record{Session: 2, Source: f.item.Source, Harness: "Codex", Text: "please fix it"}); err != nil {
		t.Fatal(err)
	}
	store.Mark(2, f.item.Source, delivery.AdmissionUncertain, "interrupted while submitting")
	code, out, errOut := runTestCLI(t, f.dir, "replies", "2", "retry", f.item.Source)
	if code != 0 || !strings.Contains(out, "held for another session") {
		t.Fatalf("exit %d (%q %q)", code, out, errOut)
	}
	if rec, _ := store.Load(2, f.item.Source); rec.State != delivery.AdmissionHeld {
		t.Fatalf("delivery record %s, want held", rec.State)
	}
	if len(f.runs) != 0 {
		t.Fatalf("settling sent something: %q", f.runs)
	}
}

func TestRerouteHandoffKeepsTheDeliveryRecordInStep(t *testing.T) {
	// The origin's delivery record follows every reroute outcome, so walkie replies and the
	// watcher see the same thing the reroute record says.
	f := newRerouteFixture(t)
	store := delivery.NewStore(f.dir)
	if err := store.Begin(delivery.Record{Session: 2, Source: f.item.Source, Harness: "Codex", Text: "please fix it"}); err != nil {
		t.Fatal(err)
	}
	store.Mark(2, f.item.Source, delivery.AdmissionHeld, "held for another session")
	f.answer = func() (string, error) { return "", errors.New("timed out") }
	f.run(t, f.item.ID, "--offer", f.offer.ID, "--to", "1")
	if rec, _ := store.Load(2, f.item.Source); rec.State != delivery.AdmissionUncertain {
		t.Fatalf("after an unclear handoff: %s, want uncertain", rec.State)
	}
	runTestCLI(t, f.dir, "replies", "2", "retry", f.item.Source)
	if rec, _ := store.Load(2, f.item.Source); rec.State != delivery.AdmissionHeld {
		t.Fatalf("after a retry: %s, want held", rec.State)
	}
	f.run(t, f.item.ID, "--offer", f.offer.ID, "--to", "1")
	runTestCLI(t, f.dir, "replies", "2", "accepted", f.item.Source)
	if rec, _ := store.Load(2, f.item.Source); rec.State != delivery.AdmissionConfirmed {
		t.Fatalf("after accepted: %s, want confirmed", rec.State)
	}
}

func heldItem(id, text string) delivery.Routed {
	return delivery.Routed{N: 2, Kind: "ORDER", ID: id, Time: time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC).Unix(), Text: text}
}

var testOrigin = delivery.RerouteOrigin{Session: 2, Thread: "thread-dead", Home: "/codex/home", Label: "old work"}
