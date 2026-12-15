package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/lifecycle"
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
)

// upRig is the owner rig of resume: session 1 belongs to this Claude Code conversation and is
// paused. It also records a detached watcher start, so a test sees which watcher up chose.
func upRig(t *testing.T) (*handOverRig, *[]string, *[]int) {
	t.Helper()
	r, ran := ownerResumeRig(t)
	var detached []int
	old := upkeep.UpDetach
	upkeep.UpDetach = func(_ context.Context, _ *clienv.Env, n int) int { detached = append(detached, n); return 0 }
	t.Cleanup(func() { upkeep.UpDetach = old })
	return r, ran, &detached
}

var upOwner = []string{"--harness", "Claude Code", "--harness-id", "owner-conversation"}

func unpause(t *testing.T, r *handOverRig) {
	t.Helper()
	if err := os.Remove(filepath.Join(r.d, "stop")); err != nil {
		t.Fatal(err)
	}
}

// idleOnly swaps the rig's stop mark for an idle mark: the 6-hour idle stop, which the user
// did not choose, so up may still end it.
func idleOnly(t *testing.T, r *handOverRig) {
	t.Helper()
	unpause(t, r)
	statedir.WriteFile(filepath.Join(r.d, "idle"), "")
}

// A session paused by the idle stop goes through resume's own path: its watcher starts as
// --resumed, so the batch it last printed is dropped and never accepted.
func TestUpResumesAPausedSession(t *testing.T) {
	r, ran, _ := upRig(t)
	idleOnly(t, r)
	code, out, errOut := runTestCLI(t, r.dir, append([]string{"up"}, upOwner...)...)
	if code != 0 || !strings.HasPrefix(out, "session #1: resumed\n") {
		t.Fatalf("up: exit %d (out %q err %q), want the resumed line first", code, out, errOut)
	}
	if len(*ran) != 4 || (*ran)[1] != "watch" || (*ran)[2] != "1" || (*ran)[3] != "--resumed" {
		t.Fatalf("ran %q, want watch 1 --resumed", *ran)
	}
	if _, err := os.Stat(filepath.Join(r.d, "idle")); !os.IsNotExist(err) {
		t.Fatalf("the pause mark stayed: %v", err)
	}
}

