package watching

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/outbound"
	"walkie/internal/statedir"
)

// OnWhatsApp says whether session n is on WhatsApp right now: it has a group, nobody paused
// it, it is not idle, and the daemon is on. It does not ask about a watcher, so the hint and
// the guards can each add their own question.
func OnWhatsApp(c *clienv.Env, n int) bool {
	return clienv.OffWhatsApp(c, n) == ""
}

// ShouldWatch says whether session n ought to have a watcher running right now: it is on
// WhatsApp and no live watcher holds it. The stop guard, the resume hint and the omp
// extension all ask this one question.
func ShouldWatch(c *clienv.Env, n int) bool {
	// The lease check is the one walkie ls uses, so a crashed watcher's pid file never counts.
	return OnWhatsApp(c, n) && !clienv.Watched(c, n)
}

// UncertainReplies lists session n's replies nobody could confirm, oldest first.
// A watcher started over one of them prints "is uncertain" and exits, so each must be settled
// before the watcher starts.
func UncertainReplies(c *clienv.Env, n int) []delivery.Record {
	recs, err := delivery.NewStore(c.Dir).List(n)
	if err != nil {
		return nil
	}
	var out []delivery.Record
	for _, rec := range recs {
		// The watcher treats an inflight record the same way: a crash may have left it.
		if rec.State == delivery.AdmissionUncertain || rec.State == delivery.AdmissionInflight {
			out = append(out, rec)
		}
	}
	return out
}

// entryChars is how much of an open entry's text the Stop hook shows, enough to tell orders apart.
const entryChars = 40

// SeenOpenEntries lists session n's open orders and reactions, but only when the agent has read
// every one of them: each has a confirmed delivery record. An entry it has not read yet comes in
// the next turn, and a --done now would close it with a ✅ nobody earned. So one unread entry
// means none are listed.
func SeenOpenEntries(c *clienv.Env, n int) []orderbook.OpenOrder {
	open := orderbook.ReadOrdersFile(filepath.Join(c.SessionDir(n), "open-orders"))
	store := delivery.NewStore(c.Dir)
	for _, o := range open {
		rec, err := store.Load(n, o.ID)
		if err != nil || rec.State != delivery.AdmissionConfirmed {
			return nil
		}
	}
	// An order whose answer waits in the outbox is answered already; only the send is late.
	owed := open[:0]
	for _, o := range open {
		if o.QueuedAnswer == "" {
			owed = append(owed, o)
		}
	}
	return owed
}

// WriteClosingSteps tells the agent which open entries it still owes an answer, and how to close
// them. With any order open the answer is --done or --ask, which also closes the reactions.
func WriteClosingSteps(reason *strings.Builder, n int, open []orderbook.OpenOrder) {
	fmt.Fprintf(reason, " WhatsApp session #%d still has items you read but did not close:", n)
	orders, statuses, reactions := false, false, false
	for _, o := range open {
		text := []rune(outbound.OneLine(o.Text))
		if len(text) > entryChars {
			text = text[:entryChars]
		}
		kind := "order"
		switch {
		case !o.IsOrder():
			kind = "reaction"
			reactions = true
		case o.IsStatus():
			kind = "status question"
			statuses = true
		default:
			orders = true
		}
		fmt.Fprintf(reason, " %s %s %q;", kind, o.ID, string(text))
	}
	// A "?" asks only where the work stands. Any plain message answers it, so it never needs
	// --done; with an order open, the closing answer ends it too.
	if statuses && !orders {
		fmt.Fprintf(reason, " answer the status question with walkie send %d \"<status>\".", n)
		if reactions {
			fmt.Fprintf(reason, " For the reactions, if none needs an answer, run walkie settle %d.", n)
		}
		return
	}
	if orders {
		fmt.Fprintf(reason, " send your final answer with walkie send %d --done \"<text>\", or walkie send %d --ask \"<text>\" when you need a decision.", n, n)
		return
	}
	fmt.Fprintf(reason, " if none needs an answer, run walkie settle %d; otherwise answer with walkie send %d --done \"<text>\".", n, n)
}

// WatchReminder is the PreToolUse half of the guard. The agent got a batch of replies (the
// last-batch file is there) and has not started the next watch, so the user may be told nobody
// reads WhatsApp. It tells the agent to restart the watcher before the next step. It never
// blocks a tool call, and any doubt prints nothing.
func WatchReminder(c *clienv.Env, harnessID string) int {
	n := clienv.BoundSession(c, harnessID)
	if n == 0 || !ShouldWatch(c, n) {
		return 0
	}
	if _, err := os.Stat(filepath.Join(c.SessionDir(n), LastBatchFile)); err != nil {
		return 0
	}
	// Asked last, since this hook runs before every tool call: the reminder is not for a
	// Claude Code process in another conversation.
	if fromAnotherConversation(c, n, harnessID) {
		return 0
	}
	out, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName":     "PreToolUse",
		"additionalContext": fmt.Sprintf("WhatsApp session #%d has no watcher. Run walkie up again before the next step, so the user is not told nobody reads it.", n),
	}})
	if err != nil {
		return 0
	}
	fmt.Fprintf(c.Out, "%s\n", out)
	return 0
}

