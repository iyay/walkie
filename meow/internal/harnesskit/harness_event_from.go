package harnesskit

import (
	"encoding/json"
	"strings"
)

// hookEvent is a harness hook payload turned into what harnessrt.HarnessEvent writes: which event it is
// ("failed" or "ok") and the id, kind and text of the failed turn.
type hookEvent struct {
	Event string
	ID    string
	Kind  string
	Text  string
}

// claudeStopFailureKinds maps the Claude Code StopFailure "error" value to a kind. A value not
// listed here is "error".
var claudeStopFailureKinds = map[string]string{
	"rate_limit":             "rate_limit",
	"billing_error":          "usage_limit",
	"authentication_failed":  "auth",
	"oauth_org_not_allowed":  "auth",
	"account_on_hold":        "auth",
	"cloud_credential_error": "auth",
	"overloaded":             "server_error",
	"server_error":           "server_error",
}

// MapHarnessHook reads one hook payload of the named kind. ok is false when the payload is
// broken, has no session_id, is not a turn walkie cares about, or the "from" name is unknown.
func MapHarnessHook(from string, data []byte) (hookEvent, bool) {
	switch from {
	case "StopFailure":
		return mapClaudeStopFailure(data)
	case "PostModelRequest":
		return mapCodexModelRequest(data)
	}
	return hookEvent{}, false
}

// mapClaudeStopFailure reads the Claude Code StopFailure hook. Every such payload is a failed
// turn. The kind comes from its "error" value, and the text is what the user saw break.
func mapClaudeStopFailure(data []byte) (hookEvent, bool) {
	var p struct {
		SessionID            string `json:"session_id"`
		Error                string `json:"error"`
		ErrorDetails         string `json:"error_details"`
		LastAssistantMessage string `json:"last_assistant_message"`
	}
	if json.Unmarshal(data, &p) != nil || p.SessionID == "" {
		return hookEvent{}, false
	}
	kind := claudeStopFailureKinds[p.Error]
	if kind == "" {
		kind = "error"
	}
	// The last message is what the user saw break. The details are only the fallback.
	text := p.LastAssistantMessage
	if text == "" {
		text = p.ErrorDetails
	}
	return hookEvent{Event: "failed", ID: p.SessionID, Kind: kind, Text: text}, true
}

// mapCodexModelRequest reads the Codex PostModelRequest hook. A completed request is "ok", a
// failed one is "failed", and anything else is not a turn walkie cares about.
func mapCodexModelRequest(data []byte) (hookEvent, bool) {
	var p struct {
		SessionID string  `json:"session_id"`
		Status    string  `json:"status"`
		Error     *string `json:"error"`
	}
	if json.Unmarshal(data, &p) != nil || p.SessionID == "" {
		return hookEvent{}, false
	}
	switch p.Status {
	case "completed":
		return hookEvent{Event: "ok", ID: p.SessionID}, true
	case "failed":
		text := ""
		if p.Error != nil {
			text = *p.Error
		}
		return hookEvent{Event: "failed", ID: p.SessionID, Kind: codexErrorKind(text), Text: text}, true
	}
	// A cancelled request is the user stopping the turn, not a failure. Any other status is new
	// to us, so it is left alone too.
	return hookEvent{}, false
}

// codexErrorKind reads the kind from the error text, because Codex sends no error code. The
// first group that matches wins, so a quota message is a usage limit even when it also says
// "rate limit".
func codexErrorKind(text string) string {
	t := strings.ToLower(text)
	groups := []struct {
		kind  string
		words []string
	}{
		{"usage_limit", []string{"usage limit", "quota"}},
		{"rate_limit", []string{"rate limit", "429"}},
		{"network", []string{"connection", "network", "timed out", "stream disconnected"}},
	}
	for _, g := range groups {
		for _, w := range g.words {
			if strings.Contains(t, w) {
				return g.kind
			}
		}
	}
	return "error"
}