// sessionFolders counts the session folders, so a test sees whether a command made a session.
func sessionFolders(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

// Claude Code moved session 1's conversation to the one this test runs as, while the old process
// still runs. up and start give it session 1, moved the way resume moves it, and make no session
// and no group. The number comes first, since up reads it there, and the move line comes once,
// after it. Then the door goes on as the owner's: up wakes the paused session here.
func TestUpAndStartGiveAForkedConversationItsSession(t *testing.T) {
	for _, door := range []struct {
		verb string
		// first is the line before the move line, and execed the watcher command the door ran.
		first, execed string
	}{
		{"up", "session #1: resumed", "watch 1 --resumed"},
		{"start", "1", ""},
	} {
		t.Run(door.verb, func(t *testing.T) {
			r := newForkRig(t)
			idleOnly(t, r.handOverRig)
			wa := r.s.wa.(*fakeWA)
			sessions, groups := sessionFolders(t, r.dir), len(wa.madeNames)
			code, out, errOut := runTestCLI(t, r.dir, door.verb)
			move := "session #1: moved from Claude Code session " + r.owner + " to this session"
			lines := strings.Split(out, "\n")
			if code != 0 || len(lines) < 2 || lines[0] != door.first || lines[1] != move || strings.Count(out, move) != 1 {
				t.Fatalf("exit %d (out %q err %q); want %q, then %q once", code, out, errOut, door.first, move)
			}
			if got := strings.Join(r.execed, " "); got != door.execed {
				t.Fatalf("ran %q, want %q", got, door.execed)
			}
			r.moved(t, out)
			if got := sessionFolders(t, r.dir); got != sessions || len(wa.madeNames) != groups {
				t.Fatalf("sessions %d then %d, groups made %d then %d; want no new session or group", sessions, got, groups, len(wa.madeNames))
			}
		})
	}
}

// A conversation that no continued-in record leads to gets what up gave it before: the list of
// sessions it may take, with session 1 left to its owner and nothing made or stopped.
func TestUpFromAConversationThatContinuesNoSessionIsTreatedAsBefore(t *testing.T) {
	r := newForkRig(t)
	idleOnly(t, r.handOverRig)
	if err := os.Remove(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p", r.owner+".jsonl")); err != nil {
		t.Fatal(err)
	}
	wa := r.s.wa.(*fakeWA)
	owner := func() string {
		return statedir.SessionFile(r.d, "harness-id") + statedir.SessionFile(r.d, "harness-pid") + statedir.SessionFile(r.d, "owner")
	}
	before, sessions, groups := owner(), sessionFolders(t, r.dir), len(wa.madeNames)
	code, out, errOut := runTestCLI(t, r.dir, "up")
	r.s.wakes.Wait()
	if code != 3 || !strings.HasPrefix(out, "REUSE AVAILABLE\n") || strings.Contains(out, "moved from") {
		t.Fatalf("exit %d (out %q err %q), want exit 3 and the list", code, out, errOut)
	}
	if after := owner(); after != before || !strings.HasPrefix(before, r.owner+"\n{") {
		t.Fatalf("the owner on record became %q, want %q", after, before)
	}
	if got := sessionFolders(t, r.dir); got != sessions || len(wa.madeNames) != groups || len(r.stopped) != 0 || len(r.execed) != 0 {
		t.Fatalf("sessions %d then %d, groups made %d then %d, stopped %v, ran %q; want none of it", sessions, got, groups, len(wa.madeNames), r.stopped, r.execed)
	}
}

// A stop mark is the user's own pause, from /stop on WhatsApp or walkie stop. No form of up
// ends it: an agent that runs up again to re-arm its watcher must not wake a session the user
// stopped. Only /resume or walkie resume does. A stream goes back to waiting in the pause.
func TestUpKeepsAStopMark(t *testing.T) {
	const line = "session #1: stopped; /resume on WhatsApp or walkie resume 1 wakes it\n"
	for _, tc := range []struct {
		name  string
		extra []string
		want  []string
	}{
		{"plain", nil, nil},
		{"stream", []string{"--stream"}, []string{"watch", "1", "--stream"}},
		{"no watch", []string{"--no-watch"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, ran, detached := upRig(t)
			code, out, errOut := runTestCLI(t, r.dir, append(append([]string{"up"}, tc.extra...), upOwner...)...)
			if code != 0 || !strings.HasPrefix(out, line) {
				t.Fatalf("up: exit %d (out %q err %q), want the stopped line first", code, out, errOut)
			}
			if !statedir.FileExists(filepath.Join(r.d, "stop")) {
				t.Fatal("up removed the stop mark")
			}
			var got []string
			if len(*ran) > 0 {
				got = (*ran)[1:]
			}
			if !slices.Equal(got, tc.want) || len(*detached) != 0 {
				t.Fatalf("ran %q detached %v, want %q", *ran, *detached, tc.want)
			}
		})
	}
}

// An unpaused Claude Code session with no watcher gets one: up becomes walkie watch <n>, or the
// stream with --stream.
func TestUpBecomesTheWatcherOfAClaudeCodeSession(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra []string
		want  []string
	}{
		{"plain", nil, []string{"watch", "1"}},
		{"stream", []string{"--stream"}, []string{"watch", "1", "--stream"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, ran, detached := upRig(t)
			unpause(t, r)
			code, out, errOut := runTestCLI(t, r.dir, append(append([]string{"up"}, tc.extra...), upOwner...)...)
			if code != 0 || !strings.HasPrefix(out, "session #1: watching\n") {
				t.Fatalf("up: exit %d (out %q err %q), want the watching line first", code, out, errOut)
			}
			if len(*ran) == 0 || !slices.Equal((*ran)[1:], tc.want) || len(*detached) != 0 {
				t.Fatalf("ran %q detached %v, want %q in the foreground", *ran, *detached, tc.want)
			}
		})
	}
}

