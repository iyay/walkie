package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/outbound"
	"walkie/internal/statedir"
	"walkie/internal/watching"
	"walkie/internal/wire"
)

// Group A's only queued item waits for a future retry time, so it cannot go now. It must not
// hold back group B; a first item that is ready, or a group being cleared, still does.
func TestOthersWaitCountsOnlyAReadyFirstItem(t *testing.T) {
	cases := []struct {
		name string
		item func(now time.Time) delivery.OutboxItem
		clr  bool
		wait bool
	}{
		{"ready", func(now time.Time) delivery.OutboxItem { return delivery.OutboxItem{} }, false, true},
		{"waiting on a future time", func(now time.Time) delivery.OutboxItem { return delivery.OutboxItem{NotBefore: now.Add(time.Hour)} }, false, false},
		{"clearing", func(now time.Time) delivery.OutboxItem { return delivery.OutboxItem{} }, true, false},
		{"none", nil, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := newTestServer(t)
			a, b := makeGroup(t, s, "A"), makeGroup(t, s, "B")
			now := time.Now()
			if tc.item != nil {
				it := tc.item(now)
				it.ID, it.Kind, it.Req, it.Queued = "q1", "text", wire.Request{Cmd: "send", To: a, Text: "x"}, now
				if _, err := s.out.Add(it); err != nil {
					t.Fatal(err)
				}
			}
			if tc.clr {
				s.markClearing(a)
			}
			if got := s.othersWait(now, b); got != tc.wait {
				t.Fatalf("othersWait = %v, want %v", got, tc.wait)
			}
		})
	}
}

// A send whose id cannot be registered never went out, so its slot comes back.
func TestUnregisteredSendGivesItsSlotBack(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	d := doctorSession(t, s, dir, 1)
	group := strings.TrimSpace(statedir.SessionFile(d, "group"))
	// sent-ids is a folder, so the id cannot be appended.
	os.Remove(filepath.Join(d, "sent-ids"))
	if err := os.Mkdir(filepath.Join(d, "sent-ids"), 0o700); err != nil {
		t.Fatal(err)
	}
	before := len(s.limit.Sent)
	r := s.handle(wire.Request{Cmd: "send", To: group, Text: "hi"})
	if r.OK || !strings.Contains(r.Error, "cannot register") {
		t.Fatalf("answer %+v", r)
	}
	if len(s.limit.Sent) != before {
		t.Fatalf("slots %d, want %d: the slot was kept", len(s.limit.Sent), before)
	}
}

// An item that moves to failed/ keeps everything but the push token.
func TestFailedItemHoldsNoToken(t *testing.T) {
	s, _, _ := newTestServer(t)
	a := makeGroup(t, s, "A")
	it, err := s.out.Add(delivery.OutboxItem{ID: "q1", Kind: "text", Queued: time.Now(), Req: wire.Request{Cmd: "send", To: a, Text: "keep me", Push: &wire.PushRequest{Note: "n", Token: "tk_secret_value"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.out.Fail(it); err != nil {
		t.Fatal(err)
	}
	dir, _ := s.out.GroupDir(a)
	data, err := os.ReadFile(filepath.Join(dir, delivery.FailedDir, delivery.ItemName(it)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "tk_secret_value") || !strings.Contains(string(data), "keep me") {
		t.Fatalf("failed item %s", data)
	}
}

// closingDaemon is a socket that reads one request and closes without an answer.
func closingDaemon(t *testing.T, dir string) {
	t.Helper()
	ln := listenUnix(t, filepath.Join(dir, "meow.sock"))
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 4096)
			conn.Read(buf)
			conn.Close()
		}
	}()
}

// No socket and a daemon that read the request and never answered are told apart: the first
// sent nothing, the second may have sent the message.
func TestAskTextTellsNoAnswerFromNoDaemon(t *testing.T) {
	_, _, dir := newTestServer(t)
	c := &cli{Env: clienv.Env{Dir: dir, Out: &strings.Builder{}, Err: &strings.Builder{}}}
	if _, why := c.AskText(wire.Request{Cmd: "send", To: "g"}); why != "walkie daemon is not running" {
		t.Fatalf("no socket: %q", why)
	}
	closingDaemon(t, dir)
	_, why := c.AskText(wire.Request{Cmd: "send", To: "g"})
	if !strings.Contains(why, "no answer from the walkie daemon") || !strings.Contains(why, "do not send it again") {
		t.Fatalf("closed while reading: %q", why)
	}
	var out strings.Builder
	c.Out = &out
	code, _, sent := outbound.SendToGroup(&c.Env, outbound.SendOptions{N: 1, Text: "hi"}, statedir.SessionDir(dir, 1), "g")
	// No push went out from the daemon, so this is not outbound.MaybeSent: a caller still pushes.
	if code != 1 || strings.Contains(out.String(), "NOT SENT") || sent == outbound.MaybeSent {
		t.Fatalf("send: code %d out %q why %q", code, out.String(), sent)
	}
}

// The done mark is saved only after the answer went out or was queued.
func TestDoneMarkOnlyAfterTheAnswerWent(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	d := doctorSession(t, s, dir, 1)
	mark := func() string { return strings.TrimSpace(statedir.SessionFile(d, "status-mark")) }
	if code, _, _ := runTestCLI(t, dir, "send", "1", "--done", "finished"); code != 0 || mark() != "✅" {
		t.Fatalf("sent: code %d mark %q", code, mark())
	}
	os.Remove(filepath.Join(d, "status-mark"))
	// WhatsApp refuses the text, so the answer is NOT SENT.
	wa.sendErr = errors.New("refused")
	code, out, _ := runTestCLI(t, dir, "send", "1", "--done", "finished")
	if code == 0 || !strings.Contains(out, "NOT SENT") {
		t.Fatalf("want NOT SENT, got %d %q", code, out)
	}
	if m := mark(); m == "✅" {
		t.Fatalf("a NOT SENT answer left the done mark")
	}
}

// The watcher's loud notice still pushes when the daemon read it and never answered.
func TestNoticePushesWhenTheDaemonNeverAnswers(t *testing.T) {
	_, _, dir := newTestServer(t)
	d := statedir.SessionDir(dir, 1)
	os.MkdirAll(d, 0o700)
	statedir.WriteFile(filepath.Join(d, "group"), "120363000000000001@g.us\n")
	n := pushTo(t, dir)
	closingDaemon(t, dir)
	c := &cli{Env: clienv.Env{Dir: dir, Out: &strings.Builder{}, Err: &strings.Builder{}}}
	watching.SendNotice(&c.Env, 1, "stopped", true)
	if got := n.got(); len(got) != 1 {
		t.Fatalf("pushes %d, want 1", len(got))
	}
}
