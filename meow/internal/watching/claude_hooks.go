package watching

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/peers"
	"walkie/internal/phonestart"
	"walkie/internal/queue"
	"walkie/internal/resumeall"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// WatchGuard is the Claude Code Stop hook, and also its PreToolUse hook. It blocks the end of a
// turn while the session should be watched and no watcher runs, and says how to start one. It
// also blocks while the session has orders or reactions the agent read but never closed, and
// says how to close them, so the last message of an answer quotes its order. That second block
// asks once for each open item (see AskAbout). An agent walkie opened that has not joined its
// group is sent to its start instead. It blocks a stop at most once: when the hook says the
// agent was already sent back, the stop goes through. Any doubt lets the stop through, because
// a broken guard must never trap the agent in a turn. On PreToolUse it never blocks: see
// WatchReminder.
func WatchGuard(c *clienv.Env, in io.Reader) int {
	data, err := wire.ReadHookInput(in)
	if err != nil {
		return 0
	}
	var hook struct {
		SessionID      string `json:"session_id"`
		StopHookActive bool   `json:"stop_hook_active"`
		HookEvent      string `json:"hook_event_name"`
	}
	if json.Unmarshal(data, &hook) != nil || hook.SessionID == "" {
		return 0
	}
	// Older Claude Code input has no event name and always meant Stop. Any other event is not
	// ours, so it prints nothing.
	switch hook.HookEvent {
	case "PreToolUse":
		return WatchReminder(c, hook.SessionID)
	case "", "Stop":
	default:
		return 0
	}
	n := clienv.BoundSession(c, hook.SessionID)
	if n == 0 {
		return stopWithNoSession(c, hook.StopHookActive)
	}
	return stopOfSession(c, n, hook.SessionID, hook.StopHookActive)
}

// stopOfSession answers a stop of a conversation that names session n. Only the session's own
// live agent moves anything: a stop from another conversation or another live process goes
// through untouched, since the turn that ended is not the session's.
func stopOfSession(c *clienv.Env, n int, harnessID string, active bool) int {
	// A Claude Code process in another conversation brought this id. It is not the session's
	// agent, so its turn is not the session's turn: nothing moves and nothing is said.
	if fromAnotherConversation(c, n, harnessID) {
		return 0
	}
	// The turn ended, so the board stops counting it as working.
	peers.BoardStop(c, harnessID)
	// A resumed Claude Code runs in a new process, and a watcher restarted with walkie watch
	// never tells the daemon. Every turn ends here, so the record follows the process here.
	// Without it every peer request from the session is refused.
	harness := strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "harness"))
	// Another live process runs this session, so this turn is not its turn. A reminder
	// here would tell the wrong agent to watch it or answer its orders.
	if harnessrt.ProcessOwned(harness) && ownership.HeldByOther(c.SessionDir(n), harness) {
		return 0
	}
	harnessrt.RefreshOwner(c, n, harnessrt.Identity{Name: harness, ID: harnessID})
	if block := stopBlock(c, n, active); block != "" {
		fmt.Fprintf(c.Out, "%s\n", block)
		return 0
	}
	// The stop goes through, so the turn really ended: held answers get their ✅ now.
	peers.TurnEnd(c, n, harnessID)
	return 0
}

// stopWithNoSession answers a stop of a conversation no session holds. It lets the stop
// through, but an agent walkie opened that has not joined yet is sent back once: a question it
// ends its turn with would wait unseen.
func stopWithNoSession(c *clienv.Env, active bool) int {
	if !active && phonestart.NotJoined(c) {
		fmt.Fprintf(c.Out, "%s\n", blockStop(phonestart.NotJoinedReason))
	}
	return 0
}

// stopBlock is the block a stop of session n's own turn prints, or "" to let it through. A
// stop after a block always goes through (active), so a broken guard never traps the agent.
func stopBlock(c *clienv.Env, n int, active bool) string {
	if active || !OnWhatsApp(c, n) {
		return ""
	}
	watch := ShouldWatch(c, n)
	open := SeenOpenEntries(c, n)
	// Each open item is asked about once.
	if !AskAbout(c, n, open) {
		open = nil
	}
	if !watch && len(open) == 0 {
		return ""
	}
	var reason strings.Builder
	if watch {
		fmt.Fprintf(&reason, "WhatsApp session #%d has no watcher running, so replies would never reach you.", n)
		if recs := UncertainReplies(c, n); len(recs) > 0 {
			reason.WriteString(" First settle each reply still uncertain, because a watcher over an unconfirmed reply exits at once:")
			WriteSettleSteps(&reason, n, recs)
		}
		fmt.Fprintf(&reason, " then run walkie watch %d with the Bash tool and run_in_background: true.", n)
	}
	if len(open) > 0 {
		WriteClosingSteps(&reason, n, open)
	}
	reason.WriteString(" Then end the turn.")
	if len(open) > 0 {
		reason.WriteString(" Still waiting on background work? Stop again without sending.")
	}
	return blockStop(strings.TrimSpace(reason.String()))
}

