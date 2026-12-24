package outbound

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/push"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// TitleFor is the push title: the session number, its word and its repo, like
// "#8 lucida • skills", or "Session 8 • skills" for a session with no word, so the lock screen
// tells sessions apart. The fallback project says nothing about the repo, so then the title has
// no repo.
func TitleFor(c *clienv.Env, n int) string {
	// The title starts the way the group is named, so a push and its chat match.
	title := clienv.GroupNameFor(c, n, "")
	if project := strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "project")); project != "" && project != workspaces.FallbackProject {
		return title + " • " + project
	}
	return title
}

// doneQuietWindow is how fresh the last item must be for --done to stay quiet. The user most
// likely still has the chat open then.
const doneQuietWindow = 2 * time.Minute

// pushRule says whether a send pushes. --ask always pushes. --done pushes unless the last
// item is under two minutes old. --notify pushes every time: the agent picks the big moments
// the user must hear about, so walkie does not second-guess it. No flag, no push. An emergency
// always pushes. A last-item stamp that cannot be trusted counts as missing, so --done pushes.
//
// Two more rules need no flag. A blocker always pushes, since the work cannot go on. And an
// agent's text pushes after a quiet gap: the session has an open order, its last push is
// quietGap old or missing, and the user's last item is older than doneQuietWindow. WhatsApp
// does not ring for the linked account's own messages, so without this a long task could
// send progress for hours while the phone stays silent.
func pushRule(c *clienv.Env, opt SendOptions) bool {
	if opt.Emergency || opt.Ask || opt.Notify || opt.Blocker {
		return true
	}
	last, haveLast := clienv.ReadStamp(c, opt.N, "last-item")
	userQuiet := !haveLast || clienv.RetryNow().Sub(last) >= doneQuietWindow
	if opt.Done {
		return userQuiet
	}
	// Only the agent's own text counts, not walkie's notices, and a start report says only
	// that work began.
	if !opt.Moves || opt.Start || !userQuiet {
		return false
	}
	if len(orderbook.ReadOrdersFile(filepath.Join(c.SessionDir(opt.N), "open-orders"))) == 0 {
		return false
	}
	pushed, havePush := clienv.ReadStamp(c, opt.N, LastPushFile)
	return !havePush || clienv.RetryNow().Sub(pushed) >= quietGap
}

// quietGap is how long the phone may stay silent while an agent works on an open order before
// its next text pushes.
const quietGap = 15 * time.Minute

// BuildPush decides whether a send pushes and builds the push whole: the group name, the text's
// first line or the caller's push text, and a link that opens the session's group. The send's
// flags decide (see pushRule), and only while the user lets this session push. An emergency goes
// whatever the session's setting; a topic that is off still stops it. It is nil when nothing
// is pushed.
func BuildPush(c *clienv.Env, opt SendOptions, d string) *wire.PushRequest {
	if on, _ := notifyAllowed(c, opt.N); !on && !opt.Emergency {
		return nil
	}
	if push.NtfyTopic(c.Dir) == "" {
		return nil
	}
	if !pushRule(c, opt) {
		return nil
	}
	note := opt.Note
	full := note
	if note == "" {
		note = brief.FirstLine(opt.Text)
		full, _, _ = strings.Cut(opt.Text, "\n")
	}
	// The whole line is checked, so a key cut in half by the length cap is still caught. The
	// note names only the kind, so the matched text is never printed again.
	if safe, kind := delivery.SafePushText(full); kind != "" {
		note = safe
		fmt.Fprintf(c.Err, "note: push text replaced, it looked like %s\n", kind)
	}
	click := "whatsapp://"
	if link := strings.TrimSpace(statedir.SessionFile(d, "link")); link != "" {
		click = link
	}
	// The daemon may run with another environment, so the push server and its token ride the
	// request together, read here in one process. The socket is mode 0600 in the state folder.
	server := push.NtfyURL(c.Dir)
	return &wire.PushRequest{Title: TitleFor(c, opt.N), Note: note, Click: click, High: opt.Ask || opt.Emergency, URL: server, Token: push.NtfyToken(c.Dir, server)}
}

// PushSession tells the phone about a message at once from this side. A delivered send leaves
// its push to the daemon (see BuildPush); this is for a push with no delivered send to ride.
func PushSession(c *clienv.Env, opt SendOptions, d, group string) {
	if p := BuildPush(c, opt, d); p != nil {
		PushOrSay(c, push.Ntfy(c.Dir, p.Title, p.Note, p.Click, p.High))
	}
}

// PushOrSay prints one line when a push this side made still failed after its retries, so
// the agent knows the phone did not hear it. The reason never holds the token.
func PushOrSay(c *clienv.Env, err error) {
	if err != nil {
		fmt.Fprintln(c.Err, "push failed:", err)
	}
}

// PushUnavailable tells the phone that replies now come in the terminal, so the user is not
// left waiting in the group for an answer that cannot come. A send with its own note says
// that instead, so one event never makes two pushes.
func PushUnavailable(c *clienv.Env, opt SendOptions) {
	if push.NtfyTopic(c.Dir) == "" {
		return
	}
	note := "WhatsApp is unavailable; replies now come in the terminal."
	if opt.UnavailableNote != "" {
		note = opt.UnavailableNote
	}
	PushOrSay(c, push.Ntfy(c.Dir, TitleFor(c, opt.N), note, "", true))
}

// notifyAllowed says whether session n may push to the phone. A mark that cannot be read
// counts as off, so a broken setting never turns pushes back on.
func notifyAllowed(c *clienv.Env, n int) (bool, error) {
	_, err := os.Stat(filepath.Join(c.SessionDir(n), NotifyOffFile))
	switch {
	case err == nil:
		return false, nil
	case os.IsNotExist(err):
		return true, nil
	default:
		return false, err
	}
}
