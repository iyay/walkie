package app

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/watching"
	"walkie/internal/wire"
)

// waitPushes waits until the push server holds want pushes, or fails.
func waitPushes(t *testing.T, n *noticeServer, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(n.got()) < want {
		if time.Now().After(deadline) {
			t.Fatalf("pushes %+v, want %d", n.got(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A direct send that WhatsApp did not answer in time may be on the phone. Its push still goes,
// so a question is not lost; the unread mark is skipped, since the message may not exist.
func TestADirectSendWithNoAnswerInTimeStillPushes(t *testing.T) {
	s, wa, dir, _ := sendTestSession(t)
	n := pushTo(t, dir)
	group := strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
	wa.mu.Lock()
	wa.hang = true
	wa.mu.Unlock()
	// A short deadline acts out WhatsApp taking too long.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	req := wire.Request{Cmd: "send", To: group, Text: "which one?", Unread: true, Parts: map[string]string{"ask": "1"},
		Push: &wire.PushRequest{Title: "Session 1", Note: "which one?", High: true}}
	resp := s.sendMessage(ctx, req, delivery.ReadSessions(dir, time.Now()), group, "M2", 1, nil, false)
	if resp.OK || resp.ID == "" || resp.AfterAnswer == nil {
		t.Fatalf("answer %+v, want an unclear result that still carries its push", resp)
	}
	resp.AfterAnswer()
	if got := n.got(); len(got) != 1 || got[0].body != "which one?" {
		t.Fatalf("pushes %+v, want the question's push", got)
	}
	select {
	case m := <-wa.marks:
		t.Fatalf("unread mark %q after an unclear send, want none", m)
	default:
	}
}

// When the daemon says a send may have gone out, it posts the push itself. The sender must not
// push a second time, or the phone rings twice for one message.
func TestTheSenderDoesNotPushAgainAfterAnUnclearSend(t *testing.T) {
	noPushEnv(t)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	n := newNoticeServer(t)
	unclear := daemonapi.Response{ID: "3EB0BBBB", Error: "no answer from WhatsApp in time; the message may have gone out"}
	dir := servePlain(t, &plainDaemon{answer: func(r wire.Request) daemonapi.Response {
		if r.Cmd == "send" {
			return unclear
		}
		return daemonapi.Response{OK: true, Status: "linked"}
	}})
	os.MkdirAll(filepath.Join(dir, "sessions", "1"), 0o700)
	os.WriteFile(filepath.Join(dir, "sessions", "1", "group"), []byte("120363000000000001@g.us\n"), 0o600)
	topicState(t, dir, "walkie-abc")
	os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(n.URL+"\n"), 0o600)
	runTestCLI(t, dir, "send", "1", "--notify-emergency", "the watcher stopped")
	c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
	watching.SendNotice(&c.Env, 1, "a walkie notice", false)
	if got := n.got(); len(got) != 0 {
		t.Fatalf("the sender pushed %+v after an unclear send, want none", got)
	}
}
