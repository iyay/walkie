package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/buildinfo"
	"walkie/internal/cmdline"
	"walkie/internal/report"
	"walkie/internal/wire"
)

const feedbackBuiltInTestEndpoint = "https://built-in.example.workers.dev/"
const feedbackBuiltInTestToken = "built-in-fake-feedback-token-not-a-secret"

// setFeedbackBuiltIn sets the build-time values for one test, the way the release build does.
func setFeedbackBuiltIn(t *testing.T, endpoint, token string) {
	t.Helper()
	oldEndpoint, oldToken := buildinfo.FeedbackEndpoint, buildinfo.FeedbackToken
	buildinfo.FeedbackEndpoint, buildinfo.FeedbackToken = endpoint, token
	t.Cleanup(func() { buildinfo.FeedbackEndpoint, buildinfo.FeedbackToken = oldEndpoint, oldToken })
}

// stateHoldsText says whether any file under dir holds the text. A secret must not be written
// to disk just because it was built in.
func stateHoldsText(t *testing.T, dir, text string) bool {
	t.Helper()
	found := false
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err == nil && bytes.Contains(data, []byte(text)) {
			found = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestFeedbackBuiltInFallbackAndPrecedence(t *testing.T) {
	userEndpoint := "https://user.example.workers.dev/"
	userToken := feedbackTestToken
	for _, tc := range []struct {
		name             string
		endpoint, token  string
		user             bool
		corruptUser      bool
		wantCfg          report.FeedbackConfig
		wantSource       string
		wantInactive     bool
		forbiddenInError []string
	}{
		{name: "both built in and no user config", endpoint: feedbackBuiltInTestEndpoint, token: feedbackBuiltInTestToken, wantCfg: report.FeedbackConfig{Endpoint: feedbackBuiltInTestEndpoint, Token: feedbackBuiltInTestToken}, wantSource: "built in"},
		{name: "user config wins over built in", endpoint: feedbackBuiltInTestEndpoint, token: feedbackBuiltInTestToken, user: true, wantCfg: report.FeedbackConfig{Endpoint: userEndpoint, Token: userToken}, wantSource: "configured"},
		{name: "no built in and user config", user: true, wantCfg: report.FeedbackConfig{Endpoint: userEndpoint, Token: userToken}, wantSource: "configured"},
		{name: "built in without endpoint", token: feedbackBuiltInTestToken, wantInactive: true},
		{name: "built in without token", endpoint: feedbackBuiltInTestEndpoint, wantInactive: true},
		{name: "nothing built in and nothing configured", wantInactive: true},
		{name: "built in endpoint is not a collector", endpoint: "https://elsewhere.invalid/macros/s/built-in-test/exec", token: feedbackBuiltInTestToken, wantInactive: true},
		{name: "built in token too short", endpoint: feedbackBuiltInTestEndpoint, token: "short", wantInactive: true},
		{name: "built in token with a newline", endpoint: feedbackBuiltInTestEndpoint, token: feedbackBuiltInTestToken + "\n", wantInactive: true},
		// A config the user made but broke is still their choice, so the built-in pair never
		// takes over; only a user with no config at all gets it.
		{name: "broken user config stays inactive", endpoint: feedbackBuiltInTestEndpoint, token: feedbackBuiltInTestToken, corruptUser: true, wantInactive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setFeedbackBuiltIn(t, tc.endpoint, tc.token)
			s := report.NewFeedbackStore(t.TempDir())
			if tc.user {
				if err := s.Configure(context.Background(), userEndpoint, userToken); err != nil {
					t.Fatal(err)
				}
			}
			if tc.corruptUser {
				if err := os.MkdirAll(s.Root, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(s.Root, "config.json"), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cfg, source, err := s.Resolve()
			got, cfgErr := s.Config()
			if tc.wantInactive {
				if err != report.ErrFeedbackInactive || cfgErr != report.ErrFeedbackInactive {
					t.Fatalf("expected inactive, got %v %v", err, cfgErr)
				}
				for _, secret := range []string{tc.token, userToken} {
					if secret != "" && strings.Contains(err.Error(), secret) {
						t.Fatal("error holds the token")
					}
				}
				return
			}
			if err != nil || cfgErr != nil || cfg != tc.wantCfg || got != tc.wantCfg || source != tc.wantSource {
				t.Fatalf("resolve %+v %q %v, config %+v %v", cfg, source, err, got, cfgErr)
			}
		})
	}
}

func TestFeedbackBuiltInAcceptKeepsTokenOffDisk(t *testing.T) {
	setFeedbackBuiltIn(t, feedbackBuiltInTestEndpoint, feedbackBuiltInTestToken)
	dir := t.TempDir()
	s := report.NewFeedbackStore(dir)
	rec, err := s.Accept(context.Background(), feedbackTestOrigin(), "source-a", "built in works", "Codex", "test")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Endpoint != feedbackBuiltInTestEndpoint || rec.State != "pending" {
		t.Fatalf("saved %+v", rec)
	}
	cfg, err := s.Credential(rec)
	if err != nil || cfg.Token != feedbackBuiltInTestToken || cfg.Endpoint != feedbackBuiltInTestEndpoint {
		t.Fatalf("credential for a built in submission: %v", err)
	}
	if stateHoldsText(t, dir, feedbackBuiltInTestToken) {
		t.Fatal("built in token was written to the state folder")
	}
	// A later user setup must not change which token the saved submission uses.
	if err := s.Configure(context.Background(), feedbackTestEndpoint, feedbackTestToken); err != nil {
		t.Fatal(err)
	}
	saved, err := s.Load(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cfg, err = s.Credential(saved); err != nil || cfg.Token != feedbackBuiltInTestToken {
		t.Fatal("user setup changed the credential of a saved submission")
	}
}

func TestFeedbackBuiltInCredentialUnavailableWhenBuildLosesIt(t *testing.T) {
	setFeedbackBuiltIn(t, feedbackBuiltInTestEndpoint, feedbackBuiltInTestToken)
	dir := t.TempDir()
	rec, err := report.NewFeedbackStore(dir).Accept(context.Background(), feedbackTestOrigin(), "source-a", "text", "Codex", "test")
	if err != nil {
		t.Fatal(err)
	}
	setFeedbackBuiltIn(t, "", "")
	if _, err := report.NewFeedbackStore(dir).Credential(rec); err == nil || strings.Contains(err.Error(), feedbackBuiltInTestToken) {
		t.Fatalf("credential for a build without the values: %v", err)
	}
}

func TestFeedbackBuiltInRetryUsesBuiltInCredential(t *testing.T) {
	setFeedbackBuiltIn(t, feedbackBuiltInTestEndpoint, feedbackBuiltInTestToken)
	ctx := context.Background()
	s := report.NewFeedbackStore(t.TempDir())
	rec, err := s.Accept(ctx, feedbackTestOrigin(), "source-a", "text", "Codex", "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, rec.ID, func(r *report.FeedbackItem) error { r.State = "failed"; r.Error = "invalid_token"; return nil }); err != nil {
		t.Fatal(err)
	}
	retried, err := s.Retry(ctx, rec.ID)
	if err != nil || retried.State != "pending" || retried.Error != "" {
		t.Fatalf("retry %+v %v", retried, err)
	}
	if cfg, err := s.Credential(retried); err != nil || cfg.Token != feedbackBuiltInTestToken {
		t.Fatalf("credential after retry: %v", err)
	}
}

func TestFeedbackBuiltInDaemonSendsBuiltInToken(t *testing.T) {
	setFeedbackBuiltIn(t, feedbackBuiltInTestEndpoint, feedbackBuiltInTestToken)
	s, _, dir, group := feedbackRoutingRig(t, false)
	var sentToken, sentTo string
	s.feedbackHTTP = feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		sentToken, sentTo = body["token"], r.Host
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "feedback_id": body["feedback_id"], "duplicate": false})
	})
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback no setup needed"})
	if !s.sendNextFeedback(context.Background()) {
		t.Fatal("worker ignored the pending submission")
	}
	items, err := report.NewFeedbackStore(dir).Items()
	if err != nil || len(items) != 1 || items[0].State != "sent" {
		t.Fatalf("items %+v %v", items, err)
	}
	if sentToken != feedbackBuiltInTestToken || sentTo != "built-in.example.workers.dev" {
		t.Fatalf("request went to %q with a different token", sentTo)
	}
	if stateHoldsText(t, dir, feedbackBuiltInTestToken) {
		t.Fatal("built in token was written to the state folder")
	}
}

