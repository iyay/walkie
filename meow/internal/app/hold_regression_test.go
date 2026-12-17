package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/wire"

	"walkie/internal/delivery"
	"walkie/internal/permission"
	"walkie/internal/statedir"
)

func TestHoldRegressionLargeHeldReportCanReachHarness(t *testing.T) {
	s, wa, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	serveTest(t, s, dir)
	s.onMessage(wire.InMsg{Chat: g, ID: "hold", Text: "/hold"})
	for _, id := range []string{"a", "b", "c"} {
		s.onMessage(wire.InMsg{Chat: g, ID: id, Text: strings.Repeat("x", 12000), Forwarded: true})
	}
	s.onMessage(wire.InMsg{Chat: g, ID: "send", Text: "/send"})
	a := &fixtureAdapter{answers: []delivery.Admission{delivery.AdmissionConfirmed}}
	ok, n, err := watchOnce(t, dir, 1, a)
	wa.mu.Lock()
	notices := strings.Join(wa.sent, "\n")
	wa.mu.Unlock()
	h, _ := s.q.ReadHold(s.dir, g)
	t.Logf("confirmed=%v delivered=%d err=%v hold_active=%v pending=%d sent_confirmation=%v", ok, n, err, h.Active, len(h.Pending), strings.Contains(notices, "Sent 3"))
	if err != nil || !ok || n != 1 {
		t.Fatalf("valid three-message report never reaches harness")
	}
}
func TestHoldRegressionReboundGroupCannotSendToOldSession(t *testing.T) {
	s, _, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	s.onMessage(wire.InMsg{Chat: g, ID: "hold", Text: "/hold"})
	s.onMessage(wire.InMsg{Chat: g, ID: "report", Text: "private report"})
	os.WriteFile(filepath.Join(dir, "sessions", "1", "group"), []byte("another@g.us"), 0600)
	liveSession(t, dir, 2, g)
	s.onMessage(wire.InMsg{Chat: g, ID: "send", Text: "/send"})
	got := readQueue(t, dir, 1)
	t.Logf("session 1 queue=%+v; session 2 queue=%+v", got, readQueue(t, dir, 2))
	if len(got) != 0 {
		t.Fatal("report from current session 2 group reached former session 1")
	}
}
func TestHoldRegressionCaseInsensitiveResumeIsBlocked(t *testing.T) {
	s, _, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	s.onMessage(wire.InMsg{Chat: g, ID: "hold", Text: "/hold"})
	os.WriteFile(filepath.Join(dir, "sessions", "1", "stop"), []byte("paused"), 0600)
	s.onMessage(wire.InMsg{Chat: g, ID: "resume", Text: "Resume"})
	s.onMessage(wire.InMsg{Chat: g, ID: "send", Text: "/send"})
	got := readQueue(t, dir, 1)
	if len(got) != 0 {
		t.Fatalf("session control bundled into order: %+v", got)
	}
}

func TestHoldRegressionHoldReactionRespectsCurrentWorkspaceBinding(t *testing.T) {
	s, _, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	s.onMessage(wire.InMsg{Chat: g, ID: "hold", Text: "/hold"})
	s.onMessage(wire.InMsg{Chat: g, ID: "report", Text: "private report"})
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "workspace"), []byte("removed-workspace"), 0600); err != nil {
		t.Fatal(err)
	}
	st := delivery.ReadSessions(dir, time.Now())
	if got := delivery.Route(st, wire.InMsg{Chat: g, ID: "control", Text: "/send"}); len(got) != 0 {
		t.Fatalf("bad fixture, text remains authorized: %+v", got)
	}
	s.onReaction(wire.InMsg{Chat: g, ID: "reaction", Target: "report", Text: "👍"})
	if got := readQueue(t, dir, 1); len(got) != 0 {
		t.Fatalf("reaction bypassed invalid workspace binding: %d package", len(got))
	}
}

func TestHoldRegressionVoiceExpansionKeepsAudioAndExplainsLimit(t *testing.T) {
	_, fake := mediaTest(t)
	fake.out = strings.Repeat("voice transcript ", 100000)
	_, _, dir, item := watchTestSession(t, "")
	voice := filepath.Join(dir, "media", "voice.opus")
	os.MkdirAll(filepath.Dir(voice), 0700)
	os.WriteFile(voice, []byte("voice"), 0600)
	statedir.WriteFile(filepath.Join(dir, "transcriber"), "test-transcriber\n")
	item.Members = []delivery.Routed{{Kind: "REFERENCE", ID: "voice", Text: "[voice " + voice + "]", Forwarded: true}}
	data, _ := json.Marshal(item)
	os.WriteFile(filepath.Join(dir, "sessions", "1", "queue.jsonl"), append(data, '\n'), 0600)
	a := &fixtureAdapter{answers: []delivery.Admission{delivery.AdmissionConfirmed}}
	ok, n, err := watchOnce(t, dir, 1, a)
	if err != nil || !ok || n != 1 {
		t.Fatalf("oversized transcript blocked audio package: %v %d %v", ok, n, err)
	}
	rec, err := delivery.NewStore(dir).Load(1, item.ID)
	if err != nil || !strings.Contains(rec.Text, voice) || !strings.Contains(rec.Text, "transcript failed: package transcript limit") {
		t.Fatalf("missing audio or transcript error: %v", err)
	}
}

func TestHoldRegressionPackageLimitsKeepOrdinaryRecordsBounded(t *testing.T) {
	s, _, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	serveTest(t, s, dir)
	s.onMessage(wire.InMsg{Chat: g, ID: "hold", Text: "/hold"})
	// Three messages of 40 KB make a package of about 120 KB, past MaxRecordBytes (64 KiB).
	for _, id := range []string{"a", "b", "c"} {
		s.onMessage(wire.InMsg{Chat: g, ID: id, Text: strings.Repeat("line\n", 8000), Forwarded: true})
	}
	s.onMessage(wire.InMsg{Chat: g, ID: "send", Text: "/send"})
	a := &fixtureAdapter{answers: []delivery.Admission{delivery.AdmissionConfirmed}}
	ok, n, err := watchOnce(t, dir, 1, a)
	if err != nil || !ok || n != 1 {
		t.Fatalf("bounded large package: %v %d %v", ok, n, err)
	}
	store := delivery.NewStore(dir)
	rec := delivery.Record{Session: 1, Source: "ordinary", Text: strings.Repeat("x", delivery.MaxRecordBytes+1)}
	if err := store.Save(rec); err == nil {
		t.Fatal("package support removed ordinary record limit")
	}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(store.Path(1, "ordinary"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(1, "ordinary"); err == nil {
		t.Fatal("oversized ordinary record loaded")
	}
}

func TestHoldRegressionInvalidBindingHoldCannotApprovePermission(t *testing.T) {
	s, _, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	s.onMessage(wire.InMsg{Chat: g, ID: "hold", Text: "/hold"})
	ch := make(chan string, 1)
	s.perms.Open[permission.PermKey{N: 1, ID: "prompt"}] = ch
	os.WriteFile(filepath.Join(dir, "sessions", "1", "workspace"), []byte("removed-workspace"), 0600)
	s.onMessage(wire.InMsg{Chat: g, ID: "held-owner-message", Text: "allow", Quoted: "prompt"})
	select {
	case got := <-ch:
		t.Fatalf("hold bypassed and permission answered %q under invalid binding", got)
	default:
	}
}
