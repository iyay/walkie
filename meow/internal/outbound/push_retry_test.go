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

// answerServer answers each post with the next status in the list, then 200.
func answerServer(t *testing.T, codes ...int) (*httptest.Server, *int) {
	t.Helper()
	var mu sync.Mutex
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		code := http.StatusOK
		if posts < len(codes) {
			code = codes[posts]
		}
		posts++
		mu.Unlock()
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	return srv, &posts
}

// One bad moment at the push server must not lose the push: a transport error, 429 and 5xx are
// tried again, at most three posts in all. Any other answer ends at once.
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			topicState(t, dir, "walkie-abc")
			srv, posts := answerServer(t, tc.codes...)
			err := push.NtfyTo(srv.URL, "secret-token", dir, "Session 1", "hi", "", false)
			if *posts != tc.posts || (err == nil) != tc.ok {
				t.Fatalf("posts %d err %v, want %d posts and ok %v", *posts, err, tc.posts, tc.ok)
			}
			if err != nil && strings.Contains(err.Error(), "secret-token") {
				t.Fatalf("error %q holds the token", err)
			}
		})
	}
}

// A refused connection is a transport error: tried three times, then the last error.
func TestPushRetriesARefusedConnection(t *testing.T) {
	noPushWaits(t)
	dir := t.TempDir()
	topicState(t, dir, "walkie-abc")
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()
	if err := push.NtfyTo(url, "secret-token", dir, "Session 1", "hi", "", false); err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("err %v, want a refusal with no token", err)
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
