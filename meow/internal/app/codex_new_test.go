package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/queue"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/watching"
	"walkie/internal/wire"
)

func TestCodexNewRefusesUnprovedPaneWithoutFallback(t *testing.T) {
	nc, d := codexStatusFixture(t)
	os.Remove(filepath.Join(d, "pane"))
	nc.send("/new")
	if len(nc.typed) != 0 {
		t.Fatal("unproven pane was typed into")
	}
	replies := nc.replies()
	if len(replies) != 1 || !strings.Contains(replies[0], "owned Codex") {
		t.Fatalf("expected pane refusal: %v", replies)
	}
}

func TestCodexNewLifecyclePayloadCannotChooseDestination(t *testing.T) {
	nc, d := codexStatusFixture(t)
	tree := ownership.Tree
	ownership.Tree = func() platform.ProcessTree {
		return platform.ProcessTree{Look: func(pid int) (int, string, bool) {
			if pid == os.Getpid() {
				return 9800002, "walkie", true
			}
			return tree().Look(pid)
		}}
	}
	t.Cleanup(func() { ownership.Tree = tree })
	if n := queue.RebindNewConversationData(&newCLI(nc.dir).Env, []byte(`{"session_id":"019abcde-12a4-7b00-8c00-0000a00b0002"}`)); n != 0 {
		t.Fatal("Codex lifecycle payload rebound session")
	}
	if strings.TrimSpace(statedir.SessionFile(d, "harness-id")) != "old" {
		t.Fatal("payload changed Codex binding")
	}
}

func TestCodexNewKeepsGroupAndDeliversNextOrderToNewThread(t *testing.T) {
	nc, d := codexStatusFixture(t)
	statedir.WriteFile(filepath.Join(d, "harness-id"), statusThread+"\n")
	nc.screen = codexIdleScreen()
	next := "019abcde-12a4-7b00-8c00-0000a00b0002"
	resetTerminal(nc, statusThread, next, nil)
	oldReady := codexResetWatcherReady
	codexResetWatcherReady = func(c *cli, ctx context.Context, n int) error {
		if len(nc.replies()) != 0 {
			t.Fatal("confirmed before ready watcher")
		}
		return nil
	}
	t.Cleanup(func() { codexResetWatcherReady = oldReady })
	nc.send("/new")
	if replies := nc.replies(); len(replies) != 1 || !strings.Contains(replies[0], "Fresh session") {
		t.Fatalf("reset replies: %v", replies)
	}
	if strings.TrimSpace(statedir.SessionFile(d, "group")) != nc.group {
		t.Fatal("reset changed group")
	}
	home := strings.TrimSpace(statedir.SessionFile(d, "codex-home"))
	release := holdThreadLock(t, home, next)
	defer release()
	bin := t.TempDir()
	record := filepath.Join(bin, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + record + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	nc.send("next order")
	items, _ := nc.s.q.Take(nc.s.dir, 1, 42)
	if len(items) != 1 {
		t.Fatalf("next order queue: %v", items)
	}
	c := newCLI(nc.dir)
	a := watching.AdapterFor(&c.Env, 1)
	if _, err := a.Admit(context.Background(), items[0], delivery.Record{Session: 1, Source: items[0].ID, HarnessID: statusThread, Text: items[0].Text}); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(record)
	if err != nil || !strings.Contains(string(args), next) || strings.Contains(string(args), statusThread) {
		t.Fatalf("adapter destination: %q %v", args, err)
	}
}

func TestCodexNewStatusErrorNeverIssuesReset(t *testing.T) {
	nc, d := codexStatusFixture(t)
	statedir.WriteFile(filepath.Join(d, "harness-id"), statusThread+"\n")
	nc.screen = codexIdleScreen()
	nc.send("/new")
	if replies := nc.replies(); len(replies) != 1 || strings.Contains(replies[0], "Fresh session") {
		t.Fatalf("status error reply: %v", replies)
	}
	for _, argv := range nc.typed {
		if argv[len(argv)-1] == "/new" {
			t.Fatal("query failure sent /new")
		}
	}
	if !harnessrt.CodexResetPending(d) {
		t.Fatal("query failure discarded suspension")
	}
}

func codexOwnerContext(t *testing.T) {
	t.Helper()
	tree := ownership.Tree
	ownership.Tree = func() platform.ProcessTree {
		v := tree()
		look := v.Look
		v.Look = func(pid int) (int, string, bool) {
			if pid == os.Getpid() {
				return 9800002, "walkie", true
			}
			return look(pid)
		}
		return v
	}
	t.Cleanup(func() { ownership.Tree = tree })
}

func TestCodexNewResumeWaitsForIdleAndVerifiesManualReset(t *testing.T) {
	nc, d := codexStatusFixture(t)
	codexOwnerContext(t)
	statedir.WriteFile(filepath.Join(d, "harness-id"), statusThread+"\n")
	nc.screen = "Working (1s • esc to interrupt)\n" + codexIdleScreen()
	var job func()
	nc.s.background = func(f func()) { job = f }
	resp := nc.s.handle(wire.Request{Cmd: "codexreset", To: "1", CallerPID: os.Getpid()})
	if !resp.OK || job == nil {
		t.Fatalf("resume not accepted: %+v", resp)
	}
	if !harnessrt.CodexResetPending(d) {
		t.Fatal("resume returned before durable suspension")
	}
	if err := nc.s.q.Append(nc.s.dir, delivery.Routed{N: 1, ID: "during-resume", Kind: "ORDER", Text: "retained"}); err != nil {
		t.Fatal(err)
	}
	if items, _ := nc.s.q.Take(nc.s.dir, 1, 7); len(items) != 0 {
		t.Fatal("resume released old binding")
	}
	next := "019abcde-12a4-7b00-8c00-0000a00b0002"
	resetTerminal(nc, next, next, nil)
	transport := terminals.RealTermRun
	captures := 0
	terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
		if len(argv) > 2 && argv[2] == "capture-pane" {
			captures++
			if captures == 2 {
				nc.screen = codexIdleScreen()
			}
		}
		return transport(ctx, argv, dir)
	}
	old := codexResetWatcherReady
	codexResetWatcherReady = func(*cli, context.Context, int) error { return nil }
	t.Cleanup(func() { codexResetWatcherReady = old })
	job()
	if harnessrt.CodexResetPending(d) || strings.TrimSpace(statedir.SessionFile(d, "harness-id")) != next {
		t.Fatalf("resume did not verify new thread: %v", nc.wa.sent)
	}
	for _, line := range nc.wa.sent {
		if strings.HasPrefix(line, "clear ") {
			t.Fatal("manual reset recovery cleared chat")
		}
	}
	for _, argv := range nc.typed {
		if argv[len(argv)-1] == "/new" {
			t.Fatal("resume issued another reset")
		}
	}
}

