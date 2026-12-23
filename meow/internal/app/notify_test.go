package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/lifecycle"
	"walkie/internal/orderbook"
	"walkie/internal/outbound"
	"walkie/internal/push"
	"walkie/internal/statedir"
	"walkie/internal/watching"
	"walkie/internal/wire"
)

// noticeServer is a stand-in ntfy server that records the pushes it got.
type noticeServer struct {
	*httptest.Server
	mu     sync.Mutex
	pushes []notice
}

type notice struct {
	path, title, priority, token, body string
}

// got is what the server was sent so far; the handler runs on its own goroutine.
func (n *noticeServer) got() []notice {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]notice(nil), n.pushes...)
}

func newNoticeServer(t *testing.T) *noticeServer {
	t.Helper()
	n := &noticeServer{}
	n.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		n.mu.Lock()
		n.pushes = append(n.pushes, notice{
			path:     r.URL.Path,
			title:    r.URL.Query().Get("title"),
			priority: r.Header.Get("Priority"),
			token:    r.Header.Get("Authorization"),
			body:     string(body),
		})
		n.mu.Unlock()
		w.Write([]byte(`{"id":"fake"}`))
	}))
	t.Cleanup(n.Close)
	return n
}

// noPushEnv drops the push settings a developer's shell may carry, so a test only sees the
// state folder it made.
func noPushEnv(t *testing.T) {
	t.Helper()
	t.Setenv("WALKIE_NTFY_URL", "")
	t.Setenv("WALKIE_NTFY_TOKEN", "")
}

// allowProgress lets the next agent text through: these tests are about which pushes go, and a
// plain text is routine progress that would otherwise wait five minutes.
func allowProgress(t *testing.T) {
	t.Helper()
	at := orderbook.ProgressClock().Add(orderbook.ProgressWindow)
	old := orderbook.ProgressClock
	orderbook.ProgressClock = func() time.Time { return at }
	t.Cleanup(func() { orderbook.ProgressClock = old })
}

// topicState writes the push topic, so a push has somewhere to go.
func topicState(t *testing.T, dir, topic string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "topic"), []byte(topic+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestNotificationCommandsServerProbeSaves(t *testing.T) {
	noPushEnv(t)
	n := newNoticeServer(t)
	_, _, dir := newTestServer(t)
	topicState(t, dir, "walkie-abc")

	code, out, errOut := runTestCLI(t, dir, "server", n.URL, "tok123")
	if code != 0 {
		t.Fatalf("server: exit %d (%q %q)", code, out, errOut)
	}
	if got := n.got(); len(got) != 1 || got[0].path != "/walkie-abc" {
		t.Fatalf("probe pushed %+v, want one ping to the topic", got)
	}
	if got := strings.TrimSpace(statedir.SessionFile(dir, "ntfy-url")); got != n.URL {
		t.Fatalf("saved server is %q, want %q", got, n.URL)
	}
	if got := strings.TrimSpace(statedir.SessionFile(dir, "ntfy-token")); got != "tok123" {
		t.Fatalf("saved token is %q", got)
	}
	if st, err := os.Stat(filepath.Join(dir, "ntfy-token")); err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("the token file must be private: %v", err)
	}
	// With no argument the command says which server is in use.
	if _, out, _ := runTestCLI(t, dir, "server"); !strings.Contains(out, n.URL) {
		t.Fatalf("server printed %q", out)
	}
	// Off forgets the custom server and the token with it.
	if code, out, _ := runTestCLI(t, dir, "server", "off"); code != 0 || !strings.Contains(out, push.NtfyDefault) {
		t.Fatalf("server off: exit %d, out %q", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "ntfy-token")); !os.IsNotExist(err) {
		t.Fatalf("off should forget the token: %v", err)
	}
}

func TestNotificationCommandsServerKeepsOldSettingsOnAFailedProbe(t *testing.T) {
	noPushEnv(t)
	_, _, dir := newTestServer(t)
	topicState(t, dir, "walkie-abc")
	refused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(refused.Close)

	code, out, errOut := runTestCLI(t, dir, "server", refused.URL, "bad")
	if code != 1 || !strings.Contains(errOut, "refused the token") {
		t.Fatalf("refused probe: exit %d, out %q err %q", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "ntfy-url")); !os.IsNotExist(err) {
		t.Fatalf("a failed probe must save nothing: %v", err)
	}
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	if code, _, errOut := runTestCLI(t, dir, "server", dead.URL, ""); code != 1 || !strings.Contains(errOut, "not reachable") {
		t.Fatalf("dead server: exit %d, err %q", code, errOut)
	}
}

func TestNotificationCommandsServerRefusesLineBreaks(t *testing.T) {
	noPushEnv(t)
	_, _, dir := newTestServer(t)
	topicState(t, dir, "walkie-abc")
	code, _, errOut := runTestCLI(t, dir, "server", "https://ntfy.example", "a\nb")
	if code != 1 || !strings.Contains(errOut, "line break") {
		t.Fatalf("token with a line break: exit %d, err %q", code, errOut)
	}
	// Without a topic there is nothing to probe, so nothing is saved either.
	os.Remove(filepath.Join(dir, "topic"))
	if code, _, errOut := runTestCLI(t, dir, "server", "https://ntfy.example"); code != 1 || !strings.Contains(errOut, "no active topic") {
		t.Fatalf("no topic: exit %d, err %q", code, errOut)
	}
}

