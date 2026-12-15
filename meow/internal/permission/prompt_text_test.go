package permission

import (
	"encoding/json"
	"strings"
	"testing"
)

// The OpenCode plugin leaves out metadata that shows nothing new, so a plain shell ask reaches
// the guard as a command alone. That prompt shows the whole call, so it must not warn. Any field
// the guard has no row for is not on the screen, so a call with one must still warn, even an
// empty one.
func TestPromptWarnsOnlyWhenPartOfTheCallIsHidden(t *testing.T) {
	const hidden = "Part of this call is not shown."
	for _, tc := range []struct {
		input string
		warns bool
	}{
		{`{"command":"git status"}`, false},
		{`{"command":"git status","metadata":{"cwd":"/work"}}`, true},
		{`{"command":"git status","metadata":{}}`, true},
	} {
		got := PermPromptText("Bash", json.RawMessage(tc.input))
		if strings.Contains(got, hidden) != tc.warns {
			t.Errorf("%s: warns %v, want %v:\n%s", tc.input, !tc.warns, tc.warns, got)
		}
	}
}