// A second up while a watcher runs changes nothing.
func TestUpLeavesAWatchedSessionAlone(t *testing.T) {
	r, ran, detached := upRig(t)
	unpause(t, r)
	statedir.WriteFile(filepath.Join(r.d, "watch.pid"), strconv.Itoa(os.Getpid())+"\n")
	code, out, errOut := runTestCLI(t, r.dir, append([]string{"up"}, upOwner...)...)
	if code != 0 || !strings.HasPrefix(out, "session #1 is already watched\n") {
		t.Fatalf("up: exit %d (out %q err %q), want the already-watched line", code, out, errOut)
	}
	if len(*ran) != 0 || len(*detached) != 0 {
		t.Fatalf("a watched session got another watcher: ran %q detached %v", *ran, *detached)
	}
}

// --no-watch binds the session and, for a paused one, clears the pause, but starts no watcher
// in any state.
func TestUpNoWatchStartsNoWatcher(t *testing.T) {
	t.Run("paused", func(t *testing.T) {
		r, ran, detached := upRig(t)
		idleOnly(t, r)
		code, out, errOut := runTestCLI(t, r.dir, append([]string{"up", "--no-watch"}, upOwner...)...)
		if code != 0 || !strings.HasPrefix(out, "session #1: resumed\n") {
			t.Fatalf("up: exit %d (out %q err %q)", code, out, errOut)
		}
		if len(*ran) != 0 || len(*detached) != 0 {
			t.Fatalf("--no-watch started a watcher: ran %q detached %v", *ran, *detached)
		}
		if _, err := os.Stat(filepath.Join(r.d, "idle")); !os.IsNotExist(err) {
			t.Fatalf("the pause mark stayed: %v", err)
		}
	})
	t.Run("unpaused", func(t *testing.T) {
		r, ran, detached := upRig(t)
		unpause(t, r)
		code, out, errOut := runTestCLI(t, r.dir, append([]string{"up", "--no-watch"}, upOwner...)...)
		if code != 0 || !strings.HasPrefix(out, "session #1: owned\n") {
			t.Fatalf("up: exit %d (out %q err %q)", code, out, errOut)
		}
		if len(*ran) != 0 || len(*detached) != 0 {
			t.Fatalf("--no-watch started a watcher: ran %q detached %v", *ran, *detached)
		}
	})
	t.Run("with --stream", func(t *testing.T) {
		r, ran, _ := upRig(t)
		code, _, errOut := runTestCLI(t, r.dir, append([]string{"up", "--no-watch", "--stream"}, upOwner...)...)
		if code != 2 || !strings.Contains(errOut, "usage: walkie up") || len(*ran) != 0 {
			t.Fatalf("up: exit %d err %q ran %q, want the usage", code, errOut, *ran)
		}
	})
}

// A new harness session gets a number and its watcher in one call. Session 1 still has a live
// owner, so without --new the start would list it instead.
func TestUpStartsANewSessionAndItsWatcher(t *testing.T) {
	r, ran, _ := upRig(t)
	code, out, errOut := runTestCLI(t, r.dir, "up", "--harness", "Claude Code", "--harness-id", "fresh-conversation", "--new")
	if code != 0 || !strings.HasPrefix(out, "session #2: started\n") {
		t.Fatalf("up: exit %d (out %q err %q), want session 2 started", code, out, errOut)
	}
	if len(*ran) < 3 || (*ran)[1] != "watch" || (*ran)[2] != "2" {
		t.Fatalf("ran %q, want watch 2", *ran)
	}
}

