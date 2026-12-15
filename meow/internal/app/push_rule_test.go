package app

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/outbound"
	"walkie/internal/wire"
)

// putStamp writes a session stamp the way WriteStamp does, some time ago.
func putStamp(t *testing.T, dir, name string, ago time.Duration) {
	t.Helper()
	stamp := strconv.FormatFloat(float64(time.Now().Add(-ago).UnixMilli())/1000, 'f', 3, 64)
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", name), []byte(stamp+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// putOpenOrder gives session 1 an order the agent has not answered yet.
func putOpenOrder(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "open-orders"), []byte(`{"id":"O1","text":"go"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// sendPush runs one walkie send against a daemon that takes it and says
// whether the request carried a push.
func sendPush(t *testing.T, setup func(dir string), args ...string) (bool, string) {
	t.Helper()
	noPushEnv(t)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	n := newNoticeServer(t)
	d, dir := serveSendLog(t, daemonapi.Response{})
	topicState(t, dir, "walkie-abc")
	os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(n.URL+"\n"), 0o600)
	if setup != nil {
		setup(dir)
	}
	runTestCLI(t, dir, append([]string{"send", "1"}, args...)...)
	for _, r := range d.requests() {
		if r.Cmd == "send" {
			return r.Push != nil, dir
		}
	}
	return false, dir
}

// A long task sends progress while the phone stays silent, because WhatsApp does not ring for
// the linked account's own messages. After a quiet gap the next agent text pushes.
func TestSendPushesAfterAQuietGap(t *testing.T) {
	quiet := func(lastPush time.Duration) func(string) {
		return func(dir string) {
			putOpenOrder(t, dir)
			putStamp(t, dir, "last-item", 10*time.Minute)
			if lastPush > 0 {
				putStamp(t, dir, "last-push", lastPush)
			}
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(string)
		args  []string
		want  bool
	}{
		{"open order, last push 16 minutes ago", quiet(16 * time.Minute), []string{"working"}, true},
		{"open order, no push yet", quiet(0), []string{"working"}, true},
		{"open order, last push 14 minutes ago", quiet(14 * time.Minute), []string{"working"}, false},
		{"no open order", func(dir string) { putStamp(t, dir, "last-push", time.Hour) }, []string{"working"}, false},
		{"user item one minute old", func(dir string) {
			putOpenOrder(t, dir)
			putStamp(t, dir, "last-item", time.Minute)
		}, []string{"working"}, false},
		{"a start report alone", quiet(0), []string{"--start", "on it"}, false},
		{"a future push stamp counts as missing", func(dir string) {
			putOpenOrder(t, dir)
			putStamp(t, dir, "last-push", -time.Hour)
		}, []string{"working"}, true},
		{"notification off", func(dir string) {
			quiet(0)(dir)
			os.WriteFile(filepath.Join(dir, "sessions", "1", outbound.NotifyOffFile), nil, 0o600)
		}, []string{"working"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := sendPush(t, tc.setup, tc.args...); got != tc.want {
				t.Fatalf("push %v, want %v", got, tc.want)
			}
		})
	}
}

// A blocker means the work cannot go on, so the user must hear it.
func TestSendPushesABlocker(t *testing.T) {
	if got, _ := sendPush(t, nil, "--blocker", "stuck on the login"); !got {
		t.Fatal("a blocker carried no push")
	}
}

// A topic that is off blocks the new pushes too.
func TestSendNewPushesStopWhileTheTopicIsOff(t *testing.T) {
	off := func(dir string) {
		putOpenOrder(t, dir)
		putStamp(t, dir, "last-item", 10*time.Minute)
		topicState(t, dir, "off")
	}
	for _, args := range [][]string{{"working"}, {"--blocker", "stuck"}} {
		if got, _ := sendPush(t, off, args...); got {
			t.Fatalf("%v pushed while the topic is off", args)
		}
	}
}

// Every push the session sends starts the quiet gap again; a send held back moves nothing.
func TestSendMovesTheLastPushStamp(t *testing.T) {
	before := time.Now().Add(-time.Second)
	if _, dir := sendPush(t, nil, "--ask", "which one?"); true {
		if at, ok := clienv.ReadStamp(&(&cli{Env: clienv.Env{Dir: dir}}).Env, 1, "last-push"); !ok || at.Before(before) {
			t.Fatalf("last-push %v %v, want it moved by the push", at, ok)
		}
	}
	// A daemon that holds every text back: nothing goes out, so nothing pushed.
	noPushEnv(t)
	dir := servePlain(t, &plainDaemon{answer: func(r wire.Request) daemonapi.Response {
		if r.Cmd == "send" {
			return daemonapi.Response{OK: true, Status: "suppressed"}
		}
		return daemonapi.Response{OK: true, Status: "linked"}
	}})
	os.MkdirAll(filepath.Join(dir, "sessions", "1"), 0o700)
	os.WriteFile(filepath.Join(dir, "sessions", "1", "group"), []byte("120363000000000001@g.us\n"), 0o600)
	topicState(t, dir, "walkie-abc")
	putOpenOrder(t, dir)
	putStamp(t, dir, "last-item", 10*time.Minute)
	runTestCLI(t, dir, "send", "1", "working")
	if _, ok := clienv.ReadStamp(&(&cli{Env: clienv.Env{Dir: dir}}).Env, 1, "last-push"); ok {
		t.Fatal("a held-back send moved the last-push stamp")
	}
}

// Every place that tells an agent or a user when walkie pushes names the same rules, so no
// text still says a plain send or a blocker never pushes.
func TestDocsNameThePushRulesWithoutAFlag(t *testing.T) {
	// The README's push rules moved to docs/install.md, and the old wording must not come back
	// in the README or in any other page under docs/.
	docs, err := filepath.Glob("../../../docs/*.md")
	if err != nil || len(docs) == 0 {
		t.Fatalf("no docs found: %v", err)
	}
	rules := []string{"../../../SKILL.md", "../../../references/recovery.md", "../../../docs/install.md"}
	for _, f := range append(append([]string{"../../../README.md"}, docs...), rules...) {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		for _, old := range []string{"unflagged sends do not push", "neither pushes by itself", "send with none of these flags never pushes", "send with none never pushes"} {
			if strings.Contains(text, old) {
				t.Errorf("%s still says %q", f, old)
			}
		}
	}
	for _, f := range rules {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "15 quiet minutes") {
			t.Errorf("%s does not name the 15 quiet minutes", f)
		}
	}
}
