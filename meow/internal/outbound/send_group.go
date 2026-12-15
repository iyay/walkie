package outbound

import (
	"fmt"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// HeldAnswer is the why SendToGroup gives when a --done answer went out but its items keep
// their 💭 until the agent's turn ends. The caller then marks nothing: the turn end does.
const HeldAnswer = "held"

// SendMeow is SendToGroup for walkie's own notices. A link that is down is a plain failure here:
// the daemon's reason is printed and nothing is pushed, because the notice's caller decides
// what the phone hears.
func SendMeow(c *clienv.Env, opt SendOptions, d, group string) int {
	code, down, why := SendToGroup(c, opt, d, group)
	if down {
		fmt.Fprintln(c.Out, why)
	}
	if why == MaybeSent {
		return SendMaybe
	}
	return code
}

// SendToGroup sends the text first, so the user reads what a file is before it comes, then
// the file through SendFileAfter. A refused text sends no file. When
// the daemon says the link is down it prints and pushes nothing: down is true and why is the
// daemon's reason, and the caller says what the user hears. A send that may have gone out
// returns why as MaybeSent.
func SendToGroup(c *clienv.Env, opt SendOptions, d, group string) (code int, down bool, why string) {
	msg := "*" + harnessrt.SessionIdentity(c, opt.N).Name + ":*\n\n" + opt.Text
	// The mark and the push ride the send. The sender decides the push and builds it now; the
	// daemon posts it once the message is out, so this side never waits on the push server.
	// A send that opens a permission wait (Sent is set) leaves the mark out: its guard asks for
	// the mark once the wait is open, so a quick reply to the prompt always finds the wait.
	// A prompt's code rides the send too, so the daemon knows the phone shows it even when the
	// prompt never gets its wait.
	ask := wire.Request{Cmd: "send", To: group, Text: msg, Code: opt.Code, Parts: map[string]string{}, Unread: opt.Sent == nil, Push: BuildPush(c, opt, d)}
	// A prompt that has to wait in the queue goes out long after its wait is open. The guard
	// cannot mark a message that is not out yet, so the daemon marks it when it goes.
	if opt.Sent != nil {
		ask.Parts["unread_if_queued"] = "1"
	}
	// The folder the agent works in goes to its board line. A slow or broken Git only leaves it out.
	opt.AddBoardParts(ask.Parts)
	// The text of the agent's walkie send moves the 💭 onto itself, so the user sees it under
	// the latest message. The file after it does not: walkie's files leave the 💭 where it is.
	if opt.Moves {
		ask.Parts["progress"] = "move"
	}
	// An emergency tells the daemon, so a send that has to wait still pushes at once.
	if opt.Emergency {
		ask.Parts["emergency"] = "1"
	}
	// An answer tells the daemon to quote and close the orders it ends.
	if opt.Closes != "" {
		ask.Parts["close"] = opt.Closes
	}
	// A start report answers the newest order once, and a blocker says the work cannot go on.
	if opt.Start {
		ask.Parts["start"] = "1"
	}
	if opt.Blocker {
		ask.Parts["blocker"] = "1"
	}
	// A question is never routine progress: the user must hear it now, even mid-work.
	if opt.Ask || opt.KeepThinking {
		ask.Parts["ask"] = "1"
	}
	// The text of a file the user asked for goes outside the progress window, and the daemon
	// keeps room in the outbox for the file that follows it.
	if opt.HasDoc {
		ask.Parts["media"] = "1"
		ask.Parts["with_file"] = "1"
	}
	if opt.Tip != "" {
		ask.Parts["tip"] = opt.Tip
		ask.Parts["tip-language"] = opt.TipLanguage
		ask.Parts["tip-text"] = opt.TipText
	}
	if opt.FeedbackInvite {
		ask.Parts["feedback-invite"] = "1"
		ask.Parts["feedback-language"] = opt.FeedbackLanguage
		ask.Parts["feedback-text"] = opt.FeedbackText
	}
	resp, reason := c.AskText(ask)
	if LinkIsDown(resp) {
		return 1, true, reason
	}
	if !resp.OK {
		// A send that may have gone out still names its id, so a reaction on it finds this session.
		if resp.ID != "" {
			statedir.AppendLine(filepath.Join(d, "sent-ids"), resp.ID)
		}
		fmt.Fprintln(c.Out, reason)
		// A daemon that never answered posted no push either, so this is not MaybeSent: the
		// caller still pushes an emergency. It may have sent, so it is not a plain refusal either.
		if resp.ID != "" {
			return 1, false, MaybeSent
		}
		if reason == daemonapi.NoAnswer {
			return 1, false, LostAnswer
		}
		return 1, false, ""
	}
	// The daemon held the text back: nothing went out, nothing waits, and no slot was taken.
	// Say so once, and never send it again or dress it up as something else.
	if resp.Status == "suppressed" {
		switch next := resp.Parts["next"]; {
		case resp.Parts["reason"] == "start":
			fmt.Fprintln(c.Out, "start already reported for this order; nothing sent; do not retry it")
		case next != "":
			fmt.Fprintf(c.Out, "progress held back; the next update may go after %s; do not retry it\n", next)
		default:
			fmt.Fprintln(c.Out, "progress held back; do not retry it")
		}
		return 0, false, ""
	}
	// The daemon already listed the id before it sent, so this side adds no second line.
	clienv.TouchSeen(d)
	// The push rides this send, so the quiet gap starts again now.
	if ask.Push != nil {
		clienv.WriteStamp(c, opt.N, LastPushFile, clienv.RetryNow())
	}
	// A text that starts the five-minute window says when the next routine update may go.
	next := ClosedText(resp.Parts["closed"])
	if at := resp.Parts["next"]; at != "" {
		next += "; next progress after " + at
	}
	held := resp.Parts["held"] != ""
	if held {
		next += "; ✅ waits for the turn end"
	}
	// An order the agent may not have read stays open; its answer is still owed.
	if left := resp.Parts["left"]; left != "" {
		next += "; left open: " + strings.ReplaceAll(left, ",", ", ")
	}
	// A queued send is a success: the daemon sends it when a slot frees, so it must never be
	// sent again.
	if resp.Status == "queued" {
		fmt.Fprintf(c.Out, "queued meow %s, goes out about %s%s\n", resp.ID, resp.Parts["eta"], next)
	} else {
		fmt.Fprintf(c.Out, "sent meow %s%s\n", resp.ID, next)
	}
	// Another working session uses the same worktree. It goes to stderr so the send's own
	// answer stays the same.
	if note := resp.Parts["note"]; note != "" {
		fmt.Fprintln(c.Err, note)
	}
	if opt.Sent != nil {
		opt.Sent(resp.ID, group, opt.Code, resp.Status == "queued")
	}
	if opt.HasDoc {
		code, down, why := SendFileAfter(c, opt, d, group, resp)
		if held && code == 0 {
			why = HeldAnswer
		}
		return code, down, why
	}
	if held {
		return 0, false, HeldAnswer
	}
	return 0, false, ""
}
