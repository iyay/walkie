package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/wire"

	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/report"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

func TestFeedbackDaemonReceiptAndStaleNotice(t *testing.T) {
	s, _, dir, group := feedbackRoutingRig(t, true)
	s.feedbackHTTP = feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "feedback_id": body["feedback_id"], "duplicate": false})
	})
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback useful"})
	if !s.sendNextFeedback(context.Background()) {
		t.Fatal("worker ignored pending submission")
	}
	items, err := report.NewFeedbackStore(dir).Items()
	if err != nil || len(items) != 1 || items[0].State != "sent" {
		t.Fatalf("receipt %+v %v", items, err)
	}
	queued, err := s.out.Items(group)
	if err != nil || len(queued) != 1 {
		t.Fatalf("notices %+v %v", queued, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "feedback-binding"), []byte("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"), 0600); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	for _, it := range queued {
		s.sendPicked(it, nil, "", time.Now())
	}
	s.mu.Unlock()
	queued, err = s.out.Items(group)
	if err != nil || len(queued) != 0 {
		t.Fatal("stale notices survived rebinding")
	}
}

// A pending item saved before the Worker names Apps Script. Its credential is refused, so it
// ends failed and walkie never sends the token there.
func TestFeedbackDaemonFailsOldAppsScriptItemWithoutSending(t *testing.T) {
	s, _, dir, _ := feedbackRoutingRig(t, true)
	requests := 0
	s.feedbackHTTP = feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) { requests++ })
	oldEndpoint := "https://script.google.com/macros/s/old-collector/exec"
	ref := report.FeedbackHash(oldEndpoint + "\x00" + feedbackTestToken)
	item := report.FeedbackItem{ID: strings.Repeat("c", 32), Source: strings.Repeat("d", 64), Endpoint: oldEndpoint, Credential: ref,
		Text: "old note", Harness: "Codex", Version: "test", Origin: feedbackTestOrigin(), State: "pending"}
	files := map[string]any{
		filepath.Join(dir, "feedback", "credentials", ref+".json"): report.FeedbackConfig{Endpoint: oldEndpoint, Token: feedbackTestToken},
		filepath.Join(dir, "feedback", "items", item.ID+".json"):   item,
	}
	for path, value := range files {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if !s.sendNextFeedback(context.Background()) {
		t.Fatal("the old pending item was skipped")
	}
	got, err := report.NewFeedbackStore(dir).Load(item.ID)
	if err != nil || got.State != "failed" || got.Error != "credential_unavailable" || requests != 0 {
		t.Fatalf("old item %+v %v, requests %d", got, err, requests)
	}
}
func TestFeedbackDaemonSlowHTTPDoesNotBlockChat(t *testing.T) {
	s, _, _, group := feedbackRoutingRig(t, true)
	reached := make(chan struct{})
	release := make(chan struct{})
	s.feedbackHTTP = feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) { close(reached); <-release; w.WriteHeader(503) })
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback thought"})
	done := make(chan bool, 1)
	go func() { done <- s.sendNextFeedback(context.Background()) }()
	select {
	case <-reached:
	case <-time.After(2 * time.Second):
		t.Fatal("HTTP not started")
	}
	ping := make(chan daemonapi.Response, 1)
	go func() { ping <- s.handle(wire.Request{Cmd: "ping"}) }()
	select {
	case <-ping:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("feedback HTTP held global daemon lock")
	}
	close(release)
	if !<-done {
		t.Fatal("worker did not finish")
	}
}
func TestFeedbackDaemonTerminalAndShutdown(t *testing.T) {
	s, _, dir, group := feedbackRoutingRig(t, true)
	s.feedbackHTTP = feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_token", "retryable": false})
	})
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback test"})
	if !s.sendNextFeedback(context.Background()) {
		t.Fatal("pending not attempted")
	}
	items, _ := report.NewFeedbackStore(dir).Items()
	if items[0].State != "failed" || s.sendNextFeedback(context.Background()) {
		t.Fatal("terminal error was retried")
	}
	done := make(chan struct{})
	go func() { s.runFeedback(); close(done) }()
	close(s.quit)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker ignored shutdown")
	}
}

