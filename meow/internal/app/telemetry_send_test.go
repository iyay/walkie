package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	"walkie/internal/report"
	"walkie/internal/wire"
)

// telemetrySendRig is a daemon with one finished day waiting to be sent.
func telemetrySendRig(t *testing.T, env map[string]string) (*server, *report.TelemetryStore, time.Time) {
	t.Helper()
	s, _, dir := newTestServer(t)
	store := newTestTelemetryStore(t, dir, env, telemetryTestDay(9))
	store.Count("commands", "send")
	store.Count("sessions", "claude")
	s.telemetry = store
	return s, store, telemetryTestDay(10).at
}

func telemetryPendingDays(t *testing.T, store *report.TelemetryStore, now time.Time) int {
	t.Helper()
	copy := *store
	copy.Now = func() time.Time { return now }
	got, err := copy.Pending()
	if err != nil {
		t.Fatal(err)
	}
	return len(got)
}

func TestTelemetrySendKeepsDayUnlessReceiptSettlesIt(t *testing.T) {
	echo := func(w http.ResponseWriter, r *http.Request, change func(map[string]any)) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		receipt := map[string]any{"ok": true, "install_id": body["install_id"], "day": body["day"], "duplicate": false}
		change(receipt)
		json.NewEncoder(w).Encode(receipt)
	}
	cases := map[string]struct {
		handler http.HandlerFunc
		// hold builds a handler that stays until release closes, for a server that never answers.
		hold func(release <-chan struct{}) http.HandlerFunc
		// wait is how long the daemon may use for the send; zero means one second.
		wait time.Duration
		kept bool
	}{
		"matching receipt": {handler: func(w http.ResponseWriter, r *http.Request) { echo(w, r, func(map[string]any) {}) }},
		"duplicate receipt": {handler: func(w http.ResponseWriter, r *http.Request) {
			echo(w, r, func(m map[string]any) { m["duplicate"] = true })
		}},
		"terminal error": {handler: func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"ok":false,"error":"invalid_day","retryable":false}`))
		}},
		"retryable error": {kept: true, handler: func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"ok":false,"error":"busy","retryable":true}`))
		}},
		"HTTP 500":       {kept: true, handler: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }},
		"malformed JSON": {kept: true, handler: func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"ok":tru`)) }},
		"body over 16 KiB": {kept: true, handler: func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"ok":true,"pad":"` + strings.Repeat("x", 16400) + `"}`))
		}},
		"wrong install ID": {kept: true, handler: func(w http.ResponseWriter, r *http.Request) {
			echo(w, r, func(m map[string]any) { m["install_id"] = strings.Repeat("0", 32) })
		}},
		"wrong day": {kept: true, handler: func(w http.ResponseWriter, r *http.Request) {
			echo(w, r, func(m map[string]any) { m["day"] = "2026-11-08" })
		}},
		"redirect to another host": {kept: true, handler: func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://example.com/elsewhere", http.StatusFound)
		}},
		"timeout": {kept: true, wait: 200 * time.Millisecond, hold: func(release <-chan struct{}) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				// The handler never reads the body, so the server cannot see the client leave.
				// The test frees it when it ends, so closing the server does not wait.
				select {
				case <-r.Context().Done():
				case <-release:
				}
			}
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s, store, now := telemetrySendRig(t, map[string]string{})
			handler := c.handler
			release := make(chan struct{})
			if c.hold != nil {
				handler = c.hold(release)
			}
			s.telemetryHTTP = feedbackTestClient(t, handler)
			// Cleanups run last in, first out: this one frees the handler before the server closes.
			t.Cleanup(func() { close(release) })
			wait := c.wait
			if wait == 0 {
				wait = time.Second
			}
			ctx, cancel := context.WithTimeout(context.Background(), wait)
			defer cancel()
			s.telemetrySendDue(ctx, now)
			if got := telemetryPendingDays(t, store, now); (got == 1) != c.kept {
				t.Fatalf("pending days = %d, want kept=%v", got, c.kept)
			}
		})
	}
}

