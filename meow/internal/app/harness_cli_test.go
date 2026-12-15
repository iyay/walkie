package app

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/outbound"
	"walkie/internal/watching"
)

// codexTestSession starts one session bound to a Codex thread and queues an order for it.
func codexTestSession(t *testing.T) string {
	t.Helper()
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	t.Setenv("CODEX_THREAD_ID", "thread-1")
	if code, out, errOut := runTestCLI(t, dir, "start", "work"); code != 0 {
		t.Fatalf("start: exit %d (%q %q)", code, out, errOut)
	}
	s.q.Append(s.dir, delivery.Routed{N: 1, Kind: "ORDER", ID: "item-9", Time: time.Now().Unix(), Text: "please review"})
	return dir
}

func TestCLIAdaptersCodexUsesItsQueueCommand(t *testing.T) {
	// A Codex session is handed over through its own queue command, with the exact thread and
	// text, and the call's evidence decides the admission.
	dir := codexTestSession(t)
	_ = dir
	var got []string
	a := harnessrt.CommandAdapter{Name: "Codex", Run: func(_ context.Context, args ...string) (string, error) {
		got = args
		return "", nil
	}}
	// The prompt says it came from WhatsApp and keeps the item's kind and id, the same line a
	// printed watcher shows, so Codex answers there and can tell an order from forwarded text.
	at := time.Date(2026, 10, 28, 22, 37, 0, 0, time.Local).Unix()
	for _, kind := range []string{"ORDER", "REFERENCE", "REACTION"} {
		state, err := a.Admit(context.Background(), delivery.Routed{N: 1, Kind: kind, ID: "item-9", Time: at}, delivery.Record{Session: 1, Source: "item-9", HarnessID: "thread-1", Text: "please review"})
		if err != nil || state != delivery.AdmissionConfirmed {
			t.Fatalf("%s: clean queue: state %q err %v", kind, state, err)
		}
		want := []string{"queue", "--thread", "thread-1", "--message=WhatsApp, walkie session #1:\n" + kind + " | item-9 | 22:37 | please review"}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("%s: ran %q, want %q", kind, got, want)
		}
	}
}

func TestCLIAdaptersCodexRefusalAndAmbiguity(t *testing.T) {
	dir := codexTestSession(t)
	// A refusal is text: the message never reached the harness, so it stays queued.
	refusing := harnessrt.CommandAdapter{Name: "Codex", Run: func(context.Context, ...string) (string, error) {
		return "Error: failed to queue session message: no rollout found for thread id\n", nil
	}}
	state, err := refusing.Admit(context.Background(), delivery.Routed{}, delivery.Record{HarnessID: "t", Text: "x"})
	if state != delivery.AdmissionQueued || err == nil || !strings.Contains(err.Error(), "no rollout found") {
		t.Fatalf("refusal: state %q err %v", state, err)
	}
	// A timeout or a lost answer may have landed, so it is uncertain, and never retried
	// automatically.
	unclear := harnessrt.CommandAdapter{Name: "Codex", Run: func(context.Context, ...string) (string, error) {
		return "", context.DeadlineExceeded
	}}
	state, err = unclear.Admit(context.Background(), delivery.Routed{}, delivery.Record{HarnessID: "t", Text: "x"})
	if state != delivery.AdmissionUncertain || err == nil {
		t.Fatalf("timeout: state %q err %v", state, err)
	}
	// A missing tool never started, so nothing landed: it stays queued for the next watch,
	// and the error names the harness so the user can act on it.
	missing := harnessrt.CommandAdapter{Name: "Codex", Run: func(context.Context, ...string) (string, error) {
		return "", fmt.Errorf("%w: %w", harnessrt.ErrNotStarted, &exec.Error{Name: "codex", Err: exec.ErrNotFound})
	}}
	state, err = missing.Admit(context.Background(), delivery.Routed{}, delivery.Record{HarnessID: "t", Text: "x"})
	if state != delivery.AdmissionQueued || err == nil || !strings.Contains(err.Error(), "Codex queue") {
		t.Fatalf("missing tool: state %q err %v", state, err)
	}

	// Through the watcher, a refusal leaves the reply queued and visible, never dropped.
	store := delivery.NewStore(dir)
	a := harnessrt.CommandAdapter{Name: "Codex", Run: func(context.Context, ...string) (string, error) {
		return "Error: failed to queue session message\n", nil
	}}
	confirmed, delivered, err := watchOnce(t, dir, 1, a)
	if err != nil || confirmed || delivered != 0 {
		t.Fatalf("watch with a refusal: confirmed %v delivered %d err %v", confirmed, delivered, err)
	}
	rec, err := store.Load(1, "item-9")
	if err != nil || rec.State != delivery.AdmissionQueued || !strings.Contains(strings.Join(rec.History, "\n"), "refused") {
		t.Fatalf("record %+v %v, want a queued refusal", rec, err)
	}
	if ids := queuedIDs(t, dir); len(ids) != 1 {
		t.Fatalf("queue holds %v, want the item kept", ids)
	}
}