func TestFeedbackDaemonRestartAndHTTPShutdown(t *testing.T) {
	s, wa, dir, group := feedbackRoutingRig(t, true)
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback keep across restart"})
	restarted := newServer(dir, "62800000001", wa, delivery.NewLimiter(60, 10, 60))
	reached := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	restarted.feedbackHTTP = feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		close(reached)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	done := make(chan struct{})
	go func() { restarted.runFeedback(); close(done) }()
	select {
	case <-reached:
	case <-time.After(2 * time.Second):
		t.Fatal("restart did not resume queue")
	}
	close(restarted.quit)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not cancel HTTP")
	}
	items, err := report.NewFeedbackStore(dir).Items()
	if err != nil || len(items) != 1 || items[0].State != "pending" {
		t.Fatalf("shutdown lost retry %+v %v", items, err)
	}
}

func TestFeedbackDaemonNoticeOriginChanges(t *testing.T) {
	for _, change := range []string{"account", "removed", "closed", "rebound", "parked"} {
		t.Run(change, func(t *testing.T) {
			s, wa, dir, group := feedbackRoutingRig(t, true)
			s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback original"})
			s.feedbackHTTP = feedbackTestClient(t, feedbackReceiptHandler)
			s.sendNextFeedback(context.Background())
			queued, _ := s.out.Items(group)
			if len(queued) != 1 {
				t.Fatal("no sent notice")
			}
			switch change {
			case "account":
				wa.user = "other-account@s.whatsapp.net"
			case "removed":
				if err := os.RemoveAll(filepath.Join(dir, "sessions", "1")); err != nil {
					t.Fatal(err)
				}
			case "closed":
				if err := clienv.SaveGroups(s.dir, map[string]bool{}, ""); err != nil {
					t.Fatal(err)
				}
			case "rebound":
				if err := statedir.WriteFile(filepath.Join(dir, "sessions", "1", "feedback-binding"), "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"); err != nil {
					t.Fatal(err)
				}
			case "parked":
				// A park that could not save state/groups leaves the group named there.
				if err := addParked(s.dir, workspaces.ParkedGroup{ID: group, Number: 1, Parked: time.Now()}); err != nil {
					t.Fatal(err)
				}
			}
			s.mu.Lock()
			valid := s.feedbackNoticeValid(queued[0].Req)
			s.mu.Unlock()
			if valid {
				t.Fatal("stale feedback notice still has a destination")
			}
		})
	}
}

