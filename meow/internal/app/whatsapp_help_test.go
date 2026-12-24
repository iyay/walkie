package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/report"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// helpRig is a live session group whose harness the test names.
func helpRig(t *testing.T, harness string) (*server, *fakeWA, string, string) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	// The reply goes out in the background; here it runs at once so the test can read it.
	s.background = func(f func()) { f() }
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	if err := statedir.WriteFile(filepath.Join(dir, "sessions", "1", "harness"), harness+"\n"); err != nil {
		t.Fatal(err)
	}
	return s, wa, dir, g
}

func lastLine(wa *fakeWA) string {
	lines := wa.sentLines()
	if len(lines) == 0 {
		return ""
	}
	return lines[len(lines)-1]
}

func TestHelpInASessionGroupListsItsWords(t *testing.T) {
	for _, word := range []string{"help", "/help", "HELP", " Help "} {
		s, wa, dir, g := helpRig(t, "Claude Code")
		s.onMessage(wire.InMsg{Chat: g, ID: "h", Text: word})
		if got := readQueue(t, dir, 1); len(got) != 0 {
			t.Fatalf("%q queued %+v", word, got)
		}
		text := lastLine(wa)
		for _, want := range []string{"?", "/stop", "/resume", "/close", "/exit", "/hold", "/send", "/cancel", "/new", "/rename [name]", "/btw <question>", "/help", "allow", "deny", "👍"} {
			if !strings.Contains(text, want) {
				t.Fatalf("%q: help lacks %q: %q", word, want, text)
			}
		}
	}
	// A shell command works for every harness, but only once the user allowed it on the computer.
	for _, harness := range []string{"Claude Code", "Codex", "OMP", "pi", "OpenCode"} {
		s, wa, dir, g := helpRig(t, harness)
		for _, on := range []bool{false, true} {
			if on {
				allowShell(t, dir)
			}
			s.onMessage(wire.InMsg{Chat: g, ID: "h", Text: "help"})
			text := lastLine(wa)
			if strings.Contains(text, "- `!<command>` ") != on || strings.Contains(text, "`!stop`") != on {
				t.Fatalf("%s: with the switch on %v the help is %q", harness, on, text)
			}
		}
	}
}

// sessionHelpWithWorkspace is the whole help a Claude Code session in a workspace gets with
// feedback off. The test compares it whole, so the old one-wall text cannot come back.
const sessionHelpWithWorkspace = "*Commands*\n" +
	"Send the word alone. Each word also works without its slash, except `/rename`, `/context`, `/compact`, `/btw` and `/takeover`.\n" +
	"- `?` asks a copy of this conversation for a short status; the agent keeps working and does not see it.\n" +
	"- `/stop` pauses this session; the group stays.\n" +
	"- `/resume` wakes a paused session.\n" +
	"- `/close` closes this session; the agent keeps running in its terminal.\n" +
	"- `/exit` closes this session and ends its agent, once the agent is idle.\n" +
	"- `/new` starts a fresh conversation for the agent.\n" +
	"- `/rename [name]` renames this session everywhere; with no name walkie picks a new word. It needs the slash.\n" +
	"- `/context` shows how full the agent's context is. It needs the slash.\n" +
	"- `/compact [instructions]` compacts the agent's context once it is idle. It needs the slash.\n" +
	"- `/btw <question>` asks a copy of this conversation; the agent keeps working and does not see it. It needs the slash.\n" +
	"- `/help` shows this list.\n" +
	"- `/steer <message>` stops the agent's current work and sends this now.\n" +
	"- Anything else goes to the agent as an order.\n" +
	"\n" +
	"*Gestures/Actions*\n" +
	"1. Swipe reply: answer a question or a permission prompt; on a prompt, `allow` or `deny`. In the Announcement a prompt ends with a code: type `allow <code>` or `deny <code>`. `allow <n>` or `deny <n>` with the session number works only when one prompt of that session waits.\n" +
	"2. Reaction: any emoji on the agent's message reaches the agent, like 👍 for yes. On a held message only 👍 and ❌ count: 👍 sends up to it, ❌ cancels.\n" +
	"\n" +
	"*Multiple messages*\n" +
	"Write one order across several messages; the agent gets them as one.\n" +
	"- `/hold` keeps your next messages.\n" +
	"- `/send` passes them on as one order.\n" +
	"- `/cancel` drops them.\n" +
	"\n" +
	"*Media*\n" +
	"Send files and voice notes like any message; they reach the agent too.\n" +
	"- A photo keeps its caption.\n" +
	"- A voice note becomes text on your Mac.\n" +
	"- PDFs, other documents and videos reach the agent as files.\n" +
	"- You can ask the agent to send you any of these too.\n" +
	"\n" +
	"*Agent status*\n" +
	"- 💭 the agent got your order and is working.\n" +
	"- ✅ done.\n" +
	"- ❓ the agent asked you something and waits for your answer.\n" +
	"- ⚠️ the agent stopped and did not answer.\n" +
	"\n" +
	"*Group/Harness Session*\n" +
	"- `/start` starts a new session in its own group. Add a harness and a terminal, like `/start claude rex`; model and effort can be left out, like `/start claude opus high rex`.\n" +
	"- `/takeover` moves this session to a fresh agent, like `/takeover claude tmux`; from another group or the Announcement name it, like `/takeover #2 claude tmux`.\n" +
	"- A group made on the phone in this community still works. The title is free.\n" +
	"- Put `harness model effort terminal` in its description, like `claude opus high rex`. Model and effort can be left out.\n" +
	"- No description: walkie asks in the group and lists every choice."