// Codex and OpenCode are woken by a detached watcher, so up starts one and returns. A stream
// is for Claude Code only.
func TestUpDetachesTheWatcherOfACodexSession(t *testing.T) {
	r, ran, detached := upRig(t)
	unpause(t, r)
	statedir.WriteFile(filepath.Join(r.d, "harness"), "Codex\n")
	statedir.WriteFile(filepath.Join(r.d, "harness-id"), "thread-9\n")
	t.Setenv("CODEX_THREAD_ID", "thread-9")
	code, out, errOut := runTestCLI(t, r.dir, "up", "--harness", "Codex", "--harness-id", "thread-9")
	if code != 0 || !strings.HasPrefix(out, "session #1: watching\n") {
		t.Fatalf("up: exit %d (out %q err %q)", code, out, errOut)
	}
	if !slices.Equal(*detached, []int{1}) || len(*ran) != 0 {
		t.Fatalf("detached %v ran %q, want one detached watcher for session 1", *detached, *ran)
	}
	code, _, errOut = runTestCLI(t, r.dir, "up", "--stream", "--harness", "Codex", "--harness-id", "thread-9")
	if code != 2 || !strings.Contains(errOut, "--stream") {
		t.Fatalf("up --stream on Codex: exit %d err %q, want a refusal", code, errOut)
	}
	// A paused Codex session refuses the stream too, before it claims a resume.
	statedir.WriteFile(filepath.Join(r.d, "stop"), "")
	code, out, errOut = runTestCLI(t, r.dir, "up", "--stream", "--harness", "Codex", "--harness-id", "thread-9")
	if code != 2 || strings.Contains(out, "resumed") || !strings.Contains(errOut, "--stream") {
		t.Fatalf("paused up --stream on Codex: exit %d out %q err %q, want a refusal and no resumed line", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(r.d, "stop")); err != nil {
		t.Fatalf("a refused stream cleared the pause: %v", err)
	}
}

// A start that needs the user ends up with that question, starts no watcher, and names
// walkie up with the flag to add.
func TestUpPassesStartQuestionsThroughWithUpWording(t *testing.T) {
	t.Run("reuse offer", func(t *testing.T) {
		r := newTakeoverRig(t)
		// Two stopped sessions make a list; one alone would be taken back without a question.
		r.addStoppedSession(t)
		// The hint is copied as it stands, so it carries the model: the one this command
		// was given, or a placeholder the agent fills in.
		for _, tc := range []struct {
			name  string
			verb  string
			model []string
			want  string
		}{
			{"no model given", "up", nil, `New session: walkie up --harness Codex --harness-id thread-2 --model "<model> · <thinking level>" --new`},
			{"a model given", "up", []string{"--model", "gpt-5.5 · high"}, `New session: walkie up --harness Codex --harness-id thread-2 --model "gpt-5.5 · high" --new`},
			// resume prints the same list when it has no session of its own to wake.
			{"a model given to resume", "resume", []string{"--model", "gpt-5.5 · high"}, `New session: walkie start --harness Codex --harness-id thread-2 --model "gpt-5.5 · high" --new`},
		} {
			args := append([]string{tc.verb, "--harness", "Codex", "--harness-id", "thread-2"}, tc.model...)
			code, out, errOut := runTestCLI(t, r.dir, args...)
			if code != 3 || !strings.HasPrefix(out, "REUSE AVAILABLE\n") {
				t.Fatalf("%s: exit %d (out %q err %q), want the reuse offer", tc.name, code, out, errOut)
			}
			if !strings.Contains(out, tc.want+"\n") ||
				!strings.Contains(out, "Reuse one: walkie resume <n> --offer <offer>\n") {
				t.Fatalf("%s: offer lines %q, want %q and the resume line", tc.name, out, tc.want)
			}
		}
		if r.started != 0 {
			t.Fatalf("a question started %d watchers", r.started)
		}
	})
	// A workspace with no dispatcher asks nothing now: up makes its own session the dispatcher
	// and goes on to watch it. The watcher exec is stubbed, so this test process is not replaced.
	t.Run("no dispatcher binds the caller", func(t *testing.T) {
		r := newCoordRig(t, false)
		var ran []string
		old := lifecycle.ResumeExec
		lifecycle.ResumeExec = func(argv []string) error { ran = argv; return nil }
		t.Cleanup(func() { lifecycle.ResumeExec = old })
		code, out, errOut := runTestCLI(t, r.dir, "up")
		if code != 0 || out != "session #1: started\n" || !strings.Contains(errOut, "session #1 is the dispatcher of workspace") {
			t.Fatalf("up: exit %d (out %q err %q), want session 1 started as the dispatcher", code, out, errOut)
		}
		if len(ran) != 3 || ran[1] != "watch" || ran[2] != "1" {
			t.Fatalf("up ran %q, want <walkie> watch 1", ran)
		}
	})
}