func TestNotificationCommandsAlertLogsAndPushes(t *testing.T) {
	noPushEnv(t)
	n := newNoticeServer(t)
	_, _, dir := newTestServer(t)
	topicState(t, dir, "walkie-abc")
	if err := os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(n.URL+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	outbound.NotifyText(dir, "pairing code: ABCD-EFGH")
	log := statedir.SessionFile(dir, "meow-notify.log")
	if !strings.Contains(log, "pairing code: ABCD-EFGH") {
		t.Fatalf("the alert log is %q", log)
	}
	if got := n.got(); len(got) != 1 {
		t.Fatalf("pushes %+v, want one", got)
	} else if p := got[0]; p.title != "walkie" || p.priority != "high" || p.body != "pairing code: ABCD-EFGH" {
		t.Fatalf("push %+v", p)
	}
	// A topic turned off is no consent to push.
	os.RemoveAll(filepath.Join(dir, "topic"))
	outbound.NotifyText(dir, "second")
	if got := n.got(); len(got) != 1 {
		t.Fatalf("a message must not be pushed without a topic, got %+v", got)
	}
}

func TestNotificationCommandsSendPushesAndKeepsTheSend(t *testing.T) {
	// The push server fails here, so the retry waits are made instant.
	noPushWaits(t)
	noPushEnv(t)
	n := newNoticeServer(t)
	enterTestRepo(t, "shop-api")
	_, wa, dir, _ := sendTestSession(t)
	topicState(t, dir, "walkie-abc")
	if err := os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(n.URL+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	wa.sent, wa.ids = nil, nil

	code, out, errOut := runTestCLI(t, dir, "send", "1", "hello\nsecond", "--ask", "--notify")
	if code != 0 {
		t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
	}
	pushes := n.got()
	if len(pushes) != 1 {
		t.Fatalf("pushes %+v, want one", pushes)
	}
	p := pushes[0]
	// The start gave session 1 its word, and the push title leads with the number and the word.
	if p.path != "/walkie-abc" || p.title != "#1 "+strings.TrimSpace(readSessionFile(t, dir, 1, "name"))+" • shop-api" {
		t.Fatalf("push %+v, want the topic and the session and repo", p)
	}
	// The push shows the message's first line unless the caller names one.
	if p.body != "hello" || p.priority != "high" {
		t.Fatalf("push body %q priority %q", p.body, p.priority)
	}

	// A push that cannot be sent is no failed send.
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	if err := os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(dead.URL+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	allowProgress(t)
	code, out, _ = runTestCLI(t, dir, "send", "1", "still sent", "--notify")
	if code != 0 || !strings.Contains(out, "sent meow") {
		t.Fatalf("send with a dead push server: exit %d, out %q", code, out)
	}
}

func TestNotificationCommandsServerReportsAFailedSave(t *testing.T) {
	noPushEnv(t)
	n := newNoticeServer(t)
	_, _, dir := newTestServer(t)
	topicState(t, dir, "walkie-abc")
	// A state folder the user cannot write: a printed success would be a lie.
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0700) })

	code, out, errOut := runTestCLI(t, dir, "server", n.URL, "tok")
	if code != 1 {
		t.Fatalf("unwritable state: exit %d, want 1 (out %q err %q)", code, out, errOut)
	}
	if !strings.Contains(errOut, "cannot save") {
		t.Fatalf("a failed save should say so, got %q", errOut)
	}
}

func TestNotificationSessionPermission(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	startSession(t, dir, "one")
	startSession(t, dir, "two")
	status := func(n string) string {
		t.Helper()
		code, out, errOut := runTestCLI(t, dir, "notification", n, "status")
		if code != 0 {
			t.Fatalf("status %s: exit %d (%q)", n, code, errOut)
		}
		return strings.TrimSpace(out)
	}
	t.Run("a session starts with pushes on", func(t *testing.T) {
		if got := status("1"); got != "on" {
			t.Fatalf("status %q, want on", got)
		}
	})
	t.Run("off changes only the named session", func(t *testing.T) {
		if code, out, errOut := runTestCLI(t, dir, "notification", "1", "off"); code != 0 || strings.TrimSpace(out) != "off" {
			t.Fatalf("off: exit %d (%q %q)", code, out, errOut)
		}
		if status("1") != "off" || status("2") != "on" {
			t.Fatalf("after off: #1 %q #2 %q", status("1"), status("2"))
		}
	})
	t.Run("a send pushes by its own session's setting", func(t *testing.T) {
		// Here #1 is off and #2 is on, so only the send of #2 may ring the phone.
		n := pushTo(t, dir)
		for _, session := range []string{"1", "2"} {
			if code, out, errOut := runTestCLI(t, dir, "send", session, "work done", "--ask"); code != 0 {
				t.Fatalf("send %s: exit %d (%q %q)", session, code, out, errOut)
			}
		}
		if got := n.got(); len(got) != 1 || !strings.HasPrefix(got[0].title, "#2 ") {
			t.Fatalf("pushes %+v, want one, for #2", got)
		}
	})
	t.Run("the setting survives a stop and a resume", func(t *testing.T) {
		runTestCLI(t, dir, "stop", "1")
		old := lifecycle.ResumeExec
		lifecycle.ResumeExec = func([]string) error { return nil }
		t.Cleanup(func() { lifecycle.ResumeExec = old })
		if code, _, errOut := runTestCLI(t, dir, "resume", "1"); code != 0 {
			t.Fatalf("resume: exit %d (%q)", code, errOut)
		}
		if got := status("1"); got != "off" {
			t.Fatalf("after resume %q, want off", got)
		}
	})
	t.Run("on turns it back", func(t *testing.T) {
		runTestCLI(t, dir, "notification", "1", "on")
		if got := status("1"); got != "on" {
			t.Fatalf("status %q, want on", got)
		}
	})
	t.Run("bad input changes nothing", func(t *testing.T) {
		runTestCLI(t, dir, "notification", "2", "off")
		for _, args := range [][]string{
			{"notification"}, {"notification", "2"}, {"notification", "2", "on", "x"},
			{"notification", "0", "on"}, {"notification", "abc", "on"}, {"notification", "9", "on"},
			{"notification", "2", "loud"}, {"notification", "on", "2"},
		} {
			if code, _, _ := runTestCLI(t, dir, args...); code == 0 {
				t.Fatalf("%q passed", args)
			}
		}
		if got := status("2"); got != "off" {
			t.Fatalf("bad input changed #2 to %q", got)
		}
		if _, err := os.Stat(filepath.Join(dir, "sessions", "9")); err == nil {
			t.Fatal("an unknown session got a folder")
		}
	})
	t.Run("a failed save says so and keeps the old setting", func(t *testing.T) {
		d := filepath.Join(dir, "sessions", "1")
		os.Chmod(d, 0500)
		defer os.Chmod(d, 0700)
		code, out, errOut := runTestCLI(t, dir, "notification", "1", "off")
		if code == 0 || strings.TrimSpace(out) == "off" || errOut == "" {
			t.Fatalf("failed save: exit %d (%q %q)", code, out, errOut)
		}
		os.Chmod(d, 0700)
		if got := status("1"); got != "on" {
			t.Fatalf("after a failed save %q, want on", got)
		}
	})
	t.Run("a closed number starts on again", func(t *testing.T) {
		if code, _, errOut := runTestCLI(t, dir, "close", "2"); code != 0 {
			t.Fatalf("close: exit %d (%q)", code, errOut)
		}
		if n := startSession(t, dir, "again"); n != "2" {
			t.Fatalf("new session took #%s, want 2", n)
		}
		if got := status("2"); got != "on" {
			t.Fatalf("reused number %q, want on", got)
		}
	})
}