// blockStop is the answer that sends the agent back into its turn with a reason.
func blockStop(reason string) string {
	out, err := json.Marshal(map[string]string{"decision": "block", "reason": reason})
	if err != nil {
		return ""
	}
	return string(out)
}

// ChannelHint is the Claude Code UserPromptSubmit hook. That event also fires when a background
// task notification starts a turn. Such a prompt did not come from the user, so it says where the
// user last wrote. It speaks only for such a prompt on a session that is on WhatsApp. When the
// user typed in this conversation's terminal after the newest WhatsApp item, it says the terminal
// is the channel; otherwise it gives the WhatsApp hint, the full text now and then and a short
// line on the turns between (channelHintText). A prompt the user typed prints nothing and keeps
// its time and conversation (noteTypedPrompt). A running watcher does not matter: the notification
// says nothing about where the user is. Any doubt about the input prints nothing, because a broken
// hint must never get in the way of a turn.
func ChannelHint(c *clienv.Env, in io.Reader) int {
	data, err := wire.ReadHookInput(in)
	if err != nil {
		return 0
	}
	var hook struct {
		SessionID string `json:"session_id"`
		Prompt    string `json:"prompt"`
		Cwd       string `json:"cwd"`
	}
	if json.Unmarshal(data, &hook) != nil || hook.SessionID == "" {
		return 0
	}
	// A typed prompt is terminal work, so it goes on the workspace board.
	peers.BoardPrompt(c, hook.SessionID, hook.Prompt, hook.Cwd)
	n := clienv.BoundSession(c, hook.SessionID)
	if !strings.Contains(hook.Prompt, "<task-notification>") {
		// The user is at the terminal. The record goes, so the WhatsApp reminder that comes once
		// a new item is in is the full text. A record that cannot be removed only delays that:
		// the count brings it back.
		if n != 0 {
			_ = os.Remove(filepath.Join(c.SessionDir(n), ChannelHintFile))
			noteTypedPrompt(c, n, hook.SessionID, hook.Prompt)
		}
		return 0
	}
	if n == 0 || !OnWhatsApp(c, n) {
		return 0
	}
	// The terminal line leaves the count alone: it is short, and the next WhatsApp hint after a
	// new item still follows the count.
	text := fmt.Sprintf(ChannelHintTerminalText, n)
	if !typedAfterNewestItem(c, n, hook.SessionID) {
		text = channelHintText(c, n, hook.SessionID)
	}
	out, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName":     "UserPromptSubmit",
		"additionalContext": text,
	}})
	if err != nil {
		return 0
	}
	fmt.Fprintf(c.Out, "%s\n", out)
	return 0
}

// TerminalPromptFile holds when the user last typed a prompt in the session's terminal, in the
// stamp format last-item uses, and the conversation it was typed in, on one line.
const TerminalPromptFile = "terminal-prompt"

// noteTypedPrompt keeps the time of a prompt typed in session n's terminal, and the
// conversation it was typed in, so a later notification turn of that conversation knows the
// terminal is the channel. /walkie alone, or with start, up or
// resume, makes WhatsApp the channel, so it drops the time instead. A time that cannot be
// written leaves the one before; one that cannot be dropped keeps the terminal line until a new
// WhatsApp item comes in. Neither may stop the turn.
func noteTypedPrompt(c *clienv.Env, n int, conversation, prompt string) {
	path := filepath.Join(c.SessionDir(n), TerminalPromptFile)
	words := strings.Fields(prompt)
	if len(words) > 0 && words[0] == "/walkie" && (len(words) == 1 || words[1] == "start" || words[1] == "up" || words[1] == "resume") {
		_ = os.Remove(path)
		return
	}
	secs := strconv.FormatFloat(float64(clienv.RetryNow().UnixMilli())/1000, 'f', -1, 64)
	_ = statedir.WriteFile(path, secs+" "+conversation+"\n")
}

// typedAfterNewestItem says whether the user typed in session n's terminal, in this
// conversation, after the newest WhatsApp item reached the session. With no item yet, any typed
// prompt is newer. walkie types some prompts itself, like the handoff ask before a takeover,
// and a takeover or a resume binds another conversation, so a time another conversation wrote
// counts as missing. So does one that cannot be read or lies in the future: the WhatsApp hint
// then stays.
func typedAfterNewestItem(c *clienv.Env, n int, conversation string) bool {
	fields := strings.Fields(statedir.SessionFile(c.SessionDir(n), TerminalPromptFile))
	if len(fields) != 2 || fields[1] != conversation {
		return false
	}
	secs, err := strconv.ParseFloat(fields[0], 64)
	// NaN fails the first test and infinity the second.
	if err != nil || !(secs > 0) || secs > float64(clienv.RetryNow().UnixMilli())/1000 {
		return false
	}
	item, ok := clienv.ReadStamp(c, n, "last-item")
	return !ok || time.UnixMilli(int64(math.Round(secs*1000))).After(item)
}

