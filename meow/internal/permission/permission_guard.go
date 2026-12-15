package permission

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/lifecycle"
	"walkie/internal/wire"
)

// PermissionGuard is the harness hook for a permission prompt. While this session's WhatsApp
// watcher runs, the user is away, so it asks on WhatsApp and waits for an answer of allow or
// deny: a swipe-reply in the group, or a typed answer in the Announcement. Any doubt, a failed
// send, or no answer prints nothing, so the normal prompt stays: a broken guard must never
// block a prompt.
func PermissionGuard(c *clienv.Env, ctx context.Context, in io.Reader) int {
	start := time.Now()
	data, err := wire.ReadHookInput(in)
	if err != nil {
		return 0
	}
	var hook struct {
		SessionID string          `json:"session_id"`
		ToolName  string          `json:"tool_name"`
		ToolInput json.RawMessage `json:"tool_input"`
	}
	if json.Unmarshal(data, &hook) != nil || hook.SessionID == "" {
		return 0
	}
	n := lifecycle.WatchedSessionFor(c, hook.SessionID)
	if n == 0 {
		return 0
	}
	wait := AskPermission(c, ctx, n, hook.ToolName, hook.ToolInput, start)
	if wait == nil {
		return 0
	}
	word := wait.Answer()
	if word == "" {
		return 0
	}
	answer := map[string]any{"behavior": word}
	if word == "deny" {
		answer["message"] = "Denied from WhatsApp."
	}
	out, err := json.Marshal(map[string]any{
		"hookSpecificOutput": map[string]any{"hookEventName": "PermissionRequest", "decision": answer},
	})
	if err != nil {
		return 0
	}
	fmt.Fprintf(c.Out, "%s\n", out)
	return 0
}