func TestNotificationSendSelection(t *testing.T) {
	noPushEnv(t)
	n := newNoticeServer(t)
	_, wa, dir, _ := sendTestSession(t)
	topicState(t, dir, "walkie-abc")
	os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(n.URL+"\n"), 0600)
	send := func(args ...string) {
		t.Helper()
		allowProgress(t)
		before := len(wa.sent)
		code, out, errOut := runTestCLI(t, dir, append([]string{"send", "1"}, args...)...)
		if code != 0 || !strings.Contains(out, "sent meow") || len(wa.sent) != before+1 {
			t.Fatalf("send %q: exit %d (%q %q), WhatsApp got %d", args, code, out, errOut, len(wa.sent)-before)
		}
	}
	pushCount := func(want int, why string) {
		t.Helper()
		if got := len(n.got()); got != want {
			t.Fatalf("%s: %d pushes, want %d", why, got, want)
		}
	}
	send("plain")
	pushCount(0, "a send with no flag")
	send("--ask", "a question")
	if p := n.got()[0]; p.priority != "high" || p.body != "a question" {
		t.Fatalf("--ask push %+v, want high with the first line", p)
	}
	// The daemon allows ten sends a minute, so this test stays under that, and the flag table covers the rest.
	send("a result", "--done", "the push text")
	if p := n.got()[1]; p.priority == "high" || p.body != "the push text" {
		t.Fatalf("--done push %+v, want the caller's text and no high priority", p)
	}
	pushCount(2, "--ask and --done")

	// No item is on record, so the --notify window is open every time.
	send("--notify", "flag first")
	send("flag last", "--notify")
	pushCount(4, "sends with --notify")
	if p := n.got()[3]; p.priority == "high" {
		t.Fatalf("a plain --notify push is high: %+v", p)
	}
	send("urgent", "--notify", "--ask")
	if p := n.got()[4]; p.priority != "high" || p.body != "urgent" {
		t.Fatalf("--ask --notify push %+v, want high with the first line", p)
	}
	send("long text", "short push", "--notify")
	if p := n.got()[5]; p.body != "short push" {
		t.Fatalf("push text %q, want the caller's", p.body)
	}

	runTestCLI(t, dir, "notification", "1", "off")
	send("blocked", "--ask")
	pushCount(6, "a session with pushes off")
	runTestCLI(t, dir, "notification", "1", "on")

	topicState(t, dir, "off")
	send("no topic", "--ask")
	pushCount(6, "topic off")
}

// flagRulesNow is the frozen clock of TestNotificationFlagRules.
var flagRulesNow = time.Unix(2_000_000, 0)

// flagStamp is a stamp file's text for a moment d before the frozen clock.
func flagStamp(d time.Duration) string {
	return strconv.FormatFloat(float64(flagRulesNow.Add(-d).UnixMilli())/1000, 'f', -1, 64)
}

// brokenStamps are values a stamp file must not be trusted with.
var brokenStamps = map[string]string{
	"empty":         "",
	"not a number":  "soon",
	"zero":          "0",
	"negative":      "-5",
	"in the future": flagStamp(-time.Hour),
}

func TestNotificationFlagRules(t *testing.T) {
	const twoMin = 2 * time.Minute
	type flagCase struct {
		name string
		// last and pushed are the stamp files' text; nil means the file does not exist.
		// pushed is a notify-pushed file left by an older walkie. It must never hold a push back.
		last, pushed *string
		flags        []string
		sessionOff   bool
		topicOff     bool
		// noTopic removes the saved topic, so the user never asked for pushes.
		noTopic  bool
		wantPush bool
		wantHigh bool
	}
	at := func(d time.Duration) *string { s := flagStamp(d); return &s }
	raw := func(s string) *string { return &s }
	cases := []flagCase{
		// Rule 1: --ask always pushes, high, and never touches the --notify window.
		{name: "ask inside the two minutes", last: at(time.Second), flags: []string{"--ask"}, wantPush: true, wantHigh: true},
		{name: "ask with no item on record", flags: []string{"--ask"}, wantPush: true, wantHigh: true},
		{name: "ask after the notify window is spent", last: at(time.Minute), pushed: at(10 * time.Second), flags: []string{"--ask"}, wantPush: true, wantHigh: true},
		{name: "ask wins over a spent notify window", last: at(time.Minute), pushed: at(10 * time.Second), flags: []string{"--ask", "--notify"}, wantPush: true, wantHigh: true},
		{name: "ask wins over done inside the two minutes", last: at(time.Second), flags: []string{"--ask", "--done"}, wantPush: true, wantHigh: true},
		// Rule 2: --done pushes unless the last item is under two minutes old.
		{name: "done just under two minutes stays silent", last: at(twoMin - time.Millisecond), flags: []string{"--done"}},
		{name: "done at two minutes pushes", last: at(twoMin), flags: []string{"--done"}, wantPush: true},
		{name: "done long after the item pushes", last: at(10 * time.Minute), flags: []string{"--done"}, wantPush: true},
		{name: "done with no item on record pushes", flags: []string{"--done"}, wantPush: true},
		// Rule 3: --notify pushes every time the agent asks, whatever the age of the item.
		{name: "notify inside the two minutes pushes", last: at(time.Second), flags: []string{"--notify"}, wantPush: true},
		{name: "notify long after the item pushes", last: at(10 * time.Minute), flags: []string{"--notify"}, wantPush: true},
		{name: "notify after an earlier notify push still pushes", last: at(time.Minute), pushed: at(10 * time.Second), flags: []string{"--notify"}, wantPush: true},
		{name: "notify with no item on record pushes", flags: []string{"--notify"}, wantPush: true},
		{name: "notify with no item on record pushes after an earlier notify push", pushed: at(10 * time.Second), flags: []string{"--notify"}, wantPush: true},
		// done and notify together push once.
		{name: "done and notify inside the two minutes pushes", last: at(30 * time.Second), flags: []string{"--done", "--notify"}, wantPush: true},
		{name: "done and notify inside the two minutes after an earlier notify push still pushes", last: at(30 * time.Second), pushed: at(10 * time.Second), flags: []string{"--done", "--notify"}, wantPush: true},
		{name: "done and notify after the two minutes pushes", last: at(5 * time.Minute), flags: []string{"--done", "--notify"}, wantPush: true},
		// Rule 4: no flag, no push.
		{name: "plain send inside the two minutes", last: at(time.Second), flags: nil},
		{name: "plain send long after the item", last: at(10 * time.Minute), flags: nil},
		// Settings that block pushes still do.
		{name: "session off blocks ask", flags: []string{"--ask"}, sessionOff: true},
		{name: "session off blocks done", last: at(10 * time.Minute), flags: []string{"--done"}, sessionOff: true},
		{name: "session off blocks notify", last: at(10 * time.Minute), flags: []string{"--notify"}, sessionOff: true},
		{name: "topic off blocks ask", flags: []string{"--ask"}, topicOff: true},
		{name: "no saved topic blocks ask", flags: []string{"--ask"}, noTopic: true},
		{name: "topic off blocks notify", last: at(10 * time.Minute), flags: []string{"--notify"}, topicOff: true},
		{name: "emergency pushes high despite session off", last: at(time.Second), flags: []string{"--notify-emergency"}, sessionOff: true, wantPush: true, wantHigh: true},
		{name: "emergency with done pushes once", last: at(time.Second), flags: []string{"--notify-emergency", "--done"}, wantPush: true, wantHigh: true},
	}
	// An item stamp that cannot be trusted counts as missing, so done pushes.
	for why, bad := range brokenStamps {
		bad := bad
		cases = append(cases,
			flagCase{name: "done with an item stamp that is " + why + " pushes", last: raw(bad), flags: []string{"--done"}, wantPush: true},
		)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, dir, _ := sendTestSession(t)
			n := pushTo(t, dir)
			oldNow := clienv.RetryNow
			clienv.RetryNow = func() time.Time { return flagRulesNow }
			t.Cleanup(func() { clienv.RetryNow = oldNow })
			session := filepath.Join(dir, "sessions", "1")
			for name, text := range map[string]*string{"last-item": tc.last, "notify-pushed": tc.pushed} {
				if text != nil {
					if err := os.WriteFile(filepath.Join(session, name), []byte(*text), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.sessionOff {
				runTestCLI(t, dir, "notification", "1", "off")
			}
			if tc.topicOff {
				topicState(t, dir, "off")
			}
			if tc.noTopic {
				if err := os.Remove(filepath.Join(dir, "topic")); err != nil {
					t.Fatal(err)
				}
			}

			code, out, errOut := runTestCLI(t, dir, append([]string{"send", "1", "hello"}, tc.flags...)...)
			if code != 0 || !strings.Contains(out, "sent meow") {
				t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
			}
			got := n.got()
			if tc.wantPush != (len(got) == 1) || len(got) > 1 {
				t.Fatalf("pushes %+v, want push=%v", got, tc.wantPush)
			}
			if len(got) == 1 && (got[0].priority == "high") != tc.wantHigh {
				t.Fatalf("push %+v, want high=%v", got[0], tc.wantHigh)
			}
			// No send writes notify-pushed any more; an old file stays as it was.
			want := ""
			if tc.pushed != nil {
				want = *tc.pushed
			}
			if have := readSessionFileQuiet(dir, 1, "notify-pushed"); have != want {
				t.Fatalf("notify-pushed is %q, want %q", have, want)
			}
		})
	}

	t.Run("every notify after one item pushes", func(t *testing.T) {
		_, _, dir, _ := sendTestSession(t)
		n := pushTo(t, dir)
		oldNow := clienv.RetryNow
		clienv.RetryNow = func() time.Time { return flagRulesNow }
		t.Cleanup(func() { clienv.RetryNow = oldNow })
		session := filepath.Join(dir, "sessions", "1")
		os.WriteFile(filepath.Join(session, "last-item"), []byte(flagStamp(time.Minute)), 0600)
		for i, text := range []string{"plan one landed", "review finished", "plan two landed"} {
			allowProgress(t)
			runTestCLI(t, dir, "send", "1", text, "--notify")
			if got := n.got(); len(got) != i+1 {
				t.Fatalf("after %d --notify sends there were %d pushes, want %d", i+1, len(got), i+1)
			}
		}
	})

	t.Run("a notice from walkie pushes and leaves the agent's notify alone", func(t *testing.T) {
		_, _, dir, _ := sendTestSession(t)
		n := pushTo(t, dir)
		oldNow := clienv.RetryNow
		clienv.RetryNow = func() time.Time { return flagRulesNow }
		t.Cleanup(func() { clienv.RetryNow = oldNow })
		session := filepath.Join(dir, "sessions", "1")
		os.WriteFile(filepath.Join(session, "last-item"), []byte(flagStamp(time.Minute)), 0600)
		c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}

		watching.SendNotice(&c.Env, 1, "held for another session", false)
		settleDaemon(t, dir)
		if got := n.got(); len(got) != 1 || got[0].priority != "high" {
			t.Fatalf("the notice pushes %+v, want one loud push", got)
		}
		if have := readSessionFileQuiet(dir, 1, "notify-pushed"); have != "" {
			t.Fatalf("a notice wrote notify-pushed %q", have)
		}
		// The agent's own --notify still rings after the notice.
		runTestCLI(t, dir, "send", "1", "my own news", "--notify")
		if got := n.got(); len(got) != 2 {
			t.Fatalf("--notify after a notice pushed %d times in all, want 2", len(got))
		}
	})
}

