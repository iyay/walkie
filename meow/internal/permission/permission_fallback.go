package permission

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/outbound"
	"walkie/internal/wire"
)

// AskPermission sends the prompt of one tool call and opens its wait on the chat that took it:
// the session group, or the Announcement when the group would not. It gives back the wait, or
// nil when no chat took the prompt. The agent is still at work, so the send leaves the thinking
// name and the mark alone, and prints nothing: the hook's output is read as its answer. The
// wait opens as soon as the prompt is out. Only then does the guard ask for the unread mark,
// so a reply that comes while the phone shows the prompt as new always finds the wait.
func AskPermission(c *clienv.Env, ctx context.Context, n int, tool string, input json.RawMessage, start time.Time) *PermWaitConn {
	var wait *PermWaitConn
	opened := func(id, chat, code string, queued bool) {
		if left := PermBudget - time.Since(start) - 10*time.Second; left >= time.Second {
			wait = OpenPermWait(c, n, id, chat, code, left)
		}
		// The send left the mark out, so it comes now. A failed mark is no reason to give up
		// the wait: the prompt is in the chat either way. A queued prompt is not out yet; the
		// daemon marks it when it goes.
		if !queued {
			c.AskText(wire.Request{Cmd: "markunread", To: chat, Text: id})
		}
	}
	q := &clienv.Env{Dir: c.Dir, In: c.In, Out: io.Discard, Err: io.Discard}
	var outcome outbound.SendOutcome
	opt := outbound.SendOptions{N: n, Ask: true, KeepThinking: true, Text: PermPromptText(tool, input), Sent: opened, Outcome: &outcome, UnavailableNote: PermPushNote}
	// A dispatcher's own group is its Announcement. A swipe-reply does not work there and a typed
	// answer is read there, so its prompt is built like the fallback prompt of a worker.
	if readsTypedAnswers(c, clienv.SessionGroup(c, n)) {
		var ok bool
		if opt, ok = withCode(c, opt, tool, input); !ok {
			// A prompt there with no code could be answered before the user read it. Nothing is
			// sent, and the push tells the user to answer in the terminal.
			outbound.PushUnavailable(q, opt)
			return nil
		}
	}
	if outbound.SendOpt(q, ctx, opt) != 0 {
		promptStillUnread(q, ctx, opt, outcome, tool, input)
	}
	return wait
}

// promptStillUnread is what the guard does when the group did not take the prompt. A refusal
// tries the Announcement once. A send whose answer was lost may be in the group already, so it
// never falls back: the user gets the one push. The same push follows when the Announcement is
// not possible or fails too. A daemon that is down already made it, and a send the daemon
// pushed or the user turned off needs none.
func promptStillUnread(c *clienv.Env, ctx context.Context, opt outbound.SendOptions, outcome outbound.SendOutcome, tool string, input json.RawMessage) {
	switch outcome {
	case outbound.SendDown, outbound.SendHandled:
		return
	case outbound.SendRefused:
		if promptToAnnouncement(c, ctx, opt, tool, input) {
			return
		}
	}
	outbound.PushUnavailable(c, opt)
}

// promptToAnnouncement sends the prompt once to the Announcement of the session's workspace,
// when the session group would not take it. It says whether the prompt went out or may have.
// The prompt wait opens on that message, and the answer is typed there as allow or deny and
// the prompt's own code.
func promptToAnnouncement(c *clienv.Env, ctx context.Context, opt outbound.SendOptions, tool string, input json.RawMessage) bool {
	chat := PermAnnouncement(c, opt.N)
	if chat == "" {
		return false
	}
	opt, ok := withCode(c, opt, tool, input)
	if !ok {
		return false
	}
	status, _, why := outbound.SendToGroup(c, opt, c.SessionDir(opt.N), chat)
	return status == 0 || why == outbound.MaybeSent
}

// withCode is the prompt for an Announcement, which holds the prompts of many sessions: it names
// the session and ends with a new code to type. The code rides the send too, so the daemon notes
// it and the wait opens with it. It is false when no code could be made.
func withCode(c *clienv.Env, opt outbound.SendOptions, tool string, input json.RawMessage) (outbound.SendOptions, bool) {
	code, err := NewPermCode(opt.N)
	if err != nil {
		return opt, false
	}
	opt.Code = code
	opt.Text = PermPromptTextFor(tool, input, PermSessionLine(c, opt.N), code)
	return opt, true
}