func TestCLIAdaptersRealRunnerSplitsStartFromAfterStart(t *testing.T) {
	// Only an error from the start step leaves a reply queued. Anything after the start may
	// have landed, so it is uncertain. The kind of error never decides this.
	noRunBit := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(noRunBit, []byte("#!/bin/sh\nexit 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	missing := filepath.Join(t.TempDir(), "no-such-program")

	cases := []struct {
		name string
		ctx  context.Context
		// wait, when set, gives the case its own deadline, started as the case starts, so
		// earlier cases cannot use up its time.
		wait time.Duration
		argv []string
		want delivery.Admission
	}{
		{"prints args, no refusal", context.Background(), 0, []string{"/bin/echo"}, delivery.AdmissionConfirmed},
		{"context already cancelled", cancelled, 0, []string{"/bin/echo"}, delivery.AdmissionQueued},
		{"file without the run bit", context.Background(), 0, []string{noRunBit}, delivery.AdmissionQueued},
		{"program not found by path", context.Background(), 0, []string{missing}, delivery.AdmissionQueued},
		{"program not found on PATH", context.Background(), 0, []string{"walkie-no-such-codex"}, delivery.AdmissionQueued},
		{"starts then runs past its deadline", context.Background(), 150 * time.Millisecond, []string{"/bin/sh", "-c", "exec sleep 5"}, delivery.AdmissionUncertain},
		{"starts then exits non-zero", context.Background(), 0, []string{"/bin/sh", "-c", "exit 3"}, delivery.AdmissionUncertain},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			caseCtx := tc.ctx
			if tc.wait > 0 {
				var stop context.CancelFunc
				caseCtx, stop = context.WithTimeout(tc.ctx, tc.wait)
				defer stop()
			}
			a := harnessrt.CommandAdapter{Name: "Codex", Run: func(ctx context.Context, args ...string) (string, error) {
				// Real program in front; the adapter's own arguments follow it.
				if tc.argv[0] == "/bin/echo" {
					return harnessrt.RunHarnessCommand(ctx, append(append([]string{}, tc.argv...), args...)...)
				}
				return harnessrt.RunHarnessCommand(ctx, tc.argv...)
			}}
			state, err := a.Admit(caseCtx, delivery.Routed{}, delivery.Record{HarnessID: "t", Text: "x"})
			if state != tc.want {
				t.Fatalf("state %q (err %v), want %q", state, err, tc.want)
			}
			if tc.want != delivery.AdmissionConfirmed && (err == nil || !strings.Contains(err.Error(), "Codex queue")) {
				t.Fatalf("err %v, want it to name the harness", err)
			}
		})
	}
}

func TestCLIAdaptersPickByHarness(t *testing.T) {
	// Codex with a thread id gets its queue command; a Codex session with no id, and every
	// other harness, read the printed reply instead, so nothing lands in a wrong session.
	dir := codexTestSession(t)
	c := &cli{Env: clienv.Env{Dir: dir}}
	// A Codex session gets its queue command, behind the check that its thread is alive.
	if ra, ok := watching.AdapterFor(&c.Env, 1).(outbound.RerouteAdapter); !ok {
		t.Fatalf("a Codex session with a thread id got %T", watching.AdapterFor(&c.Env, 1))
	} else if _, ok := ra.Inner.(harnessrt.CommandAdapter); !ok {
		t.Fatalf("the reroute check wraps %T, want the queue command", ra.Inner)
	}
	if err := os.Remove(filepath.Join(dir, "sessions", "1", "harness-id")); err != nil {
		t.Fatal(err)
	}
	if _, ok := watching.AdapterFor(&c.Env, 1).(watching.StdoutAdapter); !ok {
		t.Fatalf("a Codex session with no thread id got %T, want the printed reply", watching.AdapterFor(&c.Env, 1))
	}
	// A Claude Code session never uses the Codex command.
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	if code, out, errOut := runTestCLI(t, dir, "start", "other"); code != 0 {
		t.Fatalf("start: exit %d (%q %q)", code, out, errOut)
	}
	if _, ok := watching.AdapterFor(&c.Env, 2).(watching.StdoutAdapter); !ok {
		t.Fatalf("a Claude Code session got %T, want the printed reply", watching.AdapterFor(&c.Env, 2))
	}
}