// pushTo points this state folder's pushes at a local test server.
func pushTo(t *testing.T, dir string) *noticeServer {
	t.Helper()
	noPushEnv(t)
	n := newNoticeServer(t)
	topicState(t, dir, "walkie-abc")
	if err := os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(n.URL+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestNotificationEmergency(t *testing.T) {
	_, _, dir, _ := sendTestSession(t)
	n := pushTo(t, dir)
	c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
	runTestCLI(t, dir, "notification", "1", "off")

	t.Run("an emergency send pushes loud while the session is off", func(t *testing.T) {
		if code, out, errOut := runTestCLI(t, dir, "send", "1", "--notify-emergency", "watcher stopped"); code != 0 {
			t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
		}
		got := n.got()
		if len(got) != 1 || got[0].priority != "high" || got[0].body != "watcher stopped" {
			t.Fatalf("pushes %+v, want one loud push", got)
		}
		runTestCLI(t, dir, "send", "1", "--notify", "ordinary")
		if len(n.got()) != 1 {
			t.Fatalf("an ordinary --notify got past off: %+v", n.got())
		}
	})
	t.Run("a stop notice pushes despite off; a held notice follows the setting", func(t *testing.T) {
		before := len(n.got())
		watching.SendNotice(&c.Env, 1, "stopped on its own", true)
		settleDaemon(t, dir)
		if len(n.got()) != before+1 {
			t.Fatalf("an emergency notice did not push: %+v", n.got())
		}
		watching.SendNotice(&c.Env, 1, "held for another session", false)
		settleDaemon(t, dir)
		if len(n.got()) != before+1 {
			t.Fatalf("a held notice pushed while off: %+v", n.got())
		}
		runTestCLI(t, dir, "notification", "1", "on")
		watching.SendNotice(&c.Env, 1, "held again", false)
		settleDaemon(t, dir)
		if len(n.got()) != before+2 {
			t.Fatalf("a held notice did not push while on: %+v", n.got())
		}
	})
	t.Run("topic off blocks even an emergency", func(t *testing.T) {
		before := len(n.got())
		topicState(t, dir, "off")
		watching.SendNotice(&c.Env, 1, "stopped", true)
		settleDaemon(t, dir)
		runTestCLI(t, dir, "send", "1", "--notify-emergency", "stopped")
		if len(n.got()) != before {
			t.Fatalf("topic off still pushed: %+v", n.got()[before:])
		}
	})
}

func TestNotificationDetachNoticeKinds(t *testing.T) {
	// A watcher that stops on its own warns as an emergency. So does a reply parked as uncertain
	// or refused; a held reply does not.
	cases := []struct {
		run       watching.WatchOutcome
		emergency bool
	}{
		{watching.WatchOutcome{Kind: watching.WatchIdle}, true},
		{watching.WatchOutcome{Kind: watching.WatchError, ErrLine: "WATCHER ERROR: link dropped"}, true},
		{watching.WatchOutcome{Kind: watching.WatchAcked, Parked: watching.ParkedNow{Uncertain: []string{"item-1"}}}, true},
		{watching.WatchOutcome{Kind: watching.WatchAcked, Parked: watching.ParkedNow{Refused: []watching.WatchRefusal{{ID: "item-1", Reason: "no"}}}}, true},
		{watching.WatchOutcome{Kind: watching.WatchAcked, Parked: watching.ParkedNow{Held: []string{"item-1"}}}, false},
	}
	for _, tc := range cases {
		r, seams := newLoopRig(t, tc.run, stoppedRun, stoppedRun)
		var kinds []bool
		seams.Notify = func(_ int, _ string, emergency bool) { kinds = append(kinds, emergency) }
		watching.DetachLoop(&r.c.Env, context.Background(), 1, seams)
		if len(kinds) != 1 || kinds[0] != tc.emergency {
			t.Fatalf("%s: notices %v, want one with emergency %v", tc.run.Kind, kinds, tc.emergency)
		}
	}
}

func TestNotificationReroutePermission(t *testing.T) {
	// The offer goes to the same session either way; only its push follows that session's setting.
	for _, on := range []bool{true, false} {
		f := newRerouteWatchFixture(t)
		n := pushTo(t, f.dir)
		f.alive["thread-2"] = true
		if !on {
			runTestCLI(t, f.dir, "notification", "2", "off")
		}
		runTestCLI(t, f.dir, "watch", "1")
		var toTwo int
		for _, p := range n.got() {
			// The repo after the bullet is the folder the test runs in, so only the session is checked.
			if strings.HasPrefix(p.title, clienv.GroupNameFor(&(&cli{Env: clienv.Env{Dir: f.dir}}).Env, 2, "")+" • ") {
				toTwo++
			}
		}
		if want := map[bool]int{true: 1, false: 0}[on]; toTwo != want {
			t.Fatalf("session #2 on=%v: %d offer pushes, want %d (%+v)", on, toTwo, want, n.got())
		}
		it, _ := delivery.NewRerouteStore(f.dir).Load("item-1")
		if offers := it.ActiveOffers(); len(offers) != 1 || offers[0].Candidates[0].Session != 2 {
			t.Fatalf("on=%v: the offer moved: %+v", on, it.Offers)
		}
	}
}

func TestNotificationDaemonOffIsNoEmergency(t *testing.T) {
	// The user turned the daemon off, so the watcher that ends with it is no emergency.
	r, seams := newLoopRig(t, watching.WatchOutcome{Kind: watching.WatchError, ErrLine: "WATCHER ERROR: no answer from the walkie daemon: EOF"})
	os.WriteFile(filepath.Join(r.c.Dir, "meow-off"), nil, 0600)
	var kinds []bool
	seams.Notify = func(_ int, _ string, emergency bool) { kinds = append(kinds, emergency) }
	watching.DetachLoop(&r.c.Env, context.Background(), 1, seams)
	if len(kinds) != 1 || kinds[0] {
		t.Fatalf("notices %v, want one that is no emergency", kinds)
	}
}

func TestNotificationEmergencySendPushesWhenWhatsAppRefuses(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	n := pushTo(t, dir)
	runTestCLI(t, dir, "notification", "1", "off")
	// WhatsApp itself refuses the send. A full limit no longer refuses: the send waits instead.
	wa.mu.Lock()
	wa.sendErr = errors.New("refused")
	wa.mu.Unlock()
	code, out, _ := runTestCLI(t, dir, "send", "1", "--notify-emergency", "watcher stopped")
	if code == 0 || !strings.HasPrefix(out, "NOT SENT") {
		t.Fatalf("exit %d (%q), want a refused send", code, out)
	}
	if got := n.got(); len(got) != 1 || got[0].priority != "high" {
		t.Fatalf("pushes %+v, want the emergency push anyway", got)
	}
	if code, _, _ := runTestCLI(t, dir, "send", "1", "--notify", "--notify-emergency", "x"); code != 2 {
		t.Fatalf("--notify with --notify-emergency: exit %d, want 2", code)
	}
}

// The sender still decides the push (flags, the session's setting, the last item) and builds it
// whole. The finished push rides the send request; the sender opens no connection to the push
// server itself.
func TestSendCarriesTheFinishedPush(t *testing.T) {
	recent := func(t *testing.T, dir string) {
		stamp := strconv.FormatFloat(float64(time.Now().Add(-30*time.Second).UnixMilli())/1000, 'f', 3, 64)
		if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "last-item"), []byte(stamp+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := func(t *testing.T, dir string) {
		stamp := strconv.FormatFloat(float64(time.Now().Add(-10*time.Minute).UnixMilli())/1000, 'f', 3, 64)
		if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "last-item"), []byte(stamp+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name  string
		setup func(t *testing.T, dir string)
		args  []string
		want  *wire.PushRequest
	}{
		{"no flag", nil, []string{"plain"}, nil},
		{"ask is loud and shows the first line", nil, []string{"--ask", "a question\nsecond line"},
			&wire.PushRequest{Title: "Session 1", Note: "a question", Click: "whatsapp://", High: true}},
		{"notify with the caller's text", nil, []string{"--notify", "long text", "short push"},
			&wire.PushRequest{Title: "Session 1", Note: "short push", Click: "whatsapp://"}},
		{"done with no last item pushes", nil, []string{"--done", "all done"},
			&wire.PushRequest{Title: "Session 1", Note: "all done", Click: "whatsapp://"}},
		{"done an old item ago pushes", old, []string{"--done", "all done"},
			&wire.PushRequest{Title: "Session 1", Note: "all done", Click: "whatsapp://"}},
		{"done right after an item stays quiet", recent, []string{"--done", "all done"}, nil},
		{"notify right after an item still pushes", recent, []string{"--notify", "big news"},
			&wire.PushRequest{Title: "Session 1", Note: "big news", Click: "whatsapp://"}},
		{"pushes off for the session", func(t *testing.T, dir string) {
			os.WriteFile(filepath.Join(dir, "sessions", "1", outbound.NotifyOffFile), nil, 0o600)
		}, []string{"--ask", "blocked"}, nil},
		{"the group link is the tap and the session and repo are the title", func(t *testing.T, dir string) {
			os.WriteFile(filepath.Join(dir, "sessions", "1", "link"), []byte("https://chat.example/abc\n"), 0o600)
			os.WriteFile(filepath.Join(dir, "sessions", "1", "project"), []byte("project-x\n"), 0o600)
			os.WriteFile(filepath.Join(dir, "sessions", "1", "group-name"), []byte("Project X\n"), 0o600)
		}, []string{"--ask", "which one"},
			&wire.PushRequest{Title: "Session 1 • project-x", Note: "which one", Click: "https://chat.example/abc", High: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			noPushEnv(t)
			t.Setenv("WALKIE_HARNESS", "Claude Code")
			n := newNoticeServer(t)
			d, dir := serveSendLog(t, daemonapi.Response{})
			topicState(t, dir, "walkie-abc")
			os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(n.URL+"\n"), 0o600)
			if tc.setup != nil {
				tc.setup(t, dir)
			}
			code, out, errOut := runTestCLI(t, dir, append([]string{"send", "1"}, tc.args...)...)
			if code != 0 || out != "sent meow 3EB0AAAA\n" {
				t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
			}
			// --ask and --done also save the done mark, which is a status request of its own.
			var sends []wire.Request
			for _, r := range d.requests() {
				if r.Cmd != "status" {
					sends = append(sends, r)
				}
			}
			if len(sends) != 1 || sends[0].Cmd != "send" {
				t.Fatalf("asked %v, want one send and no mark request", d.asked())
			}
			got := sends[0].Push
			switch {
			case tc.want == nil && got != nil:
				t.Fatalf("push %+v, want none", *got)
			case tc.want != nil:
				// The sender's push server rides along; the table leaves it out.
				want := *tc.want
				want.URL = n.URL
				if got == nil || *got != want {
					t.Fatalf("push %+v, want %+v", got, want)
				}
			}
			if pushes := n.got(); len(pushes) != 0 {
				t.Fatalf("the sender posted to the push server itself: %+v", pushes)
			}
		})
	}
}

// With a topic off nothing is built, whatever the flags say.
func TestSendBuildsNoPushWhileTheTopicIsOff(t *testing.T) {
	noPushEnv(t)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	d, dir := serveSendLog(t, daemonapi.Response{})
	topicState(t, dir, "off")
	if code, out, _ := runTestCLI(t, dir, "send", "1", "--ask", "q"); code != 0 || out != "sent meow 3EB0AAAA\n" {
		t.Fatalf("send: exit %d (%q)", code, out)
	}
	if got := d.requests()[0].Push; got != nil {
		t.Fatalf("topic off still built a push: %+v", *got)
	}
}

// askSocket sends one request to a test daemon the way the sender does and reads its answer.
func askSocket(t *testing.T, sock string, r wire.Request) daemonapi.Response {
	t.Helper()
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := json.NewEncoder(conn).Encode(r); err != nil {
		t.Fatal(err)
	}
	var resp daemonapi.Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		t.Fatalf("no answer: %v", err)
	}
	return resp
}

// heldPushServer is a push server whose answer waits until the test lets it go.
func heldPushServer(t *testing.T) (*noticeServer, func()) {
	t.Helper()
	release := make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	n := &noticeServer{}
	n.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		n.mu.Lock()
		n.pushes = append(n.pushes, notice{path: r.URL.Path, title: r.URL.Query().Get("title"), priority: r.Header.Get("Priority"), body: string(body)})
		n.mu.Unlock()
		<-release
		w.Write([]byte(`{"id":"fake"}`))
	}))
	// Cleanups run last in first out: the held answer is let go before the server waits on it.
	t.Cleanup(n.Close)
	t.Cleanup(let)
	return n, let
}