// newGroupHelpText is the last block of the session help, which the Announcement shares.
var newGroupHelpText = "*Group/Harness Session*" + strings.SplitN(sessionHelpWithWorkspace, "*Group/Harness Session*", 2)[1]

func TestHelpInTheAnnouncement(t *testing.T) {
	// The harness comes from the bound dispatcher's own harness file, read the way the session
	// help reads it. The workspace record spells it another way and must not count.
	type row struct {
		name, harnessFile, record string
		feedback, shell           bool
		has, lacks                []string
	}
	always := []string{"`?`", "`/stop`", "`/resume`", "`/help`", "`/exit`", "Send it twice", "`allow <code>`", "*Multiple messages*", "`/hold`", "*Media*", "*Agent status*", "*Group/Harness Session*", "`/start`", "`/takeover`"}
	never := []string{"`/close`", "`/rename", "*Gestures/Actions*", "Swipe reply"}
	rows := []row{
		{name: "Claude Code with feedback", harnessFile: "claude code", record: "OpenCode", feedback: true, shell: true,
			has: []string{"`?` asks a copy of the dispatcher for a short status", "`/new`", "`/context`", "`/compact [instructions]`", "`/btw <question>`", "`/steer <message>`", "`/feedback <your thoughts>`", "`!<command>`", "`!stop`"}},
		{name: "Claude Code without feedback", harnessFile: "Claude Code", record: "Codex",
			has: []string{"`/new`", "`/context`", "`/compact [instructions]`", "`/btw <question>`", "`/steer <message>`"}, lacks: []string{"`/feedback", "`!"}},
		{name: "Codex takes /new only", harnessFile: "codex", record: "Claude Code", feedback: true,
			has: []string{"`?` asks the dispatcher for a short status", "`/new`", "`/feedback <your thoughts>`"}, lacks: []string{"`/context`", "`/compact", "`/btw", "`/steer"}},
		{name: "OpenCode takes none of them", harnessFile: "opencode", record: "Claude Code", shell: true,
			has: []string{"`!<command>`", "`!stop`"}, lacks: []string{"`/new`", "`/context`", "`/compact", "`/btw", "`/steer", "`/feedback"}},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			s, wa, dir, ws := announcementGroupRig(t)
			s.background = func(f func()) { f() }
			if err := statedir.WriteFile(filepath.Join(dir, "sessions", "2", "harness"), r.harnessFile+"\n"); err != nil {
				t.Fatal(err)
			}
			if _, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) { w.Dispatcher = r.record }); err != nil {
				t.Fatal(err)
			}
			if r.feedback {
				writeFeedbackConfig(t, dir)
			}
			if r.shell {
				allowShell(t, dir)
			}
			s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "h", Text: "help"})
			for n := 1; n <= 2; n++ {
				if got := readQueue(t, dir, n); len(got) != 0 {
					t.Fatalf("session %d got %+v", n, got)
				}
			}
			text := lastLine(wa)
			if !strings.HasPrefix(text, "text "+ws.Announcement+" *Commands*\nMessages here go to the dispatcher") || !strings.HasSuffix(text, "\n\n"+newGroupHelpText) {
				t.Fatalf("help:\n%s", text)
			}
			for _, w := range append(append([]string{}, always...), r.has...) {
				if !strings.Contains(text, w) {
					t.Errorf("help lacks %s:\n%s", w, text)
				}
			}
			for _, w := range append(append([]string{}, never...), r.lacks...) {
				if strings.Contains(text, w) {
					t.Errorf("help names %s:\n%s", w, text)
				}
			}
		})
	}
	t.Run("with no dispatcher it stays inert", func(t *testing.T) {
		s, wa, dir, ws := announcementRig(t)
		s.background = func(f func()) { f() }
		if _, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) {
			w.Dispatcher, w.Backend, w.DispatcherSession = statedir.NoDispatcher, "", 0
		}); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(dir, "sessions", "2", "role")); err != nil {
			t.Fatal(err)
		}
		// Nothing reads this chat and walkie may not send there, so help changes nothing.
		s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "h", Text: "help"})
		if len(wa.sent) != 0 || len(readQueue(t, dir, 1)) != 0 || len(readQueue(t, dir, 2)) != 0 {
			t.Fatalf("sent %q", wa.sentLines())
		}
	})
}

// writeFeedbackConfig turns feedback on for this state folder, the way walkie feedback does.
func writeFeedbackConfig(t *testing.T, dir string) {
	t.Helper()
	if err := report.NewFeedbackStore(dir).Configure(context.Background(), feedbackTestEndpoint, feedbackTestToken); err != nil {
		t.Fatal(err)
	}
}
