package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"walkie/internal/harnessrt"
	"walkie/internal/wire"

	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

// namingRig is session 1 in a tmux pane walkie owns, with a word, served by a test daemon. The
// fake terminal answers each screen read from screens in turn, the last one again, and keeps
// every typed text and every rename.
type namingRig struct {
	s       *server
	dir, d  string
	typed   []string
	renames [][]string
}

func newNamingRig(t *testing.T, harness string, screens ...string) *namingRig {
	t.Helper()
	h := newHandOverRig(t, `{"backend":"tmux","pane":"%5"}`)
	r := &namingRig{s: h.s, dir: h.dir, d: h.d}
	statedir.WriteFile(filepath.Join(r.d, "harness"), harness+"\n")
	statedir.WriteFile(filepath.Join(r.d, "name"), "ouranos\n")
	os.Remove(filepath.Join(r.d, "stop"))
	read := 0
	var mu sync.Mutex
	terminals.RealTermRun = func(_ context.Context, argv []string, _ string) (string, error) {
		// Two waiting renames read the pane at once, so the fake keeps its counts under a lock.
		mu.Lock()
		defer mu.Unlock()
		switch {
		case len(argv) > 2 && argv[2] == "display-message":
			return "9800003\n", nil
		case len(argv) > 2 && argv[2] == "capture-pane":
			screen := screens[min(read, len(screens)-1)]
			read++
			return screen, nil
		case len(argv) > 2 && (argv[2] == "select-pane" || argv[2] == "rename-window" || argv[2] == "list-panes"):
			r.renames = append(r.renames, argv)
			return "%5\n", nil
		case len(argv) > 3 && argv[2] == "send-keys" && argv[len(argv)-1] != "Enter":
			r.typed = append(r.typed, argv[len(argv)-1])
		}
		return "", nil
	}
	return r
}

func (r *namingRig) name(t *testing.T) {
	t.Helper()
	if got := r.s.handle(wire.Request{Cmd: "namesession", To: "1"}); !got.OK {
		t.Fatalf("namesession: %+v", got)
	}
	r.s.wakes.Wait()
}

var idleClaude = claudeScreen(claudeDone, "❯ "+reset)
var busyClaude = claudeScreen([]string{"✽ Bootstrapping… (11s · ↓ 589 tokens)"}, reset+grey+"❯ "+reset)

// Each harness gets its own rename command with the group name, and only that text is typed.
func TestNameSessionTypesEachHarnessCommand(t *testing.T) {
	for harness, want := range map[string]string{
		"Claude Code": "/rename #1 ouranos",
		"OMP":         "/rename #1 ouranos",
		"pi":          "/name #1 ouranos",
	} {
		t.Run(harness, func(t *testing.T) {
			r := newNamingRig(t, harness, idleClaude)
			if harness != "Claude Code" {
				// The idle test reads a Claude Code frame, so the screen check is told the pane is idle.
				old := harnessrt.PaneIdleCheck
				harnessrt.PaneIdleCheck = func(context.Context, terminals.TermRun, terminals.PaneRecord, string) (bool, string) { return true, "" }
				t.Cleanup(func() { harnessrt.PaneIdleCheck = old })
			}
			r.name(t)
			if len(r.typed) != 1 || r.typed[0] != want {
				t.Fatalf("typed %q, want only %q", r.typed, want)
			}
		})
	}
}

// The pane and its window take the group name too.
func TestNameSessionRenamesThePane(t *testing.T) {
	r := newNamingRig(t, "Claude Code", idleClaude)
	r.name(t)
	var title bool
	for _, c := range r.renames {
		if c[2] == "select-pane" && c[len(c)-1] == "#1 ouranos" {
			title = true
		}
	}
	if !title {
		t.Fatalf("renames %q, want the pane titled #1 ouranos", r.renames)
	}
}

// A harness that takes no name gets nothing typed, and one log line says why. Agent has no
// rename command. OpenCode has no screen walkie can read as idle, so its line must not say the
// pane stayed busy.
func TestNameSessionSkipsAHarnessWithNoRename(t *testing.T) {
	for _, tc := range []struct {
		harness string
		want    string // the words the log line holds
		not     string // the words it must not hold
	}{
		{harness: "Agent", want: "Agent"},
		{harness: "OpenCode", want: "cannot rename", not: "stayed busy"},
	} {
		t.Run(tc.harness, func(t *testing.T) {
			r := newNamingRig(t, tc.harness, idleClaude)
			log := captureStderr(t, func() { r.name(t) })
			if len(r.typed) != 0 || strings.Count(log, "\n") != 1 || !strings.Contains(log, tc.want) || (tc.not != "" && strings.Contains(log, tc.not)) {
				t.Fatalf("typed %q, log %q, want one skip line", r.typed, log)
			}
		})
	}
}

// A busy pane is waited for: the rename goes in once it reads idle.
func TestNameSessionWaitsForAnIdlePane(t *testing.T) {
	r := newNamingRig(t, "Claude Code", busyClaude, busyClaude, idleClaude)
	// Nothing goes in while the pane reads busy: the first read is busy, so the first try types nothing.
	if done, _ := r.s.names.Try(1, r.d, "Claude Code", "/rename"); done {
		t.Fatal("a busy pane was treated as done")
	}
	if len(r.typed) != 0 {
		t.Fatalf("typed %q into a busy pane", r.typed)
	}
	r.name(t)
	if len(r.typed) != 1 || r.typed[0] != "/rename #1 ouranos" {
		t.Fatalf("typed %q, want the rename once the pane is idle", r.typed)
	}
}