// takeMark reads the next mark the fake WhatsApp got, or fails.
func takeMark(t *testing.T, wa *fakeWA) string {
	t.Helper()
	select {
	case m := <-wa.marks:
		return m
	case <-time.After(5 * time.Second):
		t.Fatal("no mark reached WhatsApp")
		return ""
	}
}

// pushRig is a test daemon with a topic and a push server.
func pushRig(t *testing.T) (*server, *fakeWA, string, string, string) {
	t.Helper()
	noPushEnv(t)
	s, wa, dir := newTestServer(t)
	sock := serveTest(t, s, dir)
	topicState(t, dir, "walkie-abc")
	return s, wa, dir, sock, ownGroup(t, s)
}

// The send answer goes out first. The mark and the push run after it, with s.mu let go, so a
// slow mark or a slow push server holds up neither this sender nor the next request.
func TestDaemonPushesAfterAnswer(t *testing.T) {
	push := &wire.PushRequest{Title: "Session 1", Note: "a question", Click: "whatsapp://", High: true}
	t.Run("the answer does not wait on a held mark, and the push does not either", func(t *testing.T) {
		s, wa, dir, sock, g := pushRig(t)
		n := newNoticeServer(t)
		os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(n.URL+"\n"), 0o600)
		hold := make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(hold) }) }
		t.Cleanup(release)
		wa.onMark = func(string) { <-hold }

		resp := askSocket(t, sock, wire.Request{Cmd: "send", To: g, Text: "hi", Unread: true, Push: push})
		if !resp.OK || resp.ID == "" {
			t.Fatalf("send: %+v", resp)
		}
		// The mark is held, yet the answer is here, and another request still gets through.
		if next := askSocket(t, sock, wire.Request{Cmd: "send", To: g, Text: "next"}); !next.OK {
			t.Fatalf("a send behind a held mark: %+v", next)
		}
		// The push goes first, so a held mark never holds it back.
		waitPushes(t, n, 1)
		release()
		if got := takeMark(t, wa); got != g+" "+resp.ID {
			t.Fatalf("marked %q, want the sent message %q", got, g+" "+resp.ID)
		}
		s.posts.Wait()
		got := n.got()
		if len(got) != 1 || got[0].path != "/walkie-abc" || got[0].title != "Session 1" || got[0].body != "a question" || got[0].priority != "high" {
			t.Fatalf("pushes %+v, want the finished push", got)
		}
	})
	t.Run("the answer does not wait on a held push server", func(t *testing.T) {
		s, wa, dir, sock, g := pushRig(t)
		n, let := heldPushServer(t)
		os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(n.URL+"\n"), 0o600)
		resp := askSocket(t, sock, wire.Request{Cmd: "send", To: g, Text: "hi", Push: push})
		if !resp.OK {
			t.Fatalf("send: %+v", resp)
		}
		// Another send gets in while the first push is still on the wire.
		if next := askSocket(t, sock, wire.Request{Cmd: "send", To: g, Text: "next"}); !next.OK {
			t.Fatalf("a send behind a held push: %+v", next)
		}
		waitWithin(t, 5*time.Second, "the push to reach the server", func() bool { return len(n.got()) == 1 })
		if len(wa.marks) != 0 {
			t.Fatal("a send without the unread flag was marked")
		}
		let()
		s.posts.Wait()
	})
	t.Run("a refused send marks and pushes nothing", func(t *testing.T) {
		s, wa, dir, sock, _ := pushRig(t)
		n := newNoticeServer(t)
		os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(n.URL+"\n"), 0o600)
		resp := askSocket(t, sock, wire.Request{Cmd: "send", To: "120363999999999999@g.us", Text: "hi", Unread: true, Push: push})
		if resp.OK {
			t.Fatalf("a send to a stranger went out: %+v", resp)
		}
		s.posts.Wait()
		if len(wa.marks) != 0 || len(n.got()) != 0 {
			t.Fatalf("a refused send marked %d and pushed %d", len(wa.marks), len(n.got()))
		}
	})
	t.Run("a send that asks for nothing starts no worker", func(t *testing.T) {
		s, wa, dir, sock, g := pushRig(t)
		n := newNoticeServer(t)
		os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(n.URL+"\n"), 0o600)
		if resp := askSocket(t, sock, wire.Request{Cmd: "send", To: g, Text: "hi"}); !resp.OK {
			t.Fatalf("send: %+v", resp)
		}
		s.posts.Wait()
		if len(wa.marks) != 0 || len(n.got()) != 0 {
			t.Fatalf("a plain send marked %d and pushed %d", len(wa.marks), len(n.got()))
		}
	})
	t.Run("a document is marked after its answer", func(t *testing.T) {
		s, wa, dir, sock, g := pushRig(t)
		doc := filepath.Join(dir, "note.md")
		os.WriteFile(doc, []byte("x"), 0o600)
		resp := askSocket(t, sock, wire.Request{Cmd: "senddoc", To: g, File: doc, Unread: true})
		if !resp.OK || resp.ID == "" {
			t.Fatalf("senddoc: %+v", resp)
		}
		if got := takeMark(t, wa); got != g+" "+resp.ID {
			t.Fatalf("marked %q, want the document %q", got, g+" "+resp.ID)
		}
		s.posts.Wait()
	})
}