func TestCodexNewResumeRefusesUnprovenCaller(t *testing.T) {
	for _, pid := range []int{0, 9800003, 9900009} {
		t.Run(strconv.Itoa(pid), func(t *testing.T) {
			nc, d := codexStatusFixture(t)
			called := false
			nc.s.background = func(func()) { called = true }
			resp := nc.s.handle(wire.Request{Cmd: "codexreset", To: "1", CallerPID: pid})
			if resp.OK || called || harnessrt.CodexResetPending(d) || len(nc.typed) != 0 {
				t.Fatalf("unproven caller changed session: %+v", resp)
			}
		})
	}
}

func TestCodexNewResumeCLIUsesAuthenticatedDaemonRecovery(t *testing.T) {
	nc, d := codexStatusFixture(t)
	codexOwnerContext(t)
	serveTest(t, nc.s, nc.dir)
	clearHarnessEnv(t)
	nc.screen = codexIdleScreen()
	var job func()
	nc.s.background = func(f func()) { job = f }
	code, out, errOut := runTestCLI(t, nc.dir, "resume", "1", "--harness", "Codex", "--harness-id", statusThread)
	if code != 0 || !strings.Contains(out, "recovery queued") || job == nil || !harnessrt.CodexResetPending(d) {
		t.Fatalf("resume wiring: %d %q %q", code, out, errOut)
	}
}

// codexAbove puts these commands between this test and session 1's codex, this test's own
// command first.
func codexAbove(t *testing.T, between ...string) {
	t.Helper()
	pids := []int{os.Getpid()}
	for i := 1; i < len(between); i++ {
		pids = append(pids, 9800100+i)
	}
	tree := ownership.Tree
	ownership.Tree = func() platform.ProcessTree {
		v := tree()
		look := v.Look
		v.Look = func(pid int) (int, string, bool) {
			for i, p := range pids {
				if p == pid {
					parent := 9800002
					if i+1 < len(pids) {
						parent = pids[i+1]
					}
					return parent, between[i], true
				}
			}
			return look(pid)
		}
		return v
	}
	t.Cleanup(func() { ownership.Tree = tree })
}

