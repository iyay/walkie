package outbound

import (
	"fmt"
	"path/filepath"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// SayUnavailable tells the user the send could not start because the daemon is down or its
// link is, and pushes the same news to the phone. It is the exit code of the send.
func SayUnavailable(c *clienv.Env, opt SendOptions) int {
	fmt.Fprintln(c.Out, "NOT SENT: the walkie daemon is unavailable or unlinked; run /walkie setup <phone>")
	opt.Report(SendDown)
	PushUnavailable(c, opt)
	return 1
}

// LostAnswer is the why SendToGroup gives when the daemon took the send and never answered. The
// message may be in the chat, but the daemon posted no push, so the caller still tells the user.
const LostAnswer = "no answer"

// TextOut is the why SendToGroup gives when the text went out or waits in the outbox, but its
// file did not. The text must not be sent again, so the caller treats it as an answer given.
const TextOut = "text out"

// SendFileAfter sends the file of a send once its text went out or was queued, so the user
// reads what the file is before the file itself. A queued text makes the file wait behind it
// and fail with it. A file that fails says the text went out, so the agent never sends the
// text twice.
func SendFileAfter(c *clienv.Env, opt SendOptions, d, group string, text daemonapi.Response) (code int, down bool, why string) {
	path := opt.Doc
	if abs, err := filepath.Abs(opt.Doc); err == nil {
		path = abs
	}
	cmd := "senddoc"
	if opt.Image {
		cmd = "sendimage"
	}
	parts := map[string]string{}
	if opt.Caption != "" {
		parts["caption"] = opt.Caption
	}
	said := "the text went out; "
	if text.Status == "queued" {
		parts["after"] = text.ID
		said = "the text is queued; "
	}
	// The daemon marks the file after its answer. This is the only mark the file gets.
	resp, reason := c.AskText(wire.Request{Cmd: cmd, To: group, File: path, Unread: true, Parts: parts})
	if !resp.OK {
		// A file that may have gone out still names its id, so a reaction on it finds this session.
		if resp.ID != "" {
			statedir.AppendLine(filepath.Join(d, "sent-ids"), resp.ID)
		}
		fmt.Fprintln(c.Out, said+reason)
		return 1, false, TextOut
	}
	statedir.AppendLine(filepath.Join(d, "sent-ids"), resp.ID)
	return 0, false, ""
}

// ClosedText is the count a closing send adds to its line, or "" for any other send.
func ClosedText(closed string) string {
	switch closed {
	case "":
		return ""
	case "0":
		return "; closed no order"
	case "1":
		return "; closed 1 order"
	}
	return "; closed " + closed + " orders"
}