// A mark or a push that fails is a log line. The send still answers with its id, and the
// other half still runs.
func TestFailedMarkKeepsSend(t *testing.T) {
	// The push server fails here, so the retry waits are made instant.
	noPushWaits(t)
	push := &wire.PushRequest{Title: "Session 1", Note: "hello", Click: "whatsapp://"}
	t.Run("a refused mark is logged and the push still goes", func(t *testing.T) {
		s, wa, dir, sock, g := pushRig(t)
		n := newNoticeServer(t)
		os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(n.URL+"\n"), 0o600)
		wa.unreadFails = 1
		var resp daemonapi.Response
		logged := captureStderr(t, func() {
			resp = askSocket(t, sock, wire.Request{Cmd: "send", To: g, Text: "hi", Unread: true, Push: push})
			s.posts.Wait()
		})
		if !resp.OK || resp.ID == "" {
			t.Fatalf("send: %+v", resp)
		}
		if !strings.Contains(logged, "mark unread") || !strings.Contains(logged, "mark refused") {
			t.Fatalf("log %q, want the failed mark named", logged)
		}
		if len(n.got()) != 1 {
			t.Fatalf("the push should still go: %+v", n.got())
		}
	})
	t.Run("a push server that fails is logged and the mark still goes", func(t *testing.T) {
		s, wa, dir, sock, g := pushRig(t)
		bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
		t.Cleanup(bad.Close)
		os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(bad.URL+"\n"), 0o600)
		var resp daemonapi.Response
		logged := captureStderr(t, func() {
			resp = askSocket(t, sock, wire.Request{Cmd: "send", To: g, Text: "hi", Unread: true, Push: push})
			s.posts.Wait()
		})
		if !resp.OK || resp.ID == "" {
			t.Fatalf("send: %+v", resp)
		}
		if !strings.Contains(logged, "push") || !strings.Contains(logged, "http 500") {
			t.Fatalf("log %q, want the failed push named", logged)
		}
		if got := takeMark(t, wa); got != g+" "+resp.ID {
			t.Fatalf("marked %q", got)
		}
	})
	t.Run("the command still prints the sent line", func(t *testing.T) {
		_, wa, dir, _ := sendTestSession(t)
		wa.unreadFails = 1
		code, out, errOut := runTestCLI(t, dir, "send", "1", "hello")
		if code != 0 || !strings.HasPrefix(out, "sent meow ") || strings.Count(out, "\n") != 1 || errOut != "" {
			t.Fatalf("send: exit %d (%q %q), want only the sent line", code, out, errOut)
		}
	})
}

