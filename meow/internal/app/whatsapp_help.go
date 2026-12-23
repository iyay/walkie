package app

import (
	"fmt"
	"os"
	"strings"

	"walkie/internal/chatgroups"
	"walkie/internal/delivery"
	"walkie/internal/launcher"
	"walkie/internal/lifecycle"
	"walkie/internal/report"
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"
)

// takesNew says whether walkie can start a fresh conversation for this harness from WhatsApp.
func takesNew(harness string) bool {
	_, ok := launcher.NewSessionHarnesses[harness]
	return ok || harness == "Codex"
}

// statusLine is the help line of "?". who is the agent, and copied is what a copy is made of. Where
// no copy can answer, the agent answers itself.
func statusLine(harness, who, copied string) string {
	if canCopy(harness) {
		return "- `?` asks a copy of " + copied + " for a short status; " + who + " keeps working and does not see it."
	}
	return "- `?` asks " + who + " for a short status."
}

// sessionHelp is the help a session group gets. It comes in titled blocks with a blank line
// between them, since one long list was hard to read on a phone. A word shows only where it
// works. workspace says whether the session sits in a community, where a new group starts an
// agent; without one a new agent starts from the terminal. shell says whether the user allowed
// commands from WhatsApp.
func sessionHelp(harness string, feedback, workspace, shell bool) string {
	commands := []string{
		"*Commands*",
		"Send the word alone. Each word also works without its slash, except " + slashOnlyWords(harness, workspace) + ".",
		statusLine(harness, "the agent", "this conversation"),
		"- `/stop` pauses this session; the group stays.",
		"- `/resume` wakes a paused session.",
		"- `/close` closes this session; the agent keeps running in its terminal.",
		"- `/exit` closes this session and ends its agent, once the agent is idle.",
	}
	if takesNew(harness) {
		commands = append(commands, "- `/new` starts a fresh conversation for the agent.")
	}
	commands = append(commands, "- `/rename [name]` renames this session everywhere; with no name walkie picks a new word. It needs the slash.")
	// Only Claude Code transcripts are read for now, and only its conversations can be copied.
	if harness == "Claude Code" {
		commands = append(commands, "- `/context` shows how full the agent's context is. It needs the slash.", "- `/compact [instructions]` compacts the agent's context once it is idle. It needs the slash.", "- `/btw <question>` asks a copy of this conversation; the agent keeps working and does not see it. It needs the slash.")
	}
	if shell {
		commands = append(commands, shellHelp)
	}
	if feedback {
		commands = append(commands, "- `/feedback <your thoughts>` sends feedback to the maintainer.")
	}
	commands = append(commands, "- `/help` shows this list.")
	// Only a Claude Code turn can be cut today; elsewhere a steer is a normal order.
	if harness == "Claude Code" {
		commands = append(commands, "- `/steer <message>` stops the agent's current work and sends this now.")
	}
	commands = append(commands, "- Anything else goes to the agent as an order.")
	blocks := []string{
		strings.Join(commands, "\n"),
		"*Gestures/Actions*\n" +
			"1. Swipe reply: answer a question or a permission prompt; on a prompt, `allow` or `deny`. In the Announcement a prompt ends with a code: type `allow <code>` or `deny <code>`. `allow <n>` or `deny <n>` with the session number works only when one prompt of that session waits.\n" +
			"2. Reaction: any emoji on the agent's message reaches the agent, like 👍 for yes. On a held message only 👍 and ❌ count: 👍 sends up to it, ❌ cancels.",
		holdHelp,
		mediaHelp,
		statusHelp,
	}
	if workspace {
		blocks = append(blocks, newGroupHelp)
	} else {
		// Only phone groups read the description words, so they are left out here.
		blocks = append(blocks, "*Group/Harness Session*\n- Run `walkie up` in the new agent's terminal.")
	}
	return strings.Join(blocks, "\n\n")
}