func TestTelemetrySendConnectionErrorKeepsDay(t *testing.T) {
	s, store, now := telemetrySendRig(t, map[string]string{})
	store.Endpoint = "https://127.0.0.1:1/macros/s/closed/exec"
	s.telemetryHTTP = report.NewFeedbackClient(nil)
	s.telemetrySendDue(context.Background(), now)
	if got := telemetryPendingDays(t, store, now); got != 1 {
		t.Fatalf("pending days = %d after a connection error, want 1", got)
	}
}

func TestTelemetrySendBodyMatchesSpecAndHoldsNoLock(t *testing.T) {
	s, store, now := telemetrySendRig(t, map[string]string{})
	var body map[string]json.RawMessage
	lockFree := false
	s.telemetryHTTP = feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if s.mu.TryLock() {
			lockFree = true
			s.mu.Unlock()
		}
		data, _ := io.ReadAll(r.Body)
		json.Unmarshal(data, &body)
		var id, day string
		json.Unmarshal(body["install_id"], &id)
		json.Unmarshal(body["day"], &day)
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "install_id": id, "day": day, "duplicate": false})
	})
	s.telemetrySendDue(context.Background(), now)
	var keys []string
	for k := range body {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != "arch,commands,day,errors,groups,install_id,kind,os,sessions,walkie_version" {
		t.Fatalf("request fields = %v", keys)
	}
	if string(body["kind"]) != `"telemetry"` || string(body["day"]) != `"2026-11-09"` || string(body["commands"]) != `{"send":1}` || string(body["sessions"]) != `{"claude":1}` || string(body["errors"]) != `{}` || string(body["groups"]) != `{}` {
		t.Fatalf("request body = %s", body)
	}
	if !lockFree {
		t.Fatal("the daemon lock was held during the telemetry request")
	}
	if got := telemetryPendingDays(t, store, now); got != 0 {
		t.Fatalf("pending days = %d after a good receipt", got)
	}
}

func TestTelemetryDaemonEnvironmentStopsSendingAndShowsInStatus(t *testing.T) {
	s, store, now := telemetrySendRig(t, map[string]string{})
	store.Getenv = func(key string) string { return map[string]string{"DO_NOT_TRACK": "1"}[key] }
	asked := false
	s.telemetryHTTP = feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) { asked = true })
	s.telemetrySendDue(context.Background(), now)
	if asked {
		t.Fatal("the daemon sent telemetry while its environment turned it off")
	}
	if r := answerSoon(t, s, wire.Request{Cmd: "status"}); r.Parts["telemetry"] != "off (environment)" {
		t.Fatalf("status parts = %v, want telemetry off (environment)", r.Parts)
	}
}

func TestTelemetryLoopStopsOnQuit(t *testing.T) {
	s, _, _ := telemetrySendRig(t, map[string]string{})
	s.telemetryHTTP = feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
	done := make(chan struct{})
	go func() { s.runTelemetry(); close(done) }()
	s.quitOnce.Do(func() { close(s.quit) })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runTelemetry kept running after quit")
	}
}

// Feedback has its own endpoint and token. Neither may ever ride along with telemetry.
func TestTelemetrySendNeverUsesTheFeedbackConfig(t *testing.T) {
	s, store, now := telemetrySendRig(t, map[string]string{})
	if err := report.NewFeedbackStore(s.dir).Configure(context.Background(), feedbackTestEndpoint, feedbackTestToken); err != nil {
		t.Fatal(err)
	}
	var host, body string
	s.telemetryHTTP = feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		host, body = r.Host, string(data)
		w.WriteHeader(500)
	})
	s.telemetrySendDue(context.Background(), now)
	if host != "telemetry.example.workers.dev" || strings.Contains(body, feedbackTestToken) || strings.Contains(body, "collector.example") {
		t.Fatalf("telemetry went to %q with %s", host, body)
	}
	if store.Endpoint != telemetryTestEndpoint {
		t.Fatalf("store endpoint = %q", store.Endpoint)
	}
}
