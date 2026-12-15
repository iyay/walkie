package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/peers"
	"walkie/internal/watching"
)

// openCodeRecord is the record of one reply bound to an OpenCode session.
func openCodeRecord(sessionID string) delivery.Record {
	return delivery.Record{Session: 1, Source: "item-1", Harness: "OpenCode", HarnessID: sessionID, Text: "the reply text"}
}

// openCodeTestServer is a stand-in V2 service that records the prompt it was sent.
type openCodeTestServer struct {
	*httptest.Server
	status  int
	answer  string
	gotPath string
	gotAuth bool
	gotID   string
	gotText string
}

func newOpenCodeTestServer(t *testing.T, status int) *openCodeTestServer {
	t.Helper()
	o := &openCodeTestServer{status: status, answer: `{"data":{"id":"msg_1"}}`}
	o.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		o.gotAuth = ok && user == "opencode" && pass == "secret"
		o.gotPath = r.URL.Path
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		o.gotID, o.gotText = body["id"], body["text"]
		w.WriteHeader(o.status)
		w.Write([]byte(o.answer))
	}))
	t.Cleanup(o.Close)
	return o
}

func TestOpenCodeAdapterPostsThePrompt(t *testing.T) {
	service := newOpenCodeTestServer(t, http.StatusOK)
	a := harnesskit.OpenCodeAdapter{Service: harnesskit.OpenCodeService{Base: service.URL, Password: "secret"}, Client: service.Client()}

	// The source is the queue item id, and a peer item's id carries its sender.
	rec := openCodeRecord("ses_abc123")
	rec.Source = "peer-3-7"
	item := delivery.Routed{N: 1, Kind: peers.KindPeer, ID: rec.Source, Time: 1_762_000_000, Text: "review the diff", PeerSource: 3}
	state, err := a.Admit(context.Background(), item, rec)
	if err != nil || state != delivery.AdmissionConfirmed {
		t.Fatalf("admit: state %q err %v", state, err)
	}
	if service.gotPath != "/api/session/ses_abc123/prompt" {
		t.Fatalf("posted to %q", service.gotPath)
	}
	if !service.gotAuth {
		t.Fatal("the prompt must carry the service password")
	}
	// The same line every other harness gets: the kind and the sender stay, so the agent never
	// reads another agent's message as the user's order.
	if !strings.HasPrefix(service.gotText, "PEER | peer-3-7 | ") || !strings.HasSuffix(service.gotText, " | the reply text") {
		t.Fatalf("text %q", service.gotText)
	}
	// The documented idempotency identity: a stable message id, so a repeated submission
	// names the same message.
	if !strings.HasPrefix(service.gotID, "msg_") || service.gotID != harnesskit.OpenCodeMessageID("peer-3-7") {
		t.Fatalf("id %q, want %q", service.gotID, harnesskit.OpenCodeMessageID("peer-3-7"))
	}
}

func TestOpenCodeAdapterRefusesWhatItCannotAdmit(t *testing.T) {
	service := newOpenCodeTestServer(t, http.StatusOK)
	a := harnesskit.OpenCodeAdapter{Service: harnesskit.OpenCodeService{Base: service.URL, Password: "secret"}, Client: service.Client()}

	// No session id from the plugin, or one that is not a V2 id, is refused before any call.
	for _, id := range []string{"", "not-a-session", "ses_", "ses_a b"} {
		state, err := a.Admit(context.Background(), delivery.Routed{}, openCodeRecord(id))
		if state != delivery.AdmissionQueued || err == nil {
			t.Fatalf("session id %q: state %q err %v", id, state, err)
		}
	}
	if service.gotPath != "" {
		t.Fatalf("nothing may be posted for a bad session id, got %q", service.gotPath)
	}
	// A refused prompt never landed, and the service's reason reaches the user.
	refusing := newOpenCodeTestServer(t, http.StatusForbidden)
	refusing.answer = `{"_tag":"UnauthorizedError","message":"Authentication required"}`
	b := harnesskit.OpenCodeAdapter{Service: harnesskit.OpenCodeService{Base: refusing.URL, Password: "wrong"}, Client: refusing.Client()}
	state, err := b.Admit(context.Background(), delivery.Routed{}, openCodeRecord("ses_abc123"))
	if state != delivery.AdmissionQueued || err == nil || !strings.Contains(err.Error(), "Authentication") {
		t.Fatalf("refusal: state %q err %v", state, err)
	}
	// A conflict or a server error may have landed: uncertain, never retried automatically.
	for _, status := range []int{http.StatusConflict, http.StatusInternalServerError} {
		unclear := newOpenCodeTestServer(t, status)
		c := harnesskit.OpenCodeAdapter{Service: harnesskit.OpenCodeService{Base: unclear.URL, Password: "secret"}, Client: unclear.Client()}
		state, err := c.Admit(context.Background(), delivery.Routed{}, openCodeRecord("ses_abc123"))
		if state != delivery.AdmissionUncertain || err == nil {
			t.Fatalf("http %d: state %q err %v", status, state, err)
		}
	}
	// A 200 without the admitted message proves nothing either.
	empty := newOpenCodeTestServer(t, http.StatusOK)
	empty.answer = `{}`
	d := harnesskit.OpenCodeAdapter{Service: harnesskit.OpenCodeService{Base: empty.URL, Password: "secret"}, Client: empty.Client()}
	if state, err := d.Admit(context.Background(), delivery.Routed{}, openCodeRecord("ses_abc123")); state != delivery.AdmissionUncertain || err == nil {
		t.Fatalf("empty answer: state %q err %v", state, err)
	}
	// A lost answer is uncertain too: the prompt may sit in the inbox already.
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	e := harnesskit.OpenCodeAdapter{Service: harnesskit.OpenCodeService{Base: dead.URL, Password: "secret"}, Client: &http.Client{Timeout: time.Second}}
	if state, err := e.Admit(context.Background(), delivery.Routed{}, openCodeRecord("ses_abc123")); state != delivery.AdmissionUncertain || err == nil {
		t.Fatalf("lost answer: state %q err %v", state, err)
	}
}

