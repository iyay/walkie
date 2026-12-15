package app

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/outbound"
	"walkie/internal/statedir"
)

// rerouteWatchFixture is a daemon with two Codex sessions: #1, whose thread may be dead, with
// one queued reply, and #2, another Codex session that may be live.
type rerouteWatchFixture struct {
	s      *server
	wa     *fakeWA
	dir    string
	record string
	alive  map[string]bool
}

func newRerouteWatchFixture(t *testing.T) *rerouteWatchFixture {
	t.Helper()
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	f := &rerouteWatchFixture{s: s, wa: wa, dir: dir, alive: map[string]bool{}}
	// Each thread gets its own session, so a start never stops at an offer to reuse another.
	for _, th := range []string{"thread-1", "thread-2"} {
		t.Setenv("CODEX_HOME", "/codex/"+th)
		if code, out, errOut := runTestCLI(t, dir, "start", "--harness", "Codex", "--harness-id", th, "--new", "work "+th); code != 0 {
			t.Fatalf("start %s: exit %d (%q %q)", th, code, out, errOut)
		}
	}
	// A fake codex records every queue call, so a test sees whether anything was handed over.
	bin := t.TempDir()
	f.record = filepath.Join(bin, "calls")
	// One line per call, even for a message with line breaks.
	script := "#!/bin/sh\nprintf '%s' \"$*\" | tr '\\n' ' ' >> '" + f.record + "'\necho >> '" + f.record + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	old := outbound.RerouteAlive
	outbound.RerouteAlive = func(home, thread string) (bool, error) { return f.alive[thread], nil }
	t.Cleanup(func() { outbound.RerouteAlive = old })
	s.q.Append(s.dir, delivery.Routed{N: 1, Kind: "ORDER", ID: "item-1", Time: time.Now().Unix(), Text: "please deploy the fix"})
	return f
}