// A pane busy until the limit gets nothing typed and one log line, never a group message.
func TestNameSessionGivesUpOnABusyPane(t *testing.T) {
	r := newNamingRig(t, "Claude Code", busyClaude)
	log := captureStderr(t, func() { r.name(t) })
	if len(r.typed) != 0 || strings.Count(log, "\n") != 1 {
		t.Fatalf("typed %q, log %q, want nothing typed and one line", r.typed, log)
	}
}

// A second request while one waits replaces the name, so only the newest is typed, once.
func TestNameSessionKeepsOnePendingRename(t *testing.T) {
	r := newNamingRig(t, "Claude Code", busyClaude, busyClaude, busyClaude, idleClaude)
	// The first wait runs on its own here, so the second request can swap the name it types.
	harnessrt.NamingAsync = true
	t.Cleanup(func() { r.s.wakes.Wait(); harnessrt.NamingAsync = false })
	if got := r.s.handle(wire.Request{Cmd: "namesession", To: "1"}); !got.OK {
		t.Fatalf("namesession: %+v", got)
	}
	statedir.WriteFile(filepath.Join(r.d, "name"), "lyra\n")
	if got := r.s.handle(wire.Request{Cmd: "namesession", To: "1"}); !got.OK {
		t.Fatalf("second namesession: %+v", got)
	}
	r.s.wakes.Wait()
	if len(r.typed) != 1 || r.typed[0] != "/rename #1 lyra" {
		t.Fatalf("typed %q, want only the newest name", r.typed)
	}
}

// A pane walkie does not own is never typed into.
func TestNameSessionNeverTypesIntoAPaneItDoesNotOwn(t *testing.T) {
	r := newNamingRig(t, "Claude Code", idleClaude)
	statedir.WriteFile(filepath.Join(r.d, "harness-pid"), `{"pid":9800099,"start":`+"1"+"}\n")
	log := captureStderr(t, func() { r.name(t) })
	if len(r.typed) != 0 || strings.Count(log, "\n") != 1 {
		t.Fatalf("typed %q, log %q", r.typed, log)
	}
}

// A request for a session that does not exist is refused.
func TestNameSessionRefusesAnUnknownSession(t *testing.T) {
	r := newNamingRig(t, "Claude Code", idleClaude)
	for _, to := range []string{"", "0", "abc", "99"} {
		if got := r.s.handle(wire.Request{Cmd: "namesession", To: to}); got.OK {
			t.Fatalf("namesession to %q: %+v, want a refusal", to, got)
		}
	}
}

// A name file a person or an agent edited by hand never reaches the pane: only a listed word or
// a name the /rename rule takes is typed or set as a title.
func TestNameSessionTypesOnlyAValidGroupName(t *testing.T) {
	for _, bad := range []string{"ouranos\n!rm -rf ~", "ouranos; rm -rf ~", "my  word", "café", "a`b", strings.Repeat("a", 25)} {
		t.Run(bad, func(t *testing.T) {
			r := newNamingRig(t, "Claude Code", idleClaude)
			statedir.WriteFile(filepath.Join(r.d, "name"), bad+"\n")
			log := captureStderr(t, func() { r.name(t) })
			if len(r.typed) != 0 || len(r.renames) != 0 || strings.Count(log, "\n") != 1 {
				t.Fatalf("typed %q, renames %q, log %q, want nothing and one line", r.typed, r.renames, log)
			}
		})
	}
	t.Run("no word is Session 1", func(t *testing.T) {
		r := newNamingRig(t, "Claude Code", idleClaude)
		os.Remove(filepath.Join(r.d, "name"))
		r.name(t)
		if len(r.typed) != 1 || r.typed[0] != "/rename Session 1" {
			t.Fatalf("typed %q, want /rename Session 1", r.typed)
		}
	})
	t.Run("a picked name is typed", func(t *testing.T) {
		r := newNamingRig(t, "Claude Code", idleClaude)
		statedir.WriteFile(filepath.Join(r.d, "name"), "My api-work 2\n")
		r.name(t)
		if len(r.typed) != 1 || r.typed[0] != "/rename #1 My api-work 2" {
			t.Fatalf("typed %q, want /rename #1 My api-work 2", r.typed)
		}
	})
}

// A Codex pane is read with Codex's own idle frame, so its rename goes in once it waits.
func TestNameSessionReadsACodexPaneIdle(t *testing.T) {
	r := newNamingRig(t, "Codex", codexIdleScreen())
	r.name(t)
	if len(r.typed) != 1 || r.typed[0] != "/rename #1 ouranos" {
		t.Fatalf("typed %q, want the rename in the idle Codex pane", r.typed)
	}
}

// A Codex pane that shows a turn at work gets nothing typed.
func TestNameSessionWaitsForABusyCodexPane(t *testing.T) {
	busy := "• Working (3s • esc to interrupt)\n" + codexIdleScreen()
	r := newNamingRig(t, "Codex", busy)
	if done, _ := r.s.names.Try(1, r.d, "Codex", "/rename"); done || len(r.typed) != 0 {
		t.Fatalf("typed %q into a busy Codex pane", r.typed)
	}
}
