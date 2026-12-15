package lifecycle

import (
	"encoding/json"
	"io"
	"slices"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/wire"
)

// SkillSeen is the Claude Code PreToolUse hook for the Skill tool. It notes the skill's name in
// the bound session's skills file, so the next closing answer can show it on WhatsApp. It
// never prints and always exits 0: a broken note must never block the agent's tool call.
func SkillSeen(c *clienv.Env, in io.Reader) int {
	data, err := wire.ReadHookInput(in)
	if err != nil {
		return 0
	}
	var hook struct {
		SessionID string `json:"session_id"`
		ToolInput struct {
			Skill string `json:"skill"`
		} `json:"tool_input"`
	}
	if json.Unmarshal(data, &hook) != nil || hook.SessionID == "" {
		return 0
	}
	name := strings.TrimSpace(hook.ToolInput.Skill)
	// walkie loads its own skill on every order, so naming it would say nothing.
	// A name with a line break would split into two names in the file.
	if name == "" || name == "walkie" || strings.HasPrefix(name, "walkie:") || strings.ContainsAny(name, "\r\n") {
		return 0
	}
	n := clienv.BoundSession(c, hook.SessionID)
	if n == 0 {
		return 0
	}
	d := c.SessionDir(n)
	names := clienv.ReadSkills(d)
	if slices.Contains(names, name) {
		return 0
	}
	clienv.WriteSkills(d, append(names, name))
	return 0
}