// The sender reads its push server and its token in its own process and puts both in the
// request, so the two always belong together.
func TestSendPutsTheSendersPushPairInTheRequest(t *testing.T) {
	cases := []struct {
		name               string
		envURL, envToken   string
		fileURL, fileToken string
		wantURL, wantToken string
	}{
		{"shell variables only", "http://cli.example", "cli-token", "", "", "http://cli.example", "cli-token"},
		{"state files only", "", "", "http://file.example", "file-token", "http://file.example", "file-token"},
		{"the variables win over the files", "http://cli.example", "cli-token", "http://file.example", "file-token", "http://cli.example", "cli-token"},
		{"neither is set", "", "", "", "", push.NtfyDefault, ""},
		{"a server with no token sends none", "http://cli.example", "", "", "", "http://cli.example", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			noPushEnv(t)
			t.Setenv("WALKIE_HARNESS", "Claude Code")
			t.Setenv("WALKIE_NTFY_URL", tc.envURL)
			t.Setenv("WALKIE_NTFY_TOKEN", tc.envToken)
			d, dir := serveSendLog(t, daemonapi.Response{})
			topicState(t, dir, "walkie-abc")
			if tc.fileURL != "" {
				os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(tc.fileURL+"\n"), 0o600)
			}
			if tc.fileToken != "" {
				os.WriteFile(filepath.Join(dir, "ntfy-token"), []byte(tc.fileToken+"\n"), 0o600)
			}
			code, out, errOut := runTestCLI(t, dir, "send", "1", "--ask", "hello")
			if code != 0 {
				t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
			}
			var push *wire.PushRequest
			for _, r := range d.requests() {
				if r.Cmd == "send" {
					push = r.Push
				}
			}
			if push == nil || push.URL != tc.wantURL || push.Token != tc.wantToken {
				t.Fatalf("push %+v, want url %q and token %q", push, tc.wantURL, tc.wantToken)
			}
		})
	}
}

