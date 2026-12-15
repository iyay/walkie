package report

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type feedbackTransport func(*http.Request) (*http.Response, error)

func (f feedbackTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func feedbackTestClient(t *testing.T, handler http.HandlerFunc) *FeedbackClient {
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
	return NewFeedbackClient(transport)
}
func feedbackTestItem() FeedbackItem {
	return FeedbackItem{ID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Endpoint: feedbackTestEndpoint, Text: "=1+1\nkeep this", Harness: "Codex", Version: "test", Origin: feedbackTestOrigin()}
}
func TestFeedbackClientReceiptAndMetadata(t *testing.T) {
	item := feedbackTestItem()
	client := feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if len(body) != 5 || body["feedback_text"] != item.Text || body["token"] != feedbackTestToken || body["feedback_id"] != item.ID {
			t.Errorf("unexpected payload fields: %+v", body)
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "feedback_id": item.ID, "duplicate": false})
	})
	result := client.Send(context.Background(), item, FeedbackConfig{Endpoint: feedbackTestEndpoint, Token: feedbackTestToken})
	if !result.OK {
		t.Fatalf("valid receipt: %+v", result)
	}
}
func TestFeedbackClientPayloadHoldsNoMessageID(t *testing.T) {
	item := feedbackTestItem()
	item.MessageID = "3EB0LOCALMESSAGE"
	client := feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), item.MessageID) || strings.Contains(string(b), "message") {
			t.Errorf("payload carries the message ID: %s", b)
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "feedback_id": item.ID, "duplicate": false})
	})
	if result := client.Send(context.Background(), item, FeedbackConfig{Endpoint: feedbackTestEndpoint, Token: feedbackTestToken}); !result.OK {
		t.Fatalf("receipt %+v", result)
	}
}
func TestFeedbackClientRejectsFalseReceipts(t *testing.T) {
	for _, body := range []string{`{"ok":true}`, `{"ok":true,"feedback_id":"wrong","duplicate":false}`, `{"ok":false,"error":"invalid_token","retryable":false}`, `<html>login</html>`, `{"ok":true,"feedback_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","duplicate":false} garbage`} {
		t.Run(body, func(t *testing.T) {
			client := feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) })
			result := client.Send(context.Background(), feedbackTestItem(), FeedbackConfig{Endpoint: feedbackTestEndpoint, Token: feedbackTestToken})
			if result.OK {
				t.Fatal("false saved receipt")
			}
			if body == `{"ok":false,"error":"invalid_token","retryable":false}` && result.Retryable {
				t.Fatal("retrying invalid credentials forever")
			}
		})
	}
}

func TestFeedbackClientRedirectAndFailureBoundaries(t *testing.T) {
	// The Worker answers the POST itself, so any redirect is refused before a second request
	// leaves walkie. The test server stands in for every host, so one visit means none.
	redirects := []struct {
		status int
		target string
	}{
		{http.StatusFound, "https://script.googleusercontent.com/receipt"},
		{http.StatusFound, "http://script.googleusercontent.com/receipt"},
		{http.StatusFound, "https://elsewhere.invalid/receipt"},
		{http.StatusTemporaryRedirect, "https://elsewhere.invalid/receipt"},
		{http.StatusSeeOther, "/receipt"},
	}
	for _, redirect := range redirects {
		t.Run(fmt.Sprintf("%d %s", redirect.status, redirect.target), func(t *testing.T) {
			visits := 0
			client := feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				visits++
				if visits == 1 {
					http.Redirect(w, r, redirect.target, redirect.status)
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"ok": true, "feedback_id": feedbackTestItem().ID, "duplicate": true})
			})
			result := client.Send(context.Background(), feedbackTestItem(), FeedbackConfig{Endpoint: feedbackTestEndpoint, Token: feedbackTestToken})
			if result.OK || result.Retryable || result.Code != "redirect_refused" || visits != 1 {
				t.Fatalf("feedback followed the redirect: %+v, %d visits", result, visits)
			}
			visits = 0
			if got := client.SendTelemetry(context.Background(), feedbackTestEndpoint, telemetryRedirectReport()); got != telemetryKeep || visits != 1 {
				t.Fatalf("usage counts followed the redirect: %v, %d visits", got, visits)
			}
		})
	}
	for _, status := range []int{401, 429, 503} {
		client := feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) })
		r := client.Send(context.Background(), feedbackTestItem(), FeedbackConfig{Endpoint: feedbackTestEndpoint, Token: feedbackTestToken})
		if r.OK || r.Retryable != (status != 401) {
			t.Fatalf("HTTP %d: %+v", status, r)
		}
	}
	client := feedbackTestClient(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 16385)) })
	if r := client.Send(context.Background(), feedbackTestItem(), FeedbackConfig{Endpoint: feedbackTestEndpoint, Token: feedbackTestToken}); r.OK || !r.Retryable {
		t.Fatal("accepted oversized response")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if r := client.Send(ctx, feedbackTestItem(), FeedbackConfig{Endpoint: feedbackTestEndpoint, Token: feedbackTestToken}); r.OK || !r.Retryable {
		t.Fatal("cancelled request lost retry")
	}
}

func telemetryRedirectReport() TelemetryReport {
	return TelemetryReport{Kind: "telemetry", InstallID: "0f3a9c1e5b7d2f4a6c8e0b1d3f5a7c9e", Day: "2026-11-09", Version: "test", OS: "darwin", Arch: "arm64"}
}
