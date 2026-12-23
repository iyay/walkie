package app

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/outbound"
	"walkie/internal/wire"
)

// Every way a send can be given up, for an item that can hold secrets: nothing of it stays on
// disk, and the push neither shows it nor says that it is kept.
func TestOutboxForgetsAPrivateItem(t *testing.T) {
	const secret = "s3cret"
	refuse := func(s *server, wa *fakeWA) {
		wa.mu.Lock()
		wa.sendErr = errors.New("refused")
		wa.mu.Unlock()
		for try := range outboxTries {
			s.sendNext(time.Now().Add(time.Duration(try) * time.Hour))
		}
	}
	noAnswer := func(s *server, wa *fakeWA) {
		wa.mu.Lock()
		wa.hang = true
		wa.mu.Unlock()
		s.sendNext(time.Now())
	}
	for _, tc := range []struct {
		name  string
		group string // a group walkie does not own, or empty for the session's own
		end   func(s *server, wa *fakeWA)
		push  string
	}{
		{name: "refused three times", end: refuse, push: "The result of a command could not be sent: "},
		{name: "no answer in time", end: noAnswer, push: "The result of a command may not have arrived; check the chat."},
		{name: "the group is gone", group: "120363000000000299@g.us", end: func(s *server, _ *fakeWA) { s.sendNext(time.Now()) }, push: "The result of a command could not be sent: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir, _ := sendTestSession(t)
			n := pushTo(t, dir)
			old := outboxSendTimeout
			outboxSendTimeout = 10 * time.Millisecond
			t.Cleanup(func() { outboxSendTimeout = old })
			group := tc.group
			if group == "" {
				group = strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
			}
			if _, err := s.out.Add(delivery.OutboxItem{ID: "P1", Kind: delivery.OutboxText, Req: wire.Request{Cmd: "send", To: group, Text: secret, Parts: map[string]string{delivery.PrivatePart: "1"}}, Queued: time.Now()}); err != nil {
				t.Fatal(err)
			}
			log := captureStderr(t, func() { tc.end(s, wa); s.posts.Wait() })
			if s.out.Count(group) != 0 {
				t.Fatal("the item still waits")
			}
			if strings.Contains(log, secret) {
				t.Fatalf("the log holds it: %s", log)
			}
			noFileHolds(t, dir, secret)
			got := n.got()
			if len(got) != 1 || !strings.HasPrefix(got[0].body, tc.push) || strings.Contains(got[0].body, "kept") {
				t.Fatalf("pushes %+v, want one that starts with %q", got, tc.push)
			}
		})
	}
	// A parked group and a chat /new clears set their items aside in one go, with no push.
	t.Run("the whole group is set aside", func(t *testing.T) {
		s, _, dir, _ := sendTestSession(t)
		group := strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
		if _, err := s.out.Add(delivery.OutboxItem{ID: "P1", Kind: delivery.OutboxText, Req: wire.Request{Cmd: "send", To: group, Text: secret, Parts: map[string]string{delivery.PrivatePart: "1"}}, Queued: time.Now()}); err != nil {
			t.Fatal(err)
		}
		outbound.SetAsideGroup(s.dir, &s.orders, s.out, 1, group, "its group was parked")
		noFileHolds(t, dir, secret)
	})
}

// noFileHolds fails when a file under dir holds text.
func noFileHolds(t *testing.T, dir, text string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if strings.Contains(string(data), text) {
			t.Errorf("%s holds %q", path, text)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