// The daemon keeps the parent of the command that started it, so session 1's own codex can sit
// above the daemon. Only a command that codex runs itself is in its process; the daemon and
// whatever the daemon runs never are.
func TestCodexNewSessionOfProcessEndsAtTheDaemon(t *testing.T) {
	for _, tc := range []struct {
		name    string
		between []string
		want    int
	}{
		{"the daemon's wake", []string{"/tmp/walkie.test", "/Users/u/.local/bin/walkie daemon /state", "/bin/zsh -c walkie up"}, 0},
		{"the daemon itself", []string{"/Users/u/.local/bin/walkie daemon /state", "/bin/zsh -c walkie up"}, 0},
		{"codex runs walkie itself", []string{"/tmp/walkie.test", "/bin/zsh -c walkie resume 1"}, 1},
		{"a watcher in between", []string{"/tmp/walkie.test", "/Users/u/.local/bin/walkie watch 1 --detach-child", "/bin/zsh -c walkie up"}, 1},
		{"the word daemon later on", []string{"/tmp/walkie.test", "/Users/u/.local/bin/walkie send 1 daemon", "/bin/zsh -c walkie send"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nc, _ := codexStatusFixture(t)
			codexAbove(t, tc.between...)
			if got := queue.SessionOfProcess(&clienv.Env{Dir: nc.dir}, os.Getpid()); got != tc.want {
				t.Fatalf("session %d, want %d", got, tc.want)
			}
		})
	}
}

// The resume the daemon's wake runs wakes the session even with the session's own codex above
// the daemon: it starts the watcher and asks for no same-tab reset.
func TestCodexNewDaemonWakeUnderItsCodexStartsTheWatcher(t *testing.T) {
	nc, d := codexStatusFixture(t)
	codexAbove(t, "/tmp/walkie.test", "/Users/u/.local/bin/walkie daemon /state", "/bin/zsh -c walkie up")
	serveTest(t, nc.s, nc.dir)
	clearHarnessEnv(t)
	nc.screen = codexIdleScreen()
	statedir.WriteFile(filepath.Join(d, "stop"), "")
	started := 0
	oldDetach := watching.DetachCmd
	watching.DetachCmd = func(string, int) *exec.Cmd { started++; return exec.Command("true") }
	t.Cleanup(func() { watching.DetachCmd = oldDetach })
	var job func()
	nc.s.background = func(f func()) { job = f }
	code, out, errOut := runTestCLI(t, nc.dir, "resume", "1", "--harness", "Codex", "--harness-id", statusThread)
	if code != 0 || strings.Contains(out, "recovery queued") || job != nil || harnessrt.CodexResetPending(d) || started != 1 {
		t.Fatalf("exit %d (%q %q), reset job %v, reset pending %v, watchers started %d; want a wake", code, out, errOut, job != nil, harnessrt.CodexResetPending(d), started)
	}
}

func TestCodexNewPendingResetCannotResumeFromAWhatsAppSpawn(t *testing.T) {
	nc, d := codexStatusFixture(t)
	nc.screen = codexIdleScreen()
	if err := harnessrt.ResetCodex(&clienv.Env{Dir: nc.dir}, context.Background(), 1, false, terminals.RealTermRun, func(context.Context, int) error { return nil }); err == nil {
		t.Fatal("missing status did not suspend")
	}
	clearHarnessEnv(t)
	code, _, errOut := runTestCLI(t, nc.dir, "resume", "1", "--harness", "Codex", "--harness-id", "old")
	if code == 0 || !strings.Contains(errOut, "reset is suspended") || !harnessrt.CodexResetPending(d) {
		t.Fatalf("unproven resume bypassed suspension: %d %q", code, errOut)
	}
}