func (f *rerouteWatchFixture) calls(t *testing.T) []string {
	t.Helper()
	data, _ := os.ReadFile(f.record)
	if strings.TrimSpace(string(data)) == "" {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestRerouteWatchHoldsADeadOriginsReply(t *testing.T) {
	f := newRerouteWatchFixture(t)
	f.alive["thread-2"] = true
	code, out, errOut := runTestCLI(t, f.dir, "watch", "1")
	if code != 1 {
		t.Fatalf("watch: exit %d (%q %q), want 1 for a held reply", code, out, errOut)
	}
	if calls := f.calls(t); len(calls) != 0 {
		t.Fatalf("a dead thread was queued to: %q", calls)
	}
	it, err := delivery.NewRerouteStore(f.dir).Load("item-1")
	if err != nil || it.State != delivery.RerouteHeld || it.Origin.Thread != "thread-1" || it.Payload.Text != "please deploy the fix" {
		t.Fatalf("held record %+v %v", it, err)
	}
	if len(it.Offers) != 1 || len(it.Offers[0].Candidates) != 1 || it.Offers[0].Candidates[0].Thread != "thread-2" || it.Offers[0].Notice == "" {
		t.Fatalf("offer %+v, want session #2 offered and the notice bound", it.Offers)
	}
	// The notice went to session #2's group and names the item and the offer.
	group2 := strings.TrimSpace(readSessionFile(t, f.dir, 2, "group"))
	notice := ""
	for _, s := range f.wa.sent {
		if strings.HasPrefix(s, "text "+group2+" ") {
			notice = s
		}
	}
	if !strings.Contains(notice, "item-1") || !strings.Contains(notice, it.Offers[0].ID) {
		t.Fatalf("notice %q, want it in session #2's group naming the item and offer", notice)
	}
	if q := queuedIDs(t, f.dir); len(q) != 1 {
		t.Fatalf("queue %q: a held reply must stay queued", q)
	}

	// A restarted watcher keeps it held: no second offer, no notice, no queue to the origin.
	sent := len(f.wa.sent)
	if code, _, _ := runTestCLI(t, f.dir, "watch", "1"); code != 1 {
		t.Fatalf("restart: exit %d, want 1", code)
	}
	again, _ := delivery.NewRerouteStore(f.dir).Load("item-1")
	if len(again.Offers) != 1 || len(f.wa.sent) != sent || len(f.calls(t)) != 0 {
		t.Fatalf("restart: offers %d sends %d calls %q", len(again.Offers), len(f.wa.sent)-sent, f.calls(t))
	}

	// Once the reply was moved, the origin's queue lets it go without queueing it again.
	done := again
	done.State = delivery.RerouteDone
	if err := delivery.NewRerouteStore(f.dir).Save(done); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runTestCLI(t, f.dir, "watch", "1"); code != 0 {
		t.Fatalf("after the move: exit %d (%q %q)", code, out, errOut)
	}
	if q := queuedIDs(t, f.dir); len(q) != 0 || len(f.calls(t)) != 0 {
		t.Fatalf("after the move: queue %q calls %q", q, f.calls(t))
	}
}

func TestRerouteWatchLiveOriginQueuesAsBefore(t *testing.T) {
	f := newRerouteWatchFixture(t)
	f.alive["thread-1"] = true
	f.alive["thread-2"] = true
	if code, out, errOut := runTestCLI(t, f.dir, "watch", "1"); code != 0 {
		t.Fatalf("watch: exit %d (%q %q)", code, out, errOut)
	}
	if calls := f.calls(t); len(calls) != 1 || !strings.Contains(calls[0], "--thread thread-1") {
		t.Fatalf("calls %q, want one queue to the live origin", calls)
	}
	if _, err := delivery.NewRerouteStore(f.dir).Load("item-1"); err == nil {
		t.Fatal("a live origin's reply was held")
	}
}

func TestRerouteWatchNoLiveSessionQueuesToTheOriginOnce(t *testing.T) {
	f := newRerouteWatchFixture(t)
	if code, out, errOut := runTestCLI(t, f.dir, "watch", "1"); code != 0 {
		t.Fatalf("watch: exit %d (%q %q)", code, out, errOut)
	}
	if calls := f.calls(t); len(calls) != 1 || !strings.Contains(calls[0], "--thread thread-1") {
		t.Fatalf("calls %q, want the one fallback queue to the origin", calls)
	}
	if _, err := delivery.NewRerouteStore(f.dir).Load("item-1"); err == nil {
		t.Fatal("a reply with nowhere else to go was also offered")
	}
}

func TestRerouteWatchNoticeFailureKeepsTheReply(t *testing.T) {
	f := newRerouteWatchFixture(t)
	f.alive["thread-2"] = true
	// Session #2 lost its group, so the notice cannot go out.
	if err := os.Remove(filepath.Join(f.dir, "sessions", "2", "group")); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTestCLI(t, f.dir, "watch", "1")
	if code == 0 {
		t.Fatalf("a failed notice passed (%q %q)", out, errOut)
	}
	if it, err := delivery.NewRerouteStore(f.dir).Load("item-1"); err != nil || it.State != delivery.RerouteHeld || it.Payload.Text == "" {
		t.Fatalf("after a failed notice: %+v %v, want the reply held", it, err)
	}
	if q := queuedIDs(t, f.dir); len(q) != 1 || len(f.calls(t)) != 0 {
		t.Fatalf("after a failed notice: queue %q calls %q", q, f.calls(t))
	}
}

func TestRerouteWatchAHeldReplyIsOfferedAgain(t *testing.T) {
	// #2 was offered, then stopped, and #1 came back. A choice of #2 is refused with a fresh
	// offer of the sessions live now, the revived origin included, so the reply can still go.
	f := newRerouteWatchFixture(t)
	f.alive["thread-2"] = true
	runTestCLI(t, f.dir, "watch", "1")
	rs := delivery.NewRerouteStore(f.dir)
	first, _ := rs.Load("item-1")
	f.alive["thread-2"] = false
	f.alive["thread-1"] = true
	code, out, errOut := runTestCLI(t, f.dir, "reroute", "item-1", "--offer", first.Offers[0].ID, "--to", "2")
	if code == 0 {
		t.Fatalf("a stopped target passed (%q %q)", out, errOut)
	}
	it, _ := rs.Load("item-1")
	offers := it.ActiveOffers()
	if len(offers) != 1 || offers[0].ID == first.Offers[0].ID || offers[0].Notice == "" {
		t.Fatalf("offers %+v, want one fresh offer with its notice", it.Offers)
	}
	if len(offers[0].Candidates) != 1 || offers[0].Candidates[0].Session != 1 {
		t.Fatalf("fresh offer %+v, want the revived origin #1", offers[0].Candidates)
	}
	if !strings.Contains(out+errOut, offers[0].ID) {
		t.Fatalf("output %q %q must name the fresh offer", out, errOut)
	}
	// The old offer still cannot be used, and the fresh one hands it over.
	if code, _, _ := runTestCLI(t, f.dir, "reroute", "item-1", "--offer", first.Offers[0].ID, "--to", "1"); code == 0 {
		t.Fatal("the superseded offer was used")
	}
	if code, out, errOut := runTestCLI(t, f.dir, "reroute", "item-1", "--offer", offers[0].ID, "--to", "1"); code != 0 {
		t.Fatalf("fresh offer: exit %d (%q %q)", code, out, errOut)
	}
	// The origin's watcher finishes the queue, then keeps waiting since nothing new came; the
	// stop flag ends it.
	done := make(chan int, 1)
	go func() {
		code, _, _ := runTestCLI(t, f.dir, "watch", "1")
		done <- code
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(queuedIDs(t, f.dir)) != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	// The stop flag goes down first, so a failed check below never leaves the watcher running.
	os.WriteFile(filepath.Join(f.dir, "sessions", "1", "stop"), nil, 0600)
	if q := queuedIDs(t, f.dir); len(q) != 0 {
		<-done
		t.Fatalf("after the move the origin's queue still holds %q", q)
	}
	if code := <-done; code != 0 {
		t.Fatalf("after the move the origin's watcher: exit %d", code)
	}
}

func TestRerouteWatchAnItemWithNoOfferIsOfferedAgain(t *testing.T) {
	f := newRerouteWatchFixture(t)
	f.alive["thread-2"] = true
	rs := delivery.NewRerouteStore(f.dir)
	// A hold whose offer was never saved.
	if _, err := rs.Hold(delivery.Routed{N: 1, Kind: "ORDER", ID: "item-1", Text: "please deploy the fix"}, delivery.RerouteOrigin{Session: 1, Thread: "thread-1"}); err != nil {
		t.Fatal(err)
	}
	runTestCLI(t, f.dir, "watch", "1")
	it, _ := rs.Load("item-1")
	if len(it.ActiveOffers()) != 1 || it.ActiveOffers()[0].Notice == "" {
		t.Fatalf("offers %+v, want one offer with a notice", it.Offers)
	}
}

func TestRerouteWatchUnboundOriginQueuesAsBefore(t *testing.T) {
	// A session from before homes were recorded cannot be checked, so it is not treated as
	// dead: its reply is queued to its own thread, as it always was.
	f := newRerouteWatchFixture(t)
	f.alive["thread-2"] = true
	if err := os.Remove(filepath.Join(f.dir, "sessions", "1", "codex-home")); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runTestCLI(t, f.dir, "watch", "1"); code != 0 {
		t.Fatalf("watch: exit %d (%q %q)", code, out, errOut)
	}
	if calls := f.calls(t); len(calls) != 1 || !strings.Contains(calls[0], "--thread thread-1") {
		t.Fatalf("calls %q, want one queue to its own thread", calls)
	}
	if _, err := delivery.NewRerouteStore(f.dir).Load("item-1"); err == nil {
		t.Fatal("an unbound origin's reply was held")
	}
}

func TestRerouteWatchResendsAFailedNotice(t *testing.T) {
	// The notice could not go out; once a live session can take it, the same offer is asked
	// about again, with no second offer.
	f := newRerouteWatchFixture(t)
	f.alive["thread-2"] = true
	group := filepath.Join(f.dir, "sessions", "2", "group")
	saved, _ := os.ReadFile(group)
	os.Remove(group)
	runTestCLI(t, f.dir, "watch", "1")
	rs := delivery.NewRerouteStore(f.dir)
	it, _ := rs.Load("item-1")
	if len(it.Offers) != 1 || it.Offers[0].Notice != "" {
		t.Fatalf("offers %+v, want one offer with no notice yet", it.Offers)
	}
	os.WriteFile(group, saved, 0600)
	runTestCLI(t, f.dir, "watch", "1")
	it, _ = rs.Load("item-1")
	if len(it.Offers) != 1 || it.Offers[0].Notice == "" {
		t.Fatalf("offers %+v, want the same offer, now with its notice", it.Offers)
	}
}

func TestRerouteWatchSkipsALiveSessionWithNoGroup(t *testing.T) {
	// The newest live session lost its group; the notice goes to a live session that has one.
	f := newRerouteWatchFixture(t)
	t.Setenv("CODEX_HOME", "/codex/thread-3")
	if code, _, _ := runTestCLI(t, f.dir, "start", "--harness", "Codex", "--harness-id", "thread-3", "--new", "work three"); code != 0 {
		t.Fatal("start #3 failed")
	}
	f.alive["thread-2"], f.alive["thread-3"] = true, true
	os.Remove(filepath.Join(f.dir, "sessions", "3", "group"))
	// #3 is the newest seen, so only the group check sends the notice to #2.
	later := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	os.WriteFile(filepath.Join(f.dir, "sessions", "3", "seen"), []byte(later+"\n"), 0600)
	runTestCLI(t, f.dir, "watch", "1")
	it, _ := delivery.NewRerouteStore(f.dir).Load("item-1")
	group2 := strings.TrimSpace(readSessionFile(t, f.dir, 2, "group"))
	if len(it.Offers) != 1 || it.Offers[0].Notice == "" || !strings.Contains(strings.Join(f.wa.sent, "\n"), "text "+group2+" ") {
		t.Fatalf("offers %+v, want the notice in session #2's group", it.Offers)
	}
}

func TestRerouteWatchOffersAgainWhenEveryCandidateStopped(t *testing.T) {
	f := newRerouteWatchFixture(t)
	f.alive["thread-2"] = true
	runTestCLI(t, f.dir, "watch", "1")
	t.Setenv("CODEX_HOME", "/codex/thread-3")
	if code, _, _ := runTestCLI(t, f.dir, "start", "--harness", "Codex", "--harness-id", "thread-3", "--new", "work three"); code != 0 {
		t.Fatal("start #3 failed")
	}
	f.alive["thread-2"], f.alive["thread-3"] = false, true
	runTestCLI(t, f.dir, "watch", "1")
	it, _ := delivery.NewRerouteStore(f.dir).Load("item-1")
	active := it.ActiveOffers()
	if len(it.Offers) != 2 || len(active) != 1 || active[0].Candidates[0].Session != 3 || active[0].Notice == "" {
		t.Fatalf("offers %+v, want a fresh offer of #3 with its notice", it.Offers)
	}
	// While a candidate of the current offer is alive, nothing new is offered.
	runTestCLI(t, f.dir, "watch", "1")
	if again, _ := delivery.NewRerouteStore(f.dir).Load("item-1"); len(again.Offers) != 2 {
		t.Fatalf("a live offer was replaced: %d offers", len(again.Offers))
	}
}

// TestRerouteKeepsTheRecordText checks that a held reply carries the text the watcher built for
// it, so a voice note keeps its transcript and a plain message stays as it was.
func TestRerouteKeepsTheRecordText(t *testing.T) {
	f := newRerouteWatchFixture(t)
	f.alive["thread-2"] = true
	if err := os.MkdirAll(filepath.Join(f.dir, "media"), 0700); err != nil {
		t.Fatal(err)
	}
	note := filepath.Join(f.dir, "media", "note.opus")
	if err := statedir.WriteFile(note, "audio"); err != nil {
		t.Fatal(err)
	}
	fakeVoiceTranscriber(t, f.dir, "ship it\n", nil)
	f.s.q.Append(f.s.dir, delivery.Routed{N: 1, Kind: "ORDER", ID: "item-2", Time: time.Now().Unix(), Text: "[voice " + note + "]"})
	if code, out, errOut := runTestCLI(t, f.dir, "watch", "1"); code != 1 {
		t.Fatalf("watch: exit %d (%q %q), want 1 for a held reply", code, out, errOut)
	}
	store := delivery.NewRerouteStore(f.dir)
	voice, err := store.Load("item-2")
	want := "[voice " + note + "] transcript: ship it"
	if err != nil || voice.Payload.Text != want {
		t.Fatalf("voice payload %+v %v, want text %q", voice.Payload, err, want)
	}
	if len(voice.Offers) != 1 || voice.Offers[0].Notice == "" {
		t.Fatalf("voice offers %+v, want one offer with its notice bound", voice.Offers)
	}
	group2 := strings.TrimSpace(readSessionFile(t, f.dir, 2, "group"))
	found := false
	for _, s := range f.wa.sent {
		if strings.HasPrefix(s, "text "+group2+" ") && strings.Contains(s, "transcript: ship it") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no notice held the transcript: %q", f.wa.sent)
	}
	plain, err := store.Load("item-1")
	if err != nil || plain.Payload.Text != "please deploy the fix" {
		t.Fatalf("plain payload %+v %v, want the text unchanged", plain.Payload, err)
	}
}