func TestCLIAdaptersCodexRunsTheCodexProgram(t *testing.T) {
	// The real command runner, not a fake: a fake that only sees the arguments cannot tell
	// "codex queue" from a bare "queue" program.
	dir := codexTestSession(t)
	bin := t.TempDir()
	record := filepath.Join(t.TempDir(), "args")
	script := "#!/bin/sh\nprintf '%s\\0' \"$@\" > '" + record + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	a := watching.AdapterFor(&clienv.Env{Dir: dir}, 1)
	text := "-1 two words\nnext line -x \"quoted\" 'single'"
	at := time.Date(2026, 10, 28, 9, 5, 0, 0, time.Local).Unix()
	state, err := a.Admit(context.Background(), delivery.Routed{N: 1, Kind: "ORDER", ID: "item-1", Time: at}, delivery.Record{Session: 1, Source: "item-1", HarnessID: "thread-1", Text: text})
	if err != nil || state != delivery.AdmissionConfirmed {
		t.Fatalf("codex queue: state %q err %v", state, err)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("codex never ran: %v", err)
	}
	got := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	// The line break in the text prints as \n, so the item stays one line.
	want := []string{"queue", "--thread", "thread-1", "--message=WhatsApp, walkie session #1:\nORDER | item-1 | 09:05 | " + harnesskit.OneLineText(text)}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("codex got %q, want %q", got, want)
	}
}

func TestCLIAdaptersOpenCodeFollowsTheBoundSession(t *testing.T) {
	// The adapter of an OpenCode session hands replies to the session it is bound to now, so a
	// reply recorded before a takeover reaches the new owner.
	dir := t.TempDir()
	d := filepath.Join(dir, "sessions", "1")
	os.MkdirAll(d, 0700)
	os.WriteFile(filepath.Join(d, "harness"), []byte("OpenCode\n"), 0600)
	os.WriteFile(filepath.Join(d, "harness-id"), []byte("ses_new\n"), 0600)
	a, ok := watching.AdapterFor(&clienv.Env{Dir: dir}, 1).(harnesskit.OpenCodeAdapter)
	if !ok || a.Session != "ses_new" {
		t.Fatalf("adapter %#v, want the OpenCode adapter bound to ses_new", a)
	}
}

// childHoldingStdout writes a script that prints "done", starts a sleeper that keeps stdout open,
// and exits clean. The sleeper is killed when the test ends so nothing is left running.
func childHoldingStdout(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	script := filepath.Join(dir, "helper.sh")
	body := "#!/bin/sh\necho done\nsleep 10 &\necho $! > " + pidFile + "\nexit 0\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		var pid int
		if _, err := fmt.Sscanf(string(raw), "%d", &pid); err == nil && pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return script
}

func TestRunCommandEnvWaitDelay(t *testing.T) {
	t.Run("a child that keeps stdout open does not hold the call past its timeout", func(t *testing.T) {
		script := childHoldingStdout(t)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		start := time.Now()
		out, err := harnessrt.RunCommandEnv(ctx, nil, script)
		if took := time.Since(start); took > 4*time.Second {
			t.Fatalf("call took %v, want under 4s", took)
		}
		if err != nil {
			t.Fatalf("err = %v, want nil: the helper exited clean", err)
		}
		if strings.TrimSpace(out) != "done" {
			t.Fatalf("out = %q, want done", out)
		}
	})
	t.Run("a helper with no child returns its output", func(t *testing.T) {
		out, err := harnessrt.RunCommandEnv(context.Background(), nil, "sh", "-c", "echo plain")
		if err != nil || strings.TrimSpace(out) != "plain" {
			t.Fatalf("out = %q, err = %v, want plain and nil", out, err)
		}
	})
}