// slashOnlyWords names the words this help shows that the daemon reads only with their slash,
// like "`/rename`, `/context`, `/compact` and `/btw`". The rest of the help shows each of them under
// the same rule, so a word is named here only where it is shown.
func slashOnlyWords(harness string, workspace bool) string {
	words := []string{"`/rename`"}
	if harness == "Claude Code" {
		words = append(words, "`/context`", "`/compact`", "`/btw`")
	}
	if workspace {
		words = append(words, "`/takeover`")
	}
	if len(words) == 1 {
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// shellHelp is a line, and holdHelp, mediaHelp and statusHelp are blocks, that the session help and
// the Announcement help share, so the two never drift apart.
const (
	shellHelp = "- `!<command>` runs a shell command on your computer and sends the output here; no agent sees it. `!stop` ends it."
	holdHelp  = "*Multiple messages*\n" +
		"Write one order across several messages; the agent gets them as one.\n" +
		"- `/hold` keeps your next messages.\n" +
		"- `/send` passes them on as one order.\n" +
		"- `/cancel` drops them."
	mediaHelp = "*Media*\n" +
		"Send files and voice notes like any message; they reach the agent too.\n" +
		"- A photo keeps its caption.\n" +
		"- A voice note becomes text on your Mac.\n" +
		"- PDFs, other documents and videos reach the agent as files.\n" +
		"- You can ask the agent to send you any of these too."
	statusHelp = "*Agent status*\n" +
		"- 💭 the agent got your order and is working.\n" +
		"- ✅ done.\n" +
		"- ❓ the agent asked you something and waits for your answer.\n" +
		"- ⚠️ the agent stopped and did not answer."
)

// newGroupHelp says how to start another agent from the phone. The session help and the
// Announcement help both use it, so the two never drift apart. /start comes first: it can
// reuse a parked group, while a group made on the phone always spends a create.
const newGroupHelp = "*Group/Harness Session*\n" +
	"- `/start` starts a new session in its own group. Add a harness and a terminal, like `/start claude rex`; model and effort can be left out, like `/start claude opus high rex`.\n" +
	"- `/takeover` moves this session to a fresh agent, like `/takeover claude tmux`; from another group or the Announcement name it, like `/takeover #2 claude tmux`.\n" +
	"- A group made on the phone in this community still works. The title is free.\n" +
	"- Put `harness model effort terminal` in its description, like `claude opus high rex`. Model and effort can be left out.\n" +
	"- No description: walkie asks in the group and lists every choice."

// announcementHelp lists what the Announcement takes, in the same blocks as the session help.
// harness is the bound dispatcher's own, so a word shows under the same rule as in a session
// group. It has no /close or /rename and no Gestures block: neither works here. An
// Announcement with no dispatcher is not read at all and walkie may not send there, so it gets
// no help.
func announcementHelp(harness string, feedback, shell bool) string {
	lines := []string{"*Commands*",
		"Messages here go to the dispatcher, which runs this project's agents.",
		"A permission prompt that waits here ends with a code. Type `allow <code>` or `deny <code>`, like `allow 5k7q`. `allow <n>` or `deny <n>` with the session number works only when one prompt of that session waits; if it does not, walkie points you to the waiting prompt, and you type the code on its last line.",
		"Send the word alone:",
		statusLine(harness, "the dispatcher", "the dispatcher")}
	if takesNew(harness) {
		lines = append(lines, "- `/new` starts a fresh conversation for the dispatcher.")
	}
	lines = append(lines,
		"- `/stop` pauses the dispatcher; `/resume` wakes it.",
		"- `/exit` removes this workspace, every group and the community. Send it twice.")
	// Only Claude Code transcripts are read for now, and only its conversations can be copied.
	if harness == "Claude Code" {
		lines = append(lines, "- `/context` shows how full the dispatcher's context is. It needs the slash.", "- `/compact [instructions]` compacts the dispatcher's context once it is idle. It needs the slash.", "- `/btw <question>` asks a copy of the dispatcher; the dispatcher keeps working and does not see it. It needs the slash.")
	}
	if shell {
		lines = append(lines, shellHelp)
	}
	if feedback {
		lines = append(lines, "- `/feedback <your thoughts>` sends feedback to the maintainer.")
	}
	lines = append(lines, "- `/help` shows this list.")
	// Only a Claude Code turn can be cut today; elsewhere a steer is a normal order.
	if harness == "Claude Code" {
		lines = append(lines, "- `/steer <message>` stops the dispatcher's current work and sends this now.")
	}
	lines = append(lines, "- Anything else goes to the dispatcher as an order.")
	return strings.Join([]string{strings.Join(lines, "\n"), holdHelp, mediaHelp, statusHelp, newGroupHelp}, "\n\n")
}

// answerHelp answers help in a session group or the Announcement, and says so. It runs before
// the hold, so help is never held, and it works while the session is paused. A pending phone
// group answers help with its question instead (pendingAnswer).
func (s *server) answerHelp(m wire.InMsg, st delivery.SessionState) bool {
	if whatsapp.Word(m) != "help" {
		return false
	}
	s.mu.Lock()
	echo, announcement, n := lifecycle.WordPlace(st, m)
	s.mu.Unlock()
	if echo {
		return false
	}
	if !announcement && n != 0 {
		harness := harnessOf(s.dir, n)
		inWorkspace := strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(s.dir, n), "workspace")) != ""
		_, err := report.NewFeedbackStore(s.dir).Config()
		s.background(func() { s.groupNote(m.Chat, sessionHelp(harness, err == nil, inWorkspace, upkeep.ShellOn(s.dir))) })
		return true
	}
	if !announcement {
		return false
	}
	_, ok, err := chatgroups.AnnouncementWorkspace(s.dir, m.Chat)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: help:", err)
	}
	if !ok {
		return false
	}
	harness := harnessOf(s.dir, st.Announcement[m.Chat])
	_, ferr := report.NewFeedbackStore(s.dir).Config()
	s.background(func() { s.groupNote(m.Chat, announcementHelp(harness, ferr == nil, upkeep.ShellOn(s.dir))) })
	return true
}