// routeDefaultPushServer sends anything meant for ntfy.sh to a test server, so a test can see
// where a push that fell back to the default went, and never reaches the real one.
func routeDefaultPushServer(t *testing.T) *noticeServer {
	t.Helper()
	def := newNoticeServer(t)
	target, _ := url.Parse(def.URL)
	old := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "ntfy.sh" {
			r = r.Clone(r.Context())
			r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
		}
		return old.RoundTrip(r)
	})
	t.Cleanup(func() { http.DefaultTransport = old })
	return def
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The sender and the daemon may run with different environments. A push token only ever
// reaches the server it was resolved with: the sender's pair wins, and the daemon's own token
// reaches nobody for a push the sender named a server for.
func TestDaemonPostsToThePushServerTheRequestNames(t *testing.T) {
	const (
		cli    = "cli-token"
		daemon = "daemon-token"
		file   = "file-token"
	)
	// Servers are named A, B and DEF (the default). An empty name means unset.
	cases := []struct {
		name string
		// What the sender sees: shell variables, then the state files in the shared folder.
		cliURL, cliToken, fileURL, fileToken string
		// What the daemon's own environment holds.
		daemonURL, daemonToken string
		// The Authorization header each server must have got; a missing server got nothing.
		want map[string][]string
	}{
		{name: "state files only", fileURL: "A", fileToken: file,
			want: map[string][]string{"A": {"Bearer " + file}}},
		{name: "sender variables only", cliURL: "A", cliToken: cli,
			want: map[string][]string{"A": {"Bearer " + cli}}},
		{name: "daemon variables only, the sender has none", daemonURL: "B", daemonToken: daemon,
			want: map[string][]string{"DEF": {""}}},
		{name: "both variables on different servers", cliURL: "A", cliToken: cli, daemonURL: "B", daemonToken: daemon,
			want: map[string][]string{"A": {"Bearer " + cli}}},
		{name: "state files and daemon variables", fileURL: "A", fileToken: file, daemonURL: "B", daemonToken: daemon,
			want: map[string][]string{"A": {"Bearer " + file}}},
		{name: "none", want: map[string][]string{"DEF": {""}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, dir, sock, g := pushRig(t)
			servers := map[string]*noticeServer{"A": newNoticeServer(t), "B": newNoticeServer(t), "DEF": routeDefaultPushServer(t)}
			real := func(name string) string {
				if name == "" {
					return ""
				}
				return servers[name].URL
			}
			// The sender and the daemon share one state folder, as on a real machine: the
			// files go into both test folders.
			ranCLI := func() *wire.PushRequest {
				d, cliDir := serveSendLog(t, daemonapi.Response{})
				topicState(t, cliDir, "walkie-abc")
				for name, value := range map[string]string{"ntfy-url": real(tc.fileURL), "ntfy-token": tc.fileToken} {
					if value != "" {
						os.WriteFile(filepath.Join(cliDir, name), []byte(value+"\n"), 0o600)
						os.WriteFile(filepath.Join(dir, name), []byte(value+"\n"), 0o600)
					}
				}
				t.Setenv("WALKIE_NTFY_URL", real(tc.cliURL))
				t.Setenv("WALKIE_NTFY_TOKEN", tc.cliToken)
				code, out, errOut := runTestCLI(t, cliDir, "send", "1", "--ask", "hello")
				if code != 0 {
					t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
				}
				for _, r := range d.requests() {
					if r.Cmd == "send" {
						return r.Push
					}
				}
				return nil
			}
			push := ranCLI()
			if push == nil {
				t.Fatal("the sender built no push")
			}
			// Now the daemon takes the request, with its own environment.
			t.Setenv("WALKIE_NTFY_URL", real(tc.daemonURL))
			t.Setenv("WALKIE_NTFY_TOKEN", tc.daemonToken)
			if resp := askSocket(t, sock, wire.Request{Cmd: "send", To: g, Text: "hi", Push: push}); !resp.OK {
				t.Fatalf("send: %+v", resp)
			}
			s.posts.Wait()
			for name, srv := range servers {
				var tokens []string
				for _, n := range srv.got() {
					tokens = append(tokens, n.token)
				}
				if !reflect.DeepEqual(tokens, tc.want[name]) {
					t.Errorf("server %s got tokens %q, want %q", name, tokens, tc.want[name])
				}
			}
		})
	}
}

// An old sender names no server and no token. The daemon then uses its own pair, and only
// that pair.
func TestDaemonResolvesItsOwnPairForAnOldSender(t *testing.T) {
	old := &wire.PushRequest{Title: "Session 1", Note: "hello", Click: "whatsapp://"}
	t.Run("daemon variables", func(t *testing.T) {
		s, _, _, sock, g := pushRig(t)
		own := newNoticeServer(t)
		t.Setenv("WALKIE_NTFY_URL", own.URL)
		t.Setenv("WALKIE_NTFY_TOKEN", "daemon-token")
		askSocket(t, sock, wire.Request{Cmd: "send", To: g, Text: "hi", Push: old})
		s.posts.Wait()
		if got := own.got(); len(got) != 1 || got[0].token != "Bearer daemon-token" {
			t.Fatalf("the daemon's server got %+v, want one push with the daemon's token", got)
		}
	})
	t.Run("daemon state files", func(t *testing.T) {
		s, _, dir, sock, g := pushRig(t)
		own := newNoticeServer(t)
		os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(own.URL+"\n"), 0o600)
		os.WriteFile(filepath.Join(dir, "ntfy-token"), []byte("file-token\n"), 0o600)
		askSocket(t, sock, wire.Request{Cmd: "send", To: g, Text: "hi", Push: old})
		s.posts.Wait()
		if got := own.got(); len(got) != 1 || got[0].token != "Bearer file-token" {
			t.Fatalf("the daemon's server got %+v, want one push with the file token", got)
		}
	})
}

// A push that fails is a log line. The token is a secret, so no log line holds it, whatever
// way the push failed.
func TestFailedPushLogHoldsNoToken(t *testing.T) {
	// The push server fails here, so the retry waits are made instant.
	noPushWaits(t)
	const secret = "secret-token-value"
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := closed.URL
	closed.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	t.Cleanup(bad.Close)
	cases := []struct {
		name, server, token, want string
	}{
		{"the server answers an error", bad.URL, secret, "http 500"},
		{"the server is not reachable", closedURL, secret, "push"},
		{"the token has a line break", bad.URL, "line\nbreak-" + secret, "line break"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _, sock, g := pushRig(t)
			push := &wire.PushRequest{Title: "Session 1", Note: "hello", URL: tc.server, Token: tc.token}
			var resp daemonapi.Response
			logged := captureStderr(t, func() {
				resp = askSocket(t, sock, wire.Request{Cmd: "send", To: g, Text: "hi", Push: push})
				s.posts.Wait()
			})
			if !resp.OK {
				t.Fatalf("send: %+v", resp)
			}
			if !strings.Contains(logged, "push") || !strings.Contains(logged, tc.want) {
				t.Fatalf("log %q, want the failed push named with %q", logged, tc.want)
			}
			if strings.Contains(logged, secret) || strings.Contains(logged, "break-") {
				t.Fatalf("the log holds the token: %q", logged)
			}
		})
	}
}

// The request has to carry the token over the socket, but no print of it may show it.
func TestPushRequestPrintHidesTheToken(t *testing.T) {
	const secret = "secret-token-value"
	p := wire.PushRequest{Title: "Session 1", Note: "hello", URL: "http://x.example", Token: secret}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		for name, arg := range map[string]any{"value": p, "pointer": &p, "in a request": wire.Request{Cmd: "send", Push: &p}} {
			if got := fmt.Sprintf(verb, arg); strings.Contains(got, secret) {
				t.Errorf("%s of a %s prints the token: %s", verb, name, got)
			}
		}
	}
	if got := fmt.Sprintf("%+v", &p); !strings.Contains(got, "http://x.example") {
		t.Errorf("the print lost the server: %s", got)
	}
	body, err := json.Marshal(p)
	if err != nil || !strings.Contains(string(body), secret) {
		t.Fatalf("the wire form must carry the token: %s (%v)", body, err)
	}
}

// noPushWaits makes the retry waits instant, so no test sleeps.
func noPushWaits(t *testing.T) {
	t.Helper()
	old := push.Sleep
	push.Sleep = func(time.Duration) {}
	t.Cleanup(func() { push.Sleep = old })
}
