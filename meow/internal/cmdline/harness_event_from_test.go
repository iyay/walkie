package cmdline

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"walkie/internal/harnesskit"
	"walkie/internal/statedir"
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

func TestHarnessFromStopFailureBillingErrorIsFinalUsageLimit(t *testing.T) {
	fakeHarnessClock(t, harnessEventStart)
	r := newHarnessEventRig(t, "claude-sid")
	code, out, _ := r.run(t, claudeStopFailure("claude-sid", "billing_error", "details text", "Credit balance is too low"),
		"--harness", "Claude Code", "--from", "StopFailure")
	if code != 0 || out != "" {
		t.Fatalf("exit %d, stdout %q; want 0 and nothing", code, out)
	}
	want := harnesskit.HarnessError{Kind: "usage_limit", Text: "Credit balance is too low", At: harnessEventStart, Final: true}
	got := r.stored(t)
	if got == nil || *got != want {
		t.Fatalf("record %+v, want %+v", got, want)
	}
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
			r := newHarnessEventRig(t, "claude-sid")
			r.run(t, claudeStopFailure("claude-sid", errName, "", "boom"), "--harness", "Claude Code", "--from", "StopFailure")
			got := r.stored(t)
			if got == nil || got.Kind != want {
				t.Fatalf("error %q gave record %+v, want kind %q", errName, got, want)
			}
		})
	}
}

func TestHarnessFromStopFailureTextPrefersLastMessageThenDetails(t *testing.T) {
	cases := []struct{ name, details, last, want string }{
		{"last message wins", "the details", "the last message", "the last message"},
		{"details when no last message", "the details", "", "the details"},
		{"nothing at all", "", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newHarnessEventRig(t, "claude-sid")
			r.run(t, claudeStopFailure("claude-sid", "server_error", c.details, c.last), "--harness", "Claude Code", "--from", "StopFailure")
			got := r.stored(t)
			if got == nil || got.Text != c.want {
				t.Fatalf("record %+v, want text %q", got, c.want)
			}
		})
	}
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
	if r.stored(t) == nil {
		t.Fatal("setup: the failed request wrote no record")
	}
	r.run(t, codexModelRequest("thread-1", "completed", ""), "--harness", "Codex", "--from", "PostModelRequest")
	if got := r.stored(t); got != nil {
		t.Fatalf("a completed request left the record %+v", got)
	}
}

func TestHarnessFromPostModelRequestCancelledChangesNothing(t *testing.T) {
	r := newHarnessEventRig(t, "thread-1")
	r.run(t, codexModelRequest("thread-1", "cancelled", "interrupted"), "--harness", "Codex", "--from", "PostModelRequest")
	if got := r.stored(t); got != nil {
		t.Fatalf("a cancelled request wrote %+v", got)
	}
	// A cancelled request after a failed one must not clear the held error either.
	r.run(t, codexModelRequest("thread-1", "failed", "stream disconnected"), "--harness", "Codex", "--from", "PostModelRequest")
	r.run(t, codexModelRequest("thread-1", "cancelled", ""), "--harness", "Codex", "--from", "PostModelRequest")
	if r.stored(t) == nil {
		t.Fatal("a cancelled request cleared the held error")
	}
}

func TestHarnessFromWritesNothingForAPayloadItCannotUse(t *testing.T) {
	cases := []struct{ name, from, harness, stdin string }{
		{"claude without session_id", "StopFailure", "Claude Code",
			`{"hook_event_name":"StopFailure","error":"billing_error","last_assistant_message":"x"}`},
		{"claude with empty session_id", "StopFailure", "Claude Code", claudeStopFailure("", "billing_error", "", "x")},
		{"codex without session_id", "PostModelRequest", "Codex",
			`{"turn_id":"t","status":"failed","error":"usage limit"}`},
		{"codex with an unknown status", "PostModelRequest", "Codex", codexModelRequest("thread-1", "paused", "usage limit")},
		{"unknown from", "SomethingElse", "Claude Code", claudeStopFailure("claude-sid", "billing_error", "", "x")},
		{"claude payload under the codex from", "PostModelRequest", "Codex", claudeStopFailure("thread-1", "billing_error", "", "x")},
		{"broken json", "StopFailure", "Claude Code", `{"session_id":`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newHarnessEventRig(t, "claude-sid")
			// A second session with the codex id, so a codex payload has somewhere to land.
			d2 := newCLI(r.dir).SessionDir(2)
			if err := os.MkdirAll(d2, 0700); err != nil {
				t.Fatal(err)
			}
			statedir.WriteFile(filepath.Join(d2, "harness-id"), "thread-1\n")
			before := r.files(t)
			code, out, _ := r.run(t, c.stdin, "--harness", c.harness, "--from", c.from)
			if code != 0 || out != "" {
				t.Fatalf("exit %d, stdout %q; want 0 and nothing", code, out)
			}
			if after := r.files(t); fmt.Sprint(after) != fmt.Sprint(before) {
				t.Fatalf("files changed from %v to %v", before, after)
			}
		})
	}
}
