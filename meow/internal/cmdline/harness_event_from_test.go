package cmdline

import (
	"fmt"
	"testing"

	"walkie/internal/harnesskit"
)

// claudeStopFailure is a StopFailure payload in the shape the Claude Code hooks page shows.
func claudeStopFailure(sessionID, errName, details, last string) string {
	return fmt.Sprintf(`{"session_id":%q,"transcript_path":"/home/u/.claude/projects/p/s.jsonl","cwd":"/home/u/p",`+
		`"hook_event_name":"StopFailure","error":%q,"error_details":%q,"last_assistant_message":%q}`,
		sessionID, errName, details, last)
}

// codexModelRequest is a PostModelRequest payload in the shape of the Codex hook input schema.
// An empty errText is sent as null, as Codex does for a request that did not fail.
func codexModelRequest(sessionID, status, errText string) string {
	errJSON := "null"
	if errText != "" {
		errJSON = fmt.Sprintf("%q", errText)
	}
	return fmt.Sprintf(`{"session_id":%q,"turn_id":"turn-1","cwd":"/home/u/p","transcript_path":null,`+
		`"model":"gpt-5","hook_event_name":"PostModelRequest","status":%q,"error":%s,`+
		`"token_usage":{"input_tokens":10,"cached_input_tokens":0,"output_tokens":0,"reasoning_output_tokens":0,"total_tokens":10}}`,
		sessionID, status, errJSON)
}

func TestHarnessFromStopFailureErrorValueMapsToKind(t *testing.T) {
	kinds := map[string]string{
		"rate_limit":             "rate_limit",
		"billing_error":          "usage_limit",
		"authentication_failed":  "auth",
		"oauth_org_not_allowed":  "auth",
		"account_on_hold":        "auth",
		"cloud_credential_error": "auth",
		"overloaded":             "server_error",
		"server_error":           "server_error",
		"invalid_request":        "error",
		"model_not_found":        "error",
		"max_output_tokens":      "error",
		"unknown":                "error",
		"a_value_not_in_docs":    "error",
		"":                       "error",
	}
	for errName, want := range kinds {
		t.Run(errName, func(t *testing.T) {
			fakeHarnessClock(t, harnessEventStart)
			r := newHarnessEventRig(t, "claude-sid")
			code, out, _ := r.run(t, claudeStopFailure("claude-sid", errName, "the details", "boom"), "--harness", "Claude Code", "--from", "StopFailure")
			if code != 0 || out != "" {
				t.Fatalf("exit %d, stdout %q; want 0 and nothing", code, out)
			}
			record := harnesskit.HarnessError{Kind: want, Text: "boom", At: harnessEventStart, Final: true}
			got := r.stored(t)
			if got == nil || *got != record {
				t.Fatalf("error %q gave record %+v, want %+v", errName, got, record)
			}
		})
	}
	t.Run("details when there is no message", func(t *testing.T) {
		r := newHarnessEventRig(t, "claude-sid")
		r.run(t, claudeStopFailure("claude-sid", "server_error", "the details", ""), "--harness", "Claude Code", "--from", "StopFailure")
		if got := r.stored(t); got == nil || got.Text != "the details" {
			t.Fatalf("record %+v, want the details as the text", got)
		}
	})
}

func TestHarnessFromPostModelRequestFailedIsHeldWithKindFromText(t *testing.T) {
	cases := []struct{ name, text, want string }{
		{"usage limit", "You've hit your usage limit. Try again later.", "usage_limit"},
		{"quota", "insufficient_quota: you exceeded your current quota", "usage_limit"},
		{"rate limit", "Rate limit reached for gpt-5", "rate_limit"},
		{"http 429", "unexpected status 429 Too Many Requests", "rate_limit"},
		{"connection", "error sending request: Connection refused", "network"},
		{"network", "NETWORK unreachable", "network"},
		{"timed out", "request timed out after 30s", "network"},
		{"stream disconnected", "stream disconnected before completion", "network"},
		{"nothing known", "something else broke", "error"},
		{"null error", "", "error"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fakeHarnessClock(t, harnessEventStart)
			r := newHarnessEventRig(t, "thread-1")
			code, out, _ := r.run(t, codexModelRequest("thread-1", "failed", c.text), "--harness", "Codex", "--from", "PostModelRequest")
			if code != 0 || out != "" {
				t.Fatalf("exit %d, stdout %q; want 0 and nothing", code, out)
			}
			want := harnesskit.HarnessError{Kind: c.want, Text: c.text, At: harnessEventStart, Final: false}
			got := r.stored(t)
			if got == nil || *got != want {
				t.Fatalf("record %+v, want %+v", got, want)
			}
		})
	}
}

func TestHarnessFromPostModelRequestCompletedClearsAHeldError(t *testing.T) {
	r := newHarnessEventRig(t, "thread-1")
	r.run(t, codexModelRequest("thread-1", "failed", "stream disconnected"), "--harness", "Codex", "--from", "PostModelRequest")
	held := r.stored(t)
	if held == nil {
		t.Fatal("setup: the failed request wrote no record")
	}
	r.run(t, codexModelRequest("thread-1", "cancelled", ""), "--harness", "Codex", "--from", "PostModelRequest")
	if got := r.stored(t); got == nil || *got != *held {
		t.Fatalf("a cancelled request changed the held record to %+v", got)
	}
	r.run(t, codexModelRequest("thread-1", "paused", "usage limit"), "--harness", "Codex", "--from", "PostModelRequest")
	if got := r.stored(t); got == nil || *got != *held {
		t.Fatalf("an unknown status changed the held record to %+v", got)
	}
	r.run(t, codexModelRequest("thread-1", "completed", ""), "--harness", "Codex", "--from", "PostModelRequest")
	if got := r.stored(t); got != nil {
		t.Fatalf("a completed request left the record %+v", got)
	}
}