// ChannelHintFile holds, for one session, the conversation the full channel reminder last
// went to and how many short lines followed it.
const ChannelHintFile = "channel-hint"

// channelHintShortLines is how many short lines come between two full reminders. A compaction
// can drop the full text from the context and walkie never hears of it, so the full text comes
// back by count. Ten keeps nine of ten copies of the long text out of the context.
const channelHintShortLines = 10

// channelHintText picks the full reminder or the short line for a notification turn of session
// n in conversation id, and counts the short lines. The full text goes out when the record
// names no full text for this conversation, holds ten short lines, or cannot be read or
// written: any doubt gives the full text. Two hooks at once can lose one count, which only
// adds one short line before the next full text.
func channelHintText(c *clienv.Env, n int, id string) string {
	d := c.SessionDir(n)
	short := 0
	if words := strings.Fields(statedir.SessionFile(d, ChannelHintFile)); len(words) == 2 && words[0] == id {
		if k, err := strconv.Atoi(words[1]); err == nil && k >= 0 && k < channelHintShortLines {
			short = k + 1
		}
	}
	if statedir.WriteFile(filepath.Join(d, ChannelHintFile), fmt.Sprintf("%s %d\n", id, short)) != nil || short == 0 {
		return fmt.Sprintf(ChannelHintText, n)
	}
	return fmt.Sprintf(ChannelHintShortText, n)
}

// ResumeHint is the Claude Code SessionStart hook. When the agent comes back with
// source "resume" and the session should be watched, it tells the agent to start the watcher
// before anything else. With source "fork" it first moves the session whose conversation Claude
// Code carried on here (followFork). A paused or idle session stays paused or idle.
// Any doubt prints nothing, because a broken hint must never get in the way of a session start.
func ResumeHint(c *clienv.Env, in io.Reader) int {
	data, err := wire.ReadHookInput(in)
	if err != nil {
		return 0
	}
	var hook struct {
		SessionID string `json:"session_id"`
		Source    string `json:"source"`
	}
	if json.Unmarshal(data, &hook) != nil || hook.SessionID == "" {
		return 0
	}
	// A recovery reopened this conversation after a restart. Its session may be paused, and
	// only resume clears that, so the hint names resume. A claim is used once: a pause the user
	// sets later must not be undone by it.
	if hook.Source == "resume" {
		if n, claim := resumeall.RecoveryFor(c, hook.SessionID, "Claude Code"); n != 0 && !claim.Registered {
			if fromAnotherConversation(c, n, hook.SessionID) {
				return 0
			}
			resumeall.RegisterRecovery(c, n, claim)
			return PrintStartHint(c, n, StartHint(c, n, fmt.Sprintf("walkie resume %d", n)))
		}
	}
	var n int
	switch hook.Source {
	case "resume":
		n = clienv.BoundSession(c, hook.SessionID)
	case "clear":
		// /new and /clear start a new conversation in the same process; it keeps the session.
		// The move asks Claude's own list itself, before it moves anything.
		n = queue.RebindNewConversationData(c, data)
	case "fork":
		n = followFork(c, hook.SessionID)
	}
	if n == 0 || !ShouldWatch(c, n) {
		return 0
	}
	if hook.Source == "resume" && fromAnotherConversation(c, n, hook.SessionID) {
		return 0
	}
	return PrintStartHint(c, n, WatcherHint(c, n))
}

// followFork moves the one session whose conversation Claude Code carried on under id, in this
// new process, and returns its number, or 0 when nothing moved. /fork and copies that leave the
// old conversation in use start with source fork too, so the source proves nothing: only Claude's
// own files do. The move prints a line for a person, but the hook prints one JSON object or
// nothing, so the move writes to nowhere.
func followFork(c *clienv.Env, id string) int {
	// Any process can write this input. An id not shaped like Claude's stops here, before any
	// wait or file read.
	if !harnesskit.UUIDShape.MatchString(id) || !harnessrt.WaitForOwnEntry(id) {
		return 0
	}
	ident := harnessrt.Identity{Name: "Claude Code", ID: id}
	n := queue.ContinuedSession(c, ident)
	quiet := *c
	quiet.Out, quiet.Err = io.Discard, io.Discard
	if n == 0 || !queue.FollowConversation(&quiet, n, ident) {
		return 0
	}
	return n
}

// fromAnotherConversation says whether Claude's own list shows that the Claude Code process
// behind this hook runs another conversation than id, which it claims for session n. A hook
// brings no harness of its own, so it is the one session n runs.
func fromAnotherConversation(c *clienv.Env, n int, id string) bool {
	harness := strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "harness"))
	return harnessrt.RunsAnotherConversation(c, n, harness, id)
}
