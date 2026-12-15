package app

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"walkie/internal/push"
	"walkie/internal/wire"

	"walkie/internal/daemonapi"
	"walkie/internal/statedir"
)

// notifyRig is a state folder with a push topic, two sessions (a worker and the dispatcher
// channel), and a daemon that answers every send.
func notifyRig(t *testing.T) (*noticeServer, string) {
	t.Helper()
	n := newNoticeServer(t)
	noPushEnv(t)
	t.Setenv("WALKIE_NTFY_URL", n.URL)
	d := &plainDaemon{status: daemonapi.Response{OK: true, Status: "linked", Parts: map[string]string{"group_create": "1"}}}
	// Like the daemon, it posts the finished push a delivered send carries.
	base := &plainDaemon{status: d.status}
	var dir string
	d.answer = func(r wire.Request) daemonapi.Response {
		resp := base.reply(r)
		if r.Cmd == "send" && resp.OK && r.Push != nil {
			push.Ntfy(dir, r.Push.Title, r.Push.Note, r.Push.Click, r.Push.High)
		}
		return resp
	}
	dir = servePlain(t, d)
	topicState(t, dir, "topic")
	for _, s := range []int{1, 2} {
		sess := filepath.Join(dir, "sessions", strconv.Itoa(s))
		if err := os.MkdirAll(sess, 0700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(sess, "group"), "12036300000000000"+strconv.Itoa(s)+"@g.us\n")
		statedir.WriteFile(filepath.Join(sess, "label"), "proj\n")
		statedir.WriteFile(filepath.Join(sess, "harness"), "Codex\n")
	}
	return n, dir
}

// TestWorkspaceNotificationParity keeps one decision for every channel role: the same user
// activity pushes the same way for a worker session and for the dispatcher's Announcement.
func TestWorkspaceNotificationParity(t *testing.T) {
	send := func(t *testing.T, dir string, n int, args ...string) {
		t.Helper()
		full := append([]string{"send", strconv.Itoa(n)}, args...)
		full = append(full, "work done")
		if code, out, errOut := runTestCLI(t, dir, full...); code != 0 {
			t.Fatalf("send %v: exit %d (%q %q)", full, code, out, errOut)
		}
	}

	t.Run("ask pushes for both roles", func(t *testing.T) {
		n, dir := notifyRig(t)
		send(t, dir, 1, "--ask")
		send(t, dir, 2, "--ask")
		if got := len(n.got()); got != 2 {
			t.Fatalf("%d pushes, want one per role", got)
		}
	})

	t.Run("unflagged sends never push", func(t *testing.T) {
		n, dir := notifyRig(t)
		send(t, dir, 1)
		send(t, dir, 2)
		if got := len(n.got()); got != 0 {
			t.Fatalf("%d pushes for an unflagged send", got)
		}
	})

	t.Run("done is quiet inside two minutes and pushes after it", func(t *testing.T) {
		n, dir := notifyRig(t)
		fresh := time.Now().Add(-30 * time.Second).Unix()
		for _, s := range []int{1, 2} {
			statedir.WriteFile(filepath.Join(dir, "sessions", strconv.Itoa(s), "last-item"), strconv.FormatInt(fresh, 10)+"\n")
		}
		send(t, dir, 1, "--done")
		send(t, dir, 2, "--done")
		if got := len(n.got()); got != 0 {
			t.Fatalf("%d pushes inside the quiet window", got)
		}
		old := time.Now().Add(-3 * time.Minute).Unix()
		for _, s := range []int{1, 2} {
			statedir.WriteFile(filepath.Join(dir, "sessions", strconv.Itoa(s), "last-item"), strconv.FormatInt(old, 10)+"\n")
		}
		send(t, dir, 1, "--done")
		send(t, dir, 2, "--done")
		if got := len(n.got()); got != 2 {
			t.Fatalf("%d pushes after the quiet window, want one per role", got)
		}
	})

	t.Run("notify pushes every time in each role", func(t *testing.T) {
		n, dir := notifyRig(t)
		// The agent decides when to ring, so a second notify after the same item rings too.
		now := time.Now().Unix()
		for _, s := range []int{1, 2} {
			statedir.WriteFile(filepath.Join(dir, "sessions", strconv.Itoa(s), "last-item"), strconv.FormatInt(now, 10)+"\n")
		}
		send(t, dir, 1, "--notify")
		send(t, dir, 1, "--notify")
		send(t, dir, 2, "--notify")
		send(t, dir, 2, "--notify")
		if got := len(n.got()); got != 4 {
			t.Fatalf("%d pushes, want every notify in both roles", got)
		}
	})

	t.Run("one session's setting never changes the other's pushes", func(t *testing.T) {
		n, dir := notifyRig(t)
		if code, _, errOut := runTestCLI(t, dir, "notification", "2", "off"); code != 0 {
			t.Fatalf("notification off: %q", errOut)
		}
		send(t, dir, 1, "--ask")
		send(t, dir, 2, "--ask")
		got := n.got()
		if len(got) != 1 {
			t.Fatalf("%d pushes, want only the session that stayed on", len(got))
		}
	})

	t.Run("an emergency pushes past a session that is off", func(t *testing.T) {
		n, dir := notifyRig(t)
		if code, _, errOut := runTestCLI(t, dir, "notification", "1", "off"); code != 0 {
			t.Fatalf("notification off: %q", errOut)
		}
		send(t, dir, 1, "--notify-emergency")
		if got := len(n.got()); got != 1 {
			t.Fatalf("%d pushes for an emergency", got)
		}
	})

	t.Run("no topic means no push at all", func(t *testing.T) {
		n, dir := notifyRig(t)
		if err := os.Remove(filepath.Join(dir, "topic")); err != nil {
			t.Fatal(err)
		}
		send(t, dir, 1, "--ask")
		send(t, dir, 2, "--ask")
		if got := len(n.got()); got != 0 {
			t.Fatalf("%d pushes with no topic", got)
		}
	})
}
