package outbound

import (
	"os"

	"walkie/internal/daemonapi"
	"walkie/internal/peers"
)

// SendOptions is one send after its arguments are read.
type SendOptions struct {
	Tip, TipLanguage, TipText      string
	FeedbackInvite                 bool
	FeedbackLanguage, FeedbackText string
	N                              int
	Ask                            bool
	Done                           bool
	// Start marks the one report that says the work began; Blocker says the work cannot go on.
	// Both skip the five-minute progress guard, and neither pushes on its own.
	Start   bool
	Blocker bool
	// Notify says the agent wants this message pushed to the phone too.
	Notify bool
	// Emergency pushes loud even while the user turned this session's pushes off: the
	// watcher stopped on its own and the phone may be the only place the user hears of it.
	Emergency bool
	// HasDoc says the caller asked for a file, even with an empty or wrong path.
	HasDoc bool
	Doc    string
	// Image sends that file as a picture that shows in the chat, not as a document.
	Image bool
	// Review sends that file as a review document: a markdown file goes as a PDF, and the
	// file is left out while the user turned review sends off.
	Review bool
	// Caption is the line a review file shows under it: the id of its spec or plan, else the
	// name of the .md. Other files show none.
	Caption string
	Text    string
	// Note is the push text, empty when the push shows the message's first line.
	Note string
	// KeepThinking leaves the 💭 and the open orders alone on an ask or a done. A
	// permission prompt asks while the agent is still at work.
	KeepThinking bool
	// Closes is "done" or "ask" when the agent's own --done or --ask ends an order. Only the
	// flags set it: walkie's notices and the permission prompt also ask, mid-work.
	Closes string
	// Sent runs once the daemon took the message: sent, or queued when queued is true. The
	// permission guard opens its wait here, on the chat that took the message, and then marks
	// a sent prompt unread, so a quick reply to the prompt always finds the wait. Nil elsewhere.
	Sent func(id, chat, code string, queued bool)
	// Code is the answer code of a prompt sent to the Announcement, and passes on to Sent.
	Code string
	// Moves is set only for walkie send typed by the agent. Its text moves the 💭 onto
	// itself; walkie's own notices and the permission prompt leave the 💭 where it is.
	Moves bool
	// Outcome, when set, learns why a send that did not go out failed. The permission guard
	// reads it, since it has a second way to reach the user for each kind of failure.
	Outcome *SendOutcome
	// UnavailableNote, when set, is the push text for a daemon that is down or unlinked, in
	// place of the general WhatsApp-unavailable one.
	UnavailableNote string
}

// SendOutcome is why a send did not go out. The zero value is any other failure, which the
// caller treats as a send that reached nobody.
type SendOutcome int

const (
	SendLost    SendOutcome = iota // no word came back or the send ended early: it may be in the chat, so no other chat is tried
	SendRefused                    // the daemon or WhatsApp said no, so the chat is untouched
	SendDown                       // the daemon is down or unlinked
	SendHandled                    // the user already heard: the daemon pushed, or turned itself off
)

// Report tells the caller why the send did not go out, when the caller asked.
func (o SendOptions) Report(v SendOutcome) {
	if o.Outcome != nil {
		*o.Outcome = v
	}
}

// LinkIsDown says whether the daemon refused a request because no account, or another
// account, is linked. The daemon names it in the answer, so no status request comes first.
func LinkIsDown(resp daemonapi.Response) bool {
	return !resp.OK && (resp.Status == "unlinked" || resp.Status == "wrongaccount")
}

// MaybeSent is the why SendToGroup gives when WhatsApp did not answer in time. The message may
// be on the phone and the daemon already posted its push, so no caller pushes again.
const MaybeSent = "maybe sent"

// SendMaybe is what SendMeow returns for such a send: not a success, but already pushed.
const SendMaybe = 2

// AddBoardParts adds where to an agent's send, so the daemon can put it on the line. walkie's
// own notices use the same command without moves; they have no line, so they run no Git.
func (opt SendOptions) AddBoardParts(parts map[string]string) {
	if !opt.Moves {
		return
	}
	dir, err := os.Getwd()
	if err != nil {
		return
	}
	folder, branch, linked := peers.GitWhere(dir)
	parts["where"] = folder
	parts["branch"] = branch
	if linked {
		parts["linked"] = "1"
	}
}