func TestCodexNewDuplicateRecoveryCompletionIsQuiet(t *testing.T) {
	nc, d := codexStatusFixture(t)
	codexOwnerContext(t)
	statedir.WriteFile(filepath.Join(d, "harness-id"), statusThread+"\n")
	nc.screen = codexIdleScreen()
	var jobs []func()
	nc.s.background = func(f func()) { jobs = append(jobs, f) }
	for i := 0; i < 2; i++ {
		if resp := nc.s.handle(wire.Request{Cmd: "codexreset", To: "1", CallerPID: os.Getpid()}); !resp.OK {
			t.Fatal(resp.Error)
		}
	}
	next := "019abcde-12a4-7b00-8c00-0000a00b0002"
	resetTerminal(nc, next, next, nil)
	old := codexResetWatcherReady
	codexResetWatcherReady = func(*cli, context.Context, int) error { return nil }
	t.Cleanup(func() { codexResetWatcherReady = old })
	jobs[0]()
	count := len(nc.wa.sent)
	typed := len(nc.typed)
	jobs[1]()
	if len(nc.wa.sent) != count || len(nc.typed) != typed {
		t.Fatal("duplicate completion repeated actions or sent a false error")
	}
}

func TestCodexNewRecoveredPhoneResetRefreshesChatOnceAfterReady(t *testing.T) {
	nc, d := codexStatusFixture(t)
	codexOwnerContext(t)
	nc.pinIntro(t)
	statedir.WriteFile(filepath.Join(d, "harness-id"), statusThread+"\n")
	nc.screen = codexIdleScreen()
	next := "019abcde-12a4-7b00-8c00-0000a00b0002"
	resetTerminal(nc, statusThread, next, nil)
	old := codexResetWatcherReady
	codexResetWatcherReady = func(*cli, context.Context, int) error { return errors.New("watcher startup failed") }
	t.Cleanup(func() { codexResetWatcherReady = old })
	nc.send("/new")
	if !harnessrt.CodexResetPending(d) {
		t.Fatal("failed phone reset lost suspension")
	}
	for _, line := range nc.wa.sent {
		if strings.HasPrefix(line, "clear ") {
			t.Fatal("cleared before watcher ready")
		}
	}
	var jobs []func()
	nc.s.background = func(f func()) { jobs = append(jobs, f) }
	for i := 0; i < 2; i++ {
		if r := nc.s.handle(wire.Request{Cmd: "codexreset", To: "1", CallerPID: os.Getpid()}); !r.OK {
			t.Fatal(r.Error)
		}
	}
	nc.screen = codexIdleScreen()
	codexResetWatcherReady = func(*cli, context.Context, int) error {
		if !harnessrt.CodexResetPending(d) {
			t.Fatal("released before watcher ready")
		}
		for _, line := range nc.wa.sent {
			if strings.HasPrefix(line, "clear ") {
				t.Fatal("cleared before watcher ready")
			}
		}
		return nil
	}
	jobs[0]()
	got := nc.fromClear()
	if len(got) != 4 || got[0] != "clear "+nc.group || !strings.HasPrefix(got[1], "text "+nc.group+" ") || !strings.HasPrefix(got[2], "pin "+nc.group+" ") || !strings.Contains(got[3], "Fresh session, empty context.") {
		t.Fatalf("recovered phone reset did not refresh intro: %v", got)
	}
	count := len(nc.wa.sent)
	jobs[1]()
	if len(nc.wa.sent) != count {
		t.Fatal("duplicate recovery repeated chat refresh")
	}
}

func TestCodexNewFailureNamesResumeOnlyWhileSuspended(t *testing.T) {
	nc, d := codexStatusFixture(t)
	statedir.WriteFile(filepath.Join(d, "harness-id"), statusThread+"\n")
	nc.screen = codexIdleScreen()
	nc.send("/new")
	replies := nc.replies()
	if !harnessrt.CodexResetPending(d) || len(replies) != 1 || !strings.Contains(replies[0], "walkie resume 1") {
		t.Fatalf("suspended status failure did not name recovery: %v", replies)
	}
	// The pending refusal is long enough to hit the reply cut. The hint must come first to survive it.
	nc.send("/new")
	replies = nc.replies()
	if len(replies) != 2 || !strings.Contains(replies[1], "Codex reset is pending") || !strings.Contains(replies[1], "*walkie:* /new: Run walkie resume 1 in the Codex pane. ") {
		t.Fatalf("pending refusal lost the recovery command: %v", replies)
	}

	nc, d = codexStatusFixture(t)
	os.Remove(filepath.Join(d, "pane"))
	nc.send("/new")
	replies = nc.replies()
	if harnessrt.CodexResetPending(d) || len(replies) != 1 || strings.Contains(replies[0], "walkie resume") {
		t.Fatalf("refusal without suspension named recovery: %v", replies)
	}
}