func TestOpenCodeAdapterIsUsedForOpenCodeSessions(t *testing.T) {
	stubOpenCodeModel(t)
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	if code, out, errOut := runTestCLI(t, dir, "start", "work", "--harness", "OpenCode", "--harness-id", "ses_abc"); code != 0 {
		t.Fatalf("start: exit %d (%q %q)", code, out, errOut)
	}
	// Discovery runs on the real machine; either way the adapter is the OpenCode one, so a
	// reply is never printed into a session that cannot read it.
	if _, ok := watching.AdapterFor(&clienv.Env{Dir: dir}, 1).(harnesskit.OpenCodeAdapter); !ok {
		t.Fatalf("an OpenCode session got %T", watching.AdapterFor(&clienv.Env{Dir: dir}, 1))
	}
}

func TestOpenCodeUncertainAnswersAreNotPostedAgain(t *testing.T) {
	answerWith := func(status int, body string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.WriteHeader(status)
			w.Write([]byte(body))
		}
	}
	for name, tc := range map[string]struct {
		answer    func(http.ResponseWriter)
		wantState delivery.Admission
		wantPosts int32
	}{
		// The connection drops before any answer: the prompt may sit in the inbox already.
		"a lost answer": {answer: func(w http.ResponseWriter) {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		}, wantState: delivery.AdmissionUncertain, wantPosts: 1},
		"a 200 with no data": {answer: answerWith(http.StatusOK, `{}`), wantState: delivery.AdmissionUncertain, wantPosts: 1},
		"a conflict":         {answer: answerWith(http.StatusConflict, `{}`), wantState: delivery.AdmissionUncertain, wantPosts: 1},
		"a server error":     {answer: answerWith(http.StatusInternalServerError, `{}`), wantState: delivery.AdmissionUncertain, wantPosts: 1},
		// A refusal delivered nothing, so the next watch posts it again.
		"a refusal": {answer: answerWith(http.StatusForbidden, `{"message":"Authentication required"}`), wantState: delivery.AdmissionQueued, wantPosts: 2},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, dir, item := watchTestSession(t, "the reply text")
			// The record is bound to an OpenCode session, as its plugin callback leaves it.
			store := delivery.NewStore(dir)
			if err := store.Begin(openCodeRecord("ses_abc123")); err != nil {
				t.Fatal(err)
			}
			// Atomic: on a lost answer the client sees the drop before the handler returns.
			var posts atomic.Int32
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				tc.answer(w)
			}))
			t.Cleanup(service.Close)
			a := harnesskit.OpenCodeAdapter{Service: harnesskit.OpenCodeService{Base: service.URL, Password: "secret"}, Client: service.Client()}
			c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
			// Two watches in a row: the second is the next watch after the unclear answer.
			for i := 0; i < 2; i++ {
				if _, _, err := watching.DeliverItems(&c.Env, context.Background(), 1, []delivery.Routed{item}, a); err != nil {
					t.Fatalf("watch %d: %v", i+1, err)
				}
			}
			if got := posts.Load(); got != tc.wantPosts {
				t.Fatalf("posted %d times, want %d", got, tc.wantPosts)
			}
			rec, err := store.Load(1, item.ID)
			if err != nil || rec.State != tc.wantState {
				t.Fatalf("record %+v %v, want %s", rec, err, tc.wantState)
			}
		})
	}
}

func TestOpenCodeAdapterFollowsATakeover(t *testing.T) {
	// A reply recorded before a takeover still names the old OpenCode session. The session is
	// bound to the new one now, so the reply goes there.
	service := newOpenCodeTestServer(t, http.StatusOK)
	a := harnesskit.OpenCodeAdapter{Service: harnesskit.OpenCodeService{Base: service.URL, Password: "secret"}, Client: service.Client(), Session: "ses_new"}
	if state, err := a.Admit(context.Background(), delivery.Routed{}, openCodeRecord("ses_old")); err != nil || state != delivery.AdmissionConfirmed {
		t.Fatalf("admit: state %q err %v", state, err)
	}
	if service.gotPath != "/api/session/ses_new/prompt" {
		t.Fatalf("posted to %q, want the new session", service.gotPath)
	}
}

// An OpenCode session gets a quiet peer item inside the prompt of the item that wakes it: one
// prompt, the order line first, then the quiet line.
func TestOpenCodePromptCarriesTheQuietLine(t *testing.T) {
	var prompts []string
	var mu sync.Mutex
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		prompts = append(prompts, body["text"])
		mu.Unlock()
		w.Write([]byte(`{"data":{"id":"msg_1"}}`))
	}))
	t.Cleanup(service.Close)
	dir := quietBatch(t, quietPeer("peer-2-1", "news", true), quietOrder("go"))
	a := harnesskit.OpenCodeAdapter{Service: harnesskit.OpenCodeService{Base: service.URL, Password: "secret"}, Client: service.Client(), Session: "ses_abc123"}
	if o := runQuietBatch(t, dir, true, a); o.Kind != watching.WatchAcked {
		t.Fatalf("outcome %+v", o)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"ORDER | item-1 | " + quietClock + " | go\nPEER-FYI | peer-2-1 | " + quietClock + " | news"}
	if !slices.Equal(prompts, want) {
		t.Fatalf("prompts %q, want %q", prompts, want)
	}
	if ids := queuedIDs(t, dir); len(ids) != 0 {
		t.Fatalf("queue still holds %v", ids)
	}
}