func TestFeedbackDaemonRetryIgnoresOldCredentialResult(t *testing.T) {
	s, _, dir, group := feedbackRoutingRig(t, true)
	reached := make(chan struct{})
	release := make(chan struct{})
	s.feedbackHTTP = feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		if body["token"] == feedbackTestToken {
			close(reached)
			<-release
			json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_token", "retryable": false})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "feedback_id": body["feedback_id"], "duplicate": false})
	})
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback one submission"})
	done := make(chan bool, 1)
	go func() { done <- s.sendNextFeedback(context.Background()) }()
	select {
	case <-reached:
	case <-time.After(time.Second):
		t.Fatal("old attempt not started")
	}
	store := report.NewFeedbackStore(dir)
	items, _ := store.Items()
	id := items[0].ID
	if err := store.Configure(context.Background(), feedbackTestEndpoint, feedbackTestToken+"-replacement"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Retry(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done
	item, err := store.Load(id)
	if err != nil || item.State != "pending" {
		t.Fatalf("old result overwrote explicit retry: %s %v", item.State, err)
	}
	if !s.sendNextFeedback(context.Background()) {
		t.Fatal("corrected retry not attempted")
	}
	item, err = store.Load(id)
	if err != nil || item.State != "sent" {
		t.Fatalf("corrected token result %s %v", item.State, err)
	}
}

// The collector says yes to whatever it is sent.
func feedbackReceiptHandler(w http.ResponseWriter, r *http.Request) {
	var body map[string]string
	json.NewDecoder(r.Body).Decode(&body)
	json.NewEncoder(w).Encode(map[string]any{"ok": true, "feedback_id": body["feedback_id"], "duplicate": false})
}

const (
	feedbackThanks = "Your feedback has been sent. Thank you."
	writingEmoji   = "✍️"
	thanksEmoji    = "🙏🏻"
)

// feedbackReactionsNow is what the fake WhatsApp holds after the reaction worker has had time to run.
func feedbackReactionsNow(wa *fakeWA) []string {
	time.Sleep(60 * time.Millisecond)
	wa.mu.Lock()
	defer wa.mu.Unlock()
	return slices.Clone(wa.reactions)
}

// sendQueued runs the outbox step for every item that waits in the group.
func sendQueued(t *testing.T, s *server, group string) []delivery.OutboxItem {
	t.Helper()
	queued, err := s.out.Items(group)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	for _, it := range queued {
		s.sendPicked(it, nil, "", time.Now())
	}
	s.mu.Unlock()
	return queued
}

func feedbackTexts(wa *fakeWA) []string {
	wa.mu.Lock()
	defer wa.mu.Unlock()
	return slices.Clone(wa.sent)
}

func TestFeedbackReactionAcceptReactsAndSendsNoText(t *testing.T) {
	s, wa, _, group := feedbackRoutingRig(t, true)
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback useful"})
	if got := reactionsSoon(t, wa, 1); !slices.Equal(got, []string{group + " F1 " + writingEmoji}) {
		t.Fatalf("reactions %q", got)
	}
	// The same message again: the store holds it, so nothing new goes out.
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback useful"})
	if got := feedbackReactionsNow(wa); len(got) != 1 {
		t.Fatalf("duplicate reacted again: %q", got)
	}
	if sent := feedbackTexts(wa); len(sent) != 0 {
		t.Fatalf("accept sent text: %q", sent)
	}
	if queued, _ := s.out.Items(group); len(queued) != 0 {
		t.Fatalf("accept queued a notice: %+v", queued)
	}
}

func TestFeedbackReactionSentAtOnceThanksOnceAndQuotes(t *testing.T) {
	s, wa, dir, group := feedbackRoutingRig(t, true)
	var raw []string
	s.feedbackHTTP = feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		raw = append(raw, string(b))
		r.Body = io.NopCloser(bytes.NewReader(b))
		feedbackReceiptHandler(w, r)
	})
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback useful"})
	s.sendNextFeedback(context.Background())
	queued := sendQueued(t, s, group)
	if len(queued) != 1 {
		t.Fatalf("queued %+v", queued)
	}
	if sent := feedbackTexts(wa); !slices.Equal(sent, []string{"text " + group + " " + feedbackThanks}) {
		t.Fatalf("texts %q", sent)
	}
	if len(wa.quotes) != 1 || wa.quotes[0] != (wire.QuoteRef{ID: "F1", Text: "useful", Sender: s.selfJID()}) {
		t.Fatalf("quotes %+v", wa.quotes)
	}
	want := []string{group + " F1 " + writingEmoji, group + " " + queued[0].ID + " " + thanksEmoji, group + " F1 "}
	if got := reactionsSoon(t, wa, 3); !slices.Equal(got, want) {
		t.Fatalf("reactions %q, want %q", got, want)
	}
	// Nothing is left to say for this state: no second notice, no second reaction.
	s.sendNextFeedback(context.Background())
	if again, _ := s.out.Items(group); len(again) != 0 {
		t.Fatalf("second notice %+v", again)
	}
	// The record keeps the message ID, but the collector never sees it.
	if items, _ := report.NewFeedbackStore(dir).Items(); len(items) != 1 || items[0].MessageID != "F1" {
		t.Fatalf("record %+v", items)
	}
	if len(raw) != 1 || strings.Contains(raw[0], "F1") || strings.Contains(raw[0], "message") {
		t.Fatalf("collector request %q", raw)
	}
}