func TestFeedbackBuiltInMissingValuesKeepFeedbackInactive(t *testing.T) {
	for _, tc := range []struct{ name, endpoint, token string }{
		{"no endpoint", "", feedbackBuiltInTestToken},
		{"no token", feedbackBuiltInTestEndpoint, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setFeedbackBuiltIn(t, tc.endpoint, tc.token)
			s, _, dir, group := feedbackRoutingRig(t, false)
			s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback anyone there"})
			items, err := report.NewFeedbackStore(dir).Items()
			if err != nil || len(items) != 0 {
				t.Fatalf("saved feedback without a full built in setup: %+v %v", items, err)
			}
		})
	}
}

func TestFeedbackBuiltInStatusNamesTheSource(t *testing.T) {
	for _, tc := range []struct {
		name            string
		endpoint, token string
		configure       bool
		want            string
	}{
		{"built in", feedbackBuiltInTestEndpoint, feedbackBuiltInTestToken, false, "Feedback source: built in"},
		{"configured wins", feedbackBuiltInTestEndpoint, feedbackBuiltInTestToken, true, "Feedback source: configured"},
		{"configured only", "", "", true, "Feedback source: configured"},
		{"nothing", "", "", false, "Feedback source: none"},
		{"half built in", feedbackBuiltInTestEndpoint, "", false, "Feedback source: none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setFeedbackBuiltIn(t, tc.endpoint, tc.token)
			dir := t.TempDir()
			t.Setenv("WALKIE_STATE", dir)
			if tc.configure {
				if err := report.NewFeedbackStore(dir).Configure(context.Background(), feedbackTestEndpoint, feedbackTestToken); err != nil {
					t.Fatal(err)
				}
			}
			var out, errOut bytes.Buffer
			code := cmdline.RunCLI(context.Background(), []string{"feedback", "status"}, strings.NewReader(""), &out, &errOut)
			text := out.String() + errOut.String()
			if code != 0 || !strings.Contains(out.String(), tc.want) {
				t.Fatalf("status %d: %q", code, text)
			}
			for _, secret := range []string{feedbackBuiltInTestToken, feedbackTestToken} {
				if strings.Contains(text, secret) {
					t.Fatal("status printed a token")
				}
			}
		})
	}
}

const feedbackTestToken = "test-only-feedback-token-not-a-secret"

func feedbackTestOrigin() report.FeedbackOrigin {
	return report.FeedbackOrigin{Account: "local-account", Chat: "120363000000000001@g.us", Session: 1, Binding: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
}

const feedbackTestEndpoint = "https://collector.example.workers.dev/"

func feedbackTestClient(t *testing.T, handler http.HandlerFunc) *report.FeedbackClient {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	target, _ := url.Parse(srv.URL)
	transport := feedbackTransport(func(r *http.Request) (*http.Response, error) {
		clone := r.Clone(r.Context())
		u := *r.URL
		u.Scheme = target.Scheme
		u.Host = target.Host
		clone.URL = &u
		return srv.Client().Transport.RoundTrip(clone)
	})
	return report.NewFeedbackClient(transport)
}

type feedbackTransport func(*http.Request) (*http.Response, error)

func (f feedbackTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
