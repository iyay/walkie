package phonestart

import (
	"slices"
	"strings"
	"testing"

	"walkie/internal/harnesskit"
	"walkie/internal/platform"
	"walkie/internal/terminals"
)

// offeredBy is what TerminalChoices gives on a machine that has every program and a Rex server,
// and whose Ghostty check answers ghostty. No test asks the real Mac.
func offeredBy(t *testing.T, ghostty bool) []string {
	t.Helper()
	dir := t.TempDir()
	if err := terminals.SaveRexServer(dir, terminals.RexServer{Socket: "unix:///x", Program: "/opt/rex"}); err != nil {
		t.Fatal(err)
	}
	oldLook, oldGhostty := platform.LookProgram, terminals.GhosttyInstalled
	platform.LookProgram = func(name string) (string, error) { return "/bin/" + name, nil }
	terminals.GhosttyInstalled = func() bool { return ghostty }
	t.Cleanup(func() { platform.LookProgram, terminals.GhosttyInstalled = oldLook, oldGhostty })
	return TerminalChoices(dir)
}

// The one launch message: bold titles, every word to type in code marks, a blank line between
// sections, the App section only for a harness with a desktop app, and the suggested pair in the
// example.
func TestTheLaunchMessage(t *testing.T) {
	every := []string{"Claude Code", "Codex", "OMP", "pi", "OpenCode"}
	all := offeredBy(t, true)
	t.Run("a machine that offers every harness and terminal", func(t *testing.T) {
		got := ChoiceQuestion(every, all, GroupChoice{"Claude Code", "rex"}, "")
		want := "Send /start with a harness and a terminal, like: `/start claude rex`\n\n" +
			"*Harness*\n`claude`, `codex`, `omp`, `pi`, `opencode`\n\n" +
			"*Terminal*\n`herdr`, `herdr-app`, `tmux`, `terminal`, `rex`, `ghostty`\n\n" +
			"*App*\n`claude app`, `codex app`\n\n" +
			"*Model and effort (optional)*\nLike: `/start claude rex opus high`\n\n" +
			"*Effort for claude*\n`low`, `medium`, `high`, `xhigh`, `max`\n\n" +
			"*Effort for codex*\n`none`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`\n\n" +
			"*Effort for omp*\n`off`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`, `auto`\n\n" +
			"*Effort for pi*\n`off`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`"
		if got != want {
			t.Fatalf("got:\n%s\n\nwant:\n%s", got, want)
		}
	})
	t.Run("a Mac with no Ghostty does not offer it, and a start that names it is told no", func(t *testing.T) {
		offered := offeredBy(t, false)
		if slices.Contains(offered, "ghostty") || !slices.Equal(offered, []string{"herdr", "herdr-app", "tmux", "terminal", "rex"}) {
			t.Fatalf("offered %v", offered)
		}
		if !terminals.KnownBackend("ghostty") || !harnesskit.IsTerminalWord("ghostty") {
			t.Fatal("the word ghostty must stay known")
		}
		if _, _, bad := SortLaunchWords([]string{"claude", "ghostty"}, []string{"Claude Code"}, offered); bad != "ghostty" {
			t.Fatalf("bad %q", bad)
		}
	})
	t.Run("a reason comes first with a blank line after it", func(t *testing.T) {
		got := ChoiceQuestion(every, all, GroupChoice{"Claude Code", "rex"}, "Claude Code does not take the effort none.")
		if !strings.HasPrefix(got, "Claude Code does not take the effort none.\n\nSend /start with") {
			t.Fatalf("%s", got)
		}
	})
	t.Run("one harness and one terminal, with no app and no tuning", func(t *testing.T) {
		got := ChoiceQuestion([]string{"OpenCode"}, []string{"tmux"}, GroupChoice{"OpenCode", "tmux"}, "")
		want := "Send /start with a harness and a terminal, like: `/start opencode tmux`\n\n" +
			"*Harness*\n`opencode`\n\n" +
			"*Terminal*\n`tmux`"
		if got != want {
			t.Fatalf("got:\n%s\n\nwant:\n%s", got, want)
		}
	})
	t.Run("a suggestion this machine does not offer gives way to the first of each", func(t *testing.T) {
		got := ChoiceQuestion([]string{"Codex", "OMP"}, []string{"tmux", "rex"}, GroupChoice{"Claude Code", "herdr"}, "")
		if !strings.HasPrefix(got, "Send /start with a harness and a terminal, like: `/start codex tmux`\n\n") ||
			!strings.Contains(got, "*App*\n`codex app`\n\n") || !strings.Contains(got, "Like: `/start codex tmux <model> high`") {
			t.Fatalf("%s", got)
		}
	})
	t.Run("the suggested pair is the example when it is offered", func(t *testing.T) {
		got := ChoiceQuestion([]string{"Codex", "OMP"}, []string{"tmux", "rex"}, GroupChoice{"OMP", "rex"}, "")
		if !strings.HasPrefix(got, "Send /start with a harness and a terminal, like: `/start omp rex`\n\n") ||
			!strings.Contains(got, "Like: `/start omp rex <model> high`") {
			t.Fatalf("%s", got)
		}
	})
}

func TestTheQuestionNamesTheModelAndEffortWords(t *testing.T) {
	q := ChoiceQuestion([]string{"Claude Code", "OpenCode"}, []string{"rex"}, GroupChoice{"Claude Code", "rex"}, "")
	if !strings.Contains(q, "`/start claude rex opus high`") || !strings.Contains(q, "*Effort for claude*\n`low`, `medium`, `high`, `xhigh`, `max`") || strings.Contains(q, "Effort for opencode") {
		t.Fatalf("%s", q)
	}
	if q := ChoiceQuestion([]string{"OpenCode"}, []string{"rex"}, GroupChoice{"OpenCode", "rex"}, ""); strings.Contains(q, "Effort") || strings.Contains(q, "model") {
		t.Fatalf("%s", q)
	}
}