func TestFeedbackReactionSentAfterRetryGapThanksOnce(t *testing.T) {
	s, wa, dir, group := feedbackRoutingRig(t, true)
	calls := 0
	s.feedbackHTTP = feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "busy", "retryable": true})
			return
		}
		feedbackReceiptHandler(w, r)
	})
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback useful"})
	s.sendNextFeedback(context.Background())
	if queued, _ := s.out.Items(group); len(queued) != 0 {
		t.Fatalf("a retry gap sent a notice: %+v", queued)
	}
	store := report.NewFeedbackStore(dir)
	items, _ := store.Items()
	if items[0].State != "pending" {
		t.Fatalf("state %q", items[0].State)
	}
	if _, err := store.Update(context.Background(), items[0].ID, func(rec *report.FeedbackItem) error { rec.Next = time.Now(); return nil }); err != nil {
		t.Fatal(err)
	}
	s.sendNextFeedback(context.Background())
	queued := sendQueued(t, s, group)
	if len(queued) != 1 {
		t.Fatalf("queued %+v", queued)
	}
	if sent := feedbackTexts(wa); !slices.Equal(sent, []string{"text " + group + " " + feedbackThanks}) {
		t.Fatalf("texts %q", sent)
	}
	if got := reactionsSoon(t, wa, 3); len(got) != 3 || got[1] != group+" "+queued[0].ID+" "+thanksEmoji {
		t.Fatalf("reactions %q", got)
	}
}

func TestFeedbackReactionSentAfterRestartThanksAndRemovesWriting(t *testing.T) {
	s, wa, dir, group := feedbackRoutingRig(t, true)
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback keep across restart"})
	reactionsSoon(t, wa, 1)
	restarted := newServer(dir, "62800000001", wa, delivery.NewLimiter(60, 10, 60))
	restarted.feedbackHTTP = feedbackTestClient(t, feedbackReceiptHandler)
	restarted.sendNextFeedback(context.Background())
	queued := sendQueued(t, restarted, group)
	if len(queued) != 1 {
		t.Fatalf("queued %+v", queued)
	}
	want := []string{group + " F1 " + writingEmoji, group + " " + queued[0].ID + " " + thanksEmoji, group + " F1 "}
	if got := reactionsSoon(t, wa, 3); !slices.Equal(got, want) {
		t.Fatalf("reactions %q, want %q", got, want)
	}
	if len(wa.quotes) != 1 || wa.quotes[0].ID != "F1" {
		t.Fatalf("quotes %+v", wa.quotes)
	}
}

func TestFeedbackReactionFailedKeepsTextAndWriting(t *testing.T) {
	s, wa, dir, group := feedbackRoutingRig(t, true)
	s.feedbackHTTP = feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_token", "retryable": false})
	})
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback useful"})
	s.sendNextFeedback(context.Background())
	sendQueued(t, s, group)
	items, _ := report.NewFeedbackStore(dir).Items()
	want := "text " + group + " Feedback " + items[0].ID + " could not be sent (invalid_token). Ask the maintainer to correct setup, then retry this ID."
	if sent := feedbackTexts(wa); !slices.Equal(sent, []string{want}) {
		t.Fatalf("texts %q", sent)
	}
	if got := feedbackReactionsNow(wa); !slices.Equal(got, []string{group + " F1 " + writingEmoji}) {
		t.Fatalf("a failure changed reactions: %q", got)
	}
	if len(wa.quotes) != 0 {
		t.Fatalf("failed text was quoted: %+v", wa.quotes)
	}
}

func TestFeedbackReactionBindingChangedBeforeSendGetsNothing(t *testing.T) {
	s, wa, dir, group := feedbackRoutingRig(t, true)
	s.feedbackHTTP = feedbackTestClient(t, feedbackReceiptHandler)
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback useful"})
	s.sendNextFeedback(context.Background())
	if err := statedir.WriteFile(filepath.Join(dir, "sessions", "1", "feedback-binding"), "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"); err != nil {
		t.Fatal(err)
	}
	sendQueued(t, s, group)
	if sent := feedbackTexts(wa); len(sent) != 0 {
		t.Fatalf("stale thank-you sent: %q", sent)
	}
	if got := feedbackReactionsNow(wa); !slices.Equal(got, []string{group + " F1 " + writingEmoji}) {
		t.Fatalf("stale thank-you reacted: %q", got)
	}
}

