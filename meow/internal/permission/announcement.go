package permission

import (
	"strconv"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// PermPushNote is the push for a prompt that reached no chat. It shows on a lock screen, so it
// names no tool, input, host or client: the title adds only the session and the project.
const PermPushNote = "A tool waits for your permission in the terminal."

// PermAnnouncement is the Announcement the daemon may send this session's prompt to, or "".
// The session needs a workspace whose Announcement has a dispatcher bound, since the daemon
// sends to no other. The session's own group is no second place: it was tried already.
func PermAnnouncement(c *clienv.Env, n int) string {
	d := c.SessionDir(n)
	id := strings.TrimSpace(statedir.SessionFile(d, "workspace"))
	if id == "" {
		return ""
	}
	w, err := workspaces.LoadIn(c.Dir, id)
	if err != nil || w.Announcement == "" || w.Announcement == strings.TrimSpace(statedir.SessionFile(d, "group")) {
		return ""
	}
	if !readsTypedAnswers(c, w.Announcement) {
		return ""
	}
	return w.Announcement
}

// readsTypedAnswers says whether chat is an Announcement with a dispatcher bound. The daemon reads
// a typed allow or deny only in such a chat, and with the same test, so a prompt sent there must
// carry a code: with none, a typed answer could reach a prompt the user never saw.
func readsTypedAnswers(c *clienv.Env, chat string) bool {
	return delivery.ReadSessions(c.Dir, time.Now()).Announcement[chat] != 0
}

// PermSessionLine names the session on the Announcement, which holds the prompts of many
// sessions: its number, and its word when it has one.
func PermSessionLine(c *clienv.Env, n int) string {
	line := "#" + strconv.Itoa(n)
	if name := strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "name")); name != "" {
		line += " " + name
	}
	return line
}
