package outbound

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/push"
)

// noPushWaits makes the retry waits instant, so no test sleeps.
func noPushWaits(t *testing.T) {
	t.Helper()
	old := push.Sleep
	push.Sleep = func(time.Duration) {}
	t.Cleanup(func() { push.Sleep = old })
}

// answered is what answerServer got: how many requests, and the message in the last one.
type answered struct {
	posts   int
	message string
}

// answerServer answers each post with the next status in the list, then 200. A redirect leads to
// another path of this server.
func answerServer(t *testing.T, codes ...int) (*httptest.Server, *answered) {
	t.Helper()
	var mu sync.Mutex
	got := &answered{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		message, _ := io.ReadAll(r.Body)
		mu.Lock()
		code := http.StatusOK
		if got.posts < len(codes) {
			code = codes[got.posts]
		}
		got.posts++
		got.message = string(message)
		mu.Unlock()
		if code/100 == 3 {
			w.Header().Set("Location", "/moved")
		}
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

// One bad moment at the push server must not lose the push: a transport error, 429 and 5xx are
// tried again, at most three posts in all. Any other answer ends at once. Only a redirect that
// keeps the message is followed.
func TestPushRetriesARefusedPost(t *testing.T) {
	noPushWaits(t)
	for _, tc := range []struct {
		name  string
		codes []int
		posts int
		ok    bool
	}{
		{"200", nil, 1, true},
		{"500 then 200", []int{500}, 2, true},
		{"500, 500, 200", []int{500, 500}, 3, true},
		{"three times 500", []int{500, 500, 500}, 3, false},
		{"429 then 200", []int{429}, 2, true},
		{"400", []int{400}, 1, false},
		{"401", []int{401}, 1, false},
		// After a 301 a client asks again with GET and no message. The 200 for that is no sent push.
		{"301 drops the message", []int{301}, 1, false},
		{"308 keeps the message", []int{308}, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			topicState(t, dir, "walkie-abc")
			srv, got := answerServer(t, tc.codes...)
			err := push.NtfyTo(srv.URL, "secret-token", dir, "Session 1", "hi", "", false)
			if got.posts != tc.posts || got.message != "hi" || (err == nil) != tc.ok {
				t.Fatalf("posts %d, last message %q, err %v, want %d posts with the message and ok %v", got.posts, got.message, err, tc.posts, tc.ok)
			}
			if err != nil && strings.Contains(err.Error(), "secret-token") {
				t.Fatalf("error %q holds the token", err)
			}
		})
	}
}

// A server that hangs costs one client timeout per try, and the whole call stays inside its
// limit.
func TestPushGivesUpOnAHangInsideTheLimit(t *testing.T) {
	noPushWaits(t)
	oldPost, oldTotal := push.PostTimeout, push.TotalLimit
	push.PostTimeout, push.TotalLimit = 50*time.Millisecond, 120*time.Millisecond
	t.Cleanup(func() { push.PostTimeout, push.TotalLimit = oldPost, oldTotal })
	dir := t.TempDir()
	topicState(t, dir, "walkie-abc")
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block }))
	t.Cleanup(func() { close(block); srv.Close() })
	began := time.Now()
	if err := push.NtfyTo(srv.URL, "", dir, "Session 1", "hi", "", false); err == nil {
		t.Fatal("a hanging server gave no error")
	}
	if took := time.Since(began); took > 400*time.Millisecond {
		t.Fatalf("the call took %v, want it inside its limit", took)
	}
}

// An emergency push that still fails after the retries says so once, with no token in it, so
// the agent knows the phone did not hear it.
func TestPushSessionSaysWhenThePushFailed(t *testing.T) {
	noPushWaits(t)
	noPushEnv(t)
	// Each of the two pushes below is refused.
	srv, _ := answerServer(t, 400, 400)
	dir := t.TempDir()
	topicState(t, dir, "walkie-abc")
	os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(srv.URL+"\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "ntfy-token"), []byte("secret-token\n"), 0o600)
	os.MkdirAll(filepath.Join(dir, "sessions", "1"), 0o700)
	for name, run := range map[string]func(c *clienv.Env){
		"outbound.PushSession": func(c *clienv.Env) {
			PushSession(c, SendOptions{N: 1, Emergency: true, Text: "help"}, c.SessionDir(1), "")
		},
		"outbound.PushUnavailable": func(c *clienv.Env) { PushUnavailable(c, SendOptions{N: 1}) },
	} {
		var errOut strings.Builder
		run(&clienv.Env{Dir: dir, Out: io.Discard, Err: &errOut})
		if !strings.Contains(errOut.String(), "push failed: ") || strings.Contains(errOut.String(), "secret-token") {
			t.Fatalf("%s stderr %q, want one push failed line with no token", name, errOut.String())
		}
	}
}

// noPushEnv drops the push settings a developer's shell may carry, so a test only sees the
// state folder it made.
func noPushEnv(t *testing.T) {
	t.Helper()
	t.Setenv("WALKIE_NTFY_URL", "")
	t.Setenv("WALKIE_NTFY_TOKEN", "")
}

// topicState writes the push topic, so a push has somewhere to go.
func topicState(t *testing.T, dir, topic string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "topic"), []byte(topic+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}