func TestFeedbackReactionThankYouNotTakenGetsNoReaction(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		s, wa, _, group := feedbackRoutingRig(t, true)
		s.feedbackHTTP = feedbackTestClient(t, feedbackReceiptHandler)
		s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback useful"})
		s.sendNextFeedback(context.Background())
		wa.mu.Lock()
		wa.sendErr = errors.New("refused")
		wa.mu.Unlock()
		sendQueued(t, s, group)
		if got := feedbackReactionsNow(wa); !slices.Equal(got, []string{group + " F1 " + writingEmoji}) {
			t.Fatalf("a refused thank-you reacted: %q", got)
		}
		// It waits for its next try; the ✍️ stays until it goes out.
		if left, _ := s.out.Items(group); len(left) != 1 || left[0].Tries != 1 {
			t.Fatalf("outbox %+v", left)
		}
	})
	t.Run("maybe sent", func(t *testing.T) {
		old := outboxSendTimeout
		outboxSendTimeout = 10 * time.Millisecond
		t.Cleanup(func() { outboxSendTimeout = old })
		s, wa, _, group := feedbackRoutingRig(t, true)
		s.feedbackHTTP = feedbackTestClient(t, feedbackReceiptHandler)
		s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback useful"})
		s.sendNextFeedback(context.Background())
		wa.hang = true
		sendQueued(t, s, group)
		if got := feedbackReactionsNow(wa); !slices.Equal(got, []string{group + " F1 " + writingEmoji}) {
			t.Fatalf("a maybe-sent thank-you reacted: %q", got)
		}
		if left, _ := s.out.Items(group); len(left) != 0 {
			t.Fatalf("a maybe-sent thank-you would go twice: %+v", left)
		}
	})
}

func TestFeedbackReactionFullQueueStillSendsTheThankYou(t *testing.T) {
	s, wa, _, group := feedbackRoutingRig(t, true)
	s.feedbackHTTP = feedbackTestClient(t, feedbackReceiptHandler)
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback useful"})
	reactionsSoon(t, wa, 1)
	s.feedbackHTTP = feedbackTestClient(t, feedbackReceiptHandler)
	s.sendNextFeedback(context.Background())
	// A queue of one with no worker is full after one job.
	s.orders.Jobs = make(chan orderbook.ReactJob, 1)
	s.orders.Jobs <- orderbook.ReactJob{}
	sendQueued(t, s, group)
	if sent := feedbackTexts(wa); !slices.Equal(sent, []string{"text " + group + " " + feedbackThanks}) {
		t.Fatalf("texts %q", sent)
	}
	if left, _ := s.out.Items(group); len(left) != 0 {
		t.Fatalf("a dropped reaction kept the thank-you: %+v", left)
	}
	if got := feedbackReactionsNow(wa); len(got) != 1 {
		t.Fatalf("a full queue still reacted: %q", got)
	}
}

func TestFeedbackReactionOldItemWithoutMessageIDThanksUnquoted(t *testing.T) {
	s, wa, dir, group := feedbackRoutingRig(t, true)
	s.feedbackHTTP = feedbackTestClient(t, feedbackReceiptHandler)
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback useful"})
	reactionsSoon(t, wa, 1)
	store := report.NewFeedbackStore(dir)
	items, _ := store.Items()
	// A record saved before the field existed has no message ID.
	if _, err := store.Update(context.Background(), items[0].ID, func(rec *report.FeedbackItem) error { rec.MessageID = ""; return nil }); err != nil {
		t.Fatal(err)
	}
	s.sendNextFeedback(context.Background())
	queued := sendQueued(t, s, group)
	if len(queued) != 1 {
		t.Fatalf("queued %+v", queued)
	}
	if sent := feedbackTexts(wa); !slices.Equal(sent, []string{"text " + group + " " + feedbackThanks}) {
		t.Fatalf("texts %q", sent)
	}
	if len(wa.quotes) != 0 {
		t.Fatalf("old item was quoted: %+v", wa.quotes)
	}
	want := []string{group + " F1 " + writingEmoji, group + " " + queued[0].ID + " " + thanksEmoji}
	if got := feedbackReactionsNow(wa); !slices.Equal(got, want) {
		t.Fatalf("reactions %q, want %q", got, want)
	}
}