// PrintStartHint gives the SessionStart hint, unless a watcher already runs for session n.
func PrintStartHint(c *clienv.Env, n int, hint string) int {
	if clienv.Watched(c, n) {
		return 0
	}
	out, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName":     "SessionStart",
		"additionalContext": hint,
	}})
	if err != nil {
		return 0
	}
	fmt.Fprintf(c.Out, "%s\n", out)
	return 0
}

// ChannelHintText is what the agent reads when a background task notification starts a turn
// on a WhatsApp session. Any job can cause one, not only the watcher. The harness may ask for
// an update or a summary in the terminal. This points the agent to WhatsApp instead, unless
// one of the exceptions below applies, for example the user typed in the terminal after the
// newest WhatsApp item.
const ChannelHintText = "WhatsApp session #%d is the channel. Answer the user only with walkie send. " +
	"The terminal text of this turn is one short line. This wins over a harness note that asks for an update " +
	"and over an output style that asks for a summary or a next step. Three exceptions: when walkie printed " +
	"NOT SENT or WhatsApp is down, say so in the terminal in full with what walkie printed; when the " +
	"watcher stopped and you moved the channel to the terminal, answer in the terminal; and when the user " +
	"typed in the terminal after the newest WhatsApp item, other than /walkie start, answer in the terminal."

// ChannelHintTerminalText is what a notification turn gets when the user typed in the terminal
// after the newest WhatsApp item. The user reads the answer where they last wrote, so the
// terminal stays the channel until a new WhatsApp item comes in.
const ChannelHintTerminalText = "WhatsApp session #%d: the user typed in the terminal after the newest WhatsApp item; " +
	"answer in the terminal, not with walkie send."

// ChannelHintShortText is the one line a notification turn gets between two full reminders. It
// keeps the rule itself, so a turn whose context lost the full text still knows where to answer.
const ChannelHintShortText = "WhatsApp session #%d is still the channel: answer with walkie send, one short line in the terminal."

// WatcherHint tells the agent to start the watcher of session n, settling uncertain replies
// first. It is the same text the resume hint gives.
func WatcherHint(c *clienv.Env, n int) string {
	return StartHint(c, n, fmt.Sprintf("walkie watch %d", n))
}

// StartHint is the watcher hint with the command that starts the watcher. A recovered session
// runs resume instead, since only resume clears a pause.
func StartHint(c *clienv.Env, n int, command string) string {
	var text strings.Builder
	fmt.Fprintf(&text, "WhatsApp session #%d has no watcher running, so replies would never reach you. Before anything else:", n)
	if recs := UncertainReplies(c, n); len(recs) > 0 {
		text.WriteString(" settle each reply still uncertain, because a watcher over an unconfirmed reply exits at once:")
		WriteSettleSteps(&text, n, recs)
		text.WriteString(" then")
	}
	fmt.Fprintf(&text, " run %s with the Bash tool and run_in_background: true.", command)
	return text.String()
}

// AskAbout says whether the guard should ask for the closing answer of the open items. It asks
// once for each item: the ids it asked about stay in the session's stop-asked file, and a stop
// with no new id goes through. Every stop that reaches it leaves only the ids open now in the
// file, so it never grows. An order whose queued answer the outbox sets aside is asked about
// again because the daemon takes its id off the file: see clienv.ForgetAsked. A file that
// cannot be read or written asks every time, because a lost reminder is worse than a repeated
// one.
func AskAbout(c *clienv.Env, n int, open []orderbook.OpenOrder) bool {
	path := filepath.Join(c.SessionDir(n), clienv.StopAskedFile)
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return len(open) > 0
	}
	asked := map[string]bool{}
	for _, id := range strings.Split(string(data), "\n") {
		if id != "" {
			asked[id] = true
		}
	}
	// Each id is one line: SeenOpenEntries lists only items with a delivery record, and the
	// record store refuses an id with a line break.
	var b strings.Builder
	ask := false
	for _, o := range open {
		if !asked[o.ID] {
			ask = true
		}
		b.WriteString(o.ID + "\n")
	}
	if ask || len(asked) != len(open) {
		// A failed write only means the next stop asks again.
		_ = statedir.WriteFile(path, b.String())
	}
	return ask
}
