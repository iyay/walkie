package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/queue"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/watching"
)

func TestCodexResetRetainsMessagesAcrossRestartAndDirectRetry(t *testing.T) {
	nc, _ := codexStatusFixture(t)
	nc.screen = codexIdleScreen()
	c := newCLI(nc.dir)
	// The status transport fails after the durable suspension was written.
	err := harnessrt.ResetCodex(&c.Env, context.Background(), 1, false, terminals.RealTermRun, func(context.Context, int) error { return nil })
	if err == nil {
		t.Fatal("reset with no fresh status succeeded")
	}
	if err := nc.s.q.Append(nc.s.dir, delivery.Routed{N: 1, ID: "waiting", Kind: "ORDER", Text: "retained"}); err != nil {
		t.Fatal(err)
	}
	nc.s.q = queue.NewQueues()
	if items, _ := nc.s.q.Take(nc.s.dir, 1, 1); len(items) != 0 {
		t.Fatalf("restart released messages: %v", items)
	}
	called := false
	a := resetTestAdapter{called: &called}
	_, count, err := watching.Deliver(&newCLI(nc.dir).Env, context.Background(), 1, []delivery.Routed{{N: 1, ID: "retry", Kind: "ORDER", Text: "retry"}}, a, true)
	if err == nil || count != 0 || called {
		t.Fatalf("direct retry bypassed reset: %d %v %v", count, err, called)
	}
}

type resetTestAdapter struct{ called *bool }

func (a resetTestAdapter) Admit(context.Context, delivery.Routed, delivery.Record) (delivery.Admission, error) {
	*a.called = true
	return delivery.AdmissionConfirmed, nil
}

func resetTerminal(nc *newCatch, before, after string, onNew func()) {
	original := terminals.RealTermRun
	command := ""
	terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
		out, err := original(ctx, argv, dir)
		last := argv[len(argv)-1]
		if last == "/status" || last == "/new" {
			command = last
		}
		if last == "Enter" && err == nil {
			if command == "/new" {
				before = after
				nc.screen = codexIdleScreen()
				if onNew != nil {
					onNew()
				}
			} else if command == "/status" {
				nc.screen = nativeCodexStatus(before)
			}
		}
		return out, err
	}
}

func TestCodexResetCompletesOnlyAfterReadyWatcher(t *testing.T) {
	nc, d := codexStatusFixture(t)
	statedir.WriteFile(filepath.Join(d, "harness-id"), statusThread+"\n")
	nc.screen = codexIdleScreen()
	next := "019abcde-12a4-7b00-8c00-0000a00b0002"
	resetTerminal(nc, statusThread, next, func() {
		if err := nc.s.q.Append(nc.s.dir, delivery.Routed{N: 1, ID: "during", Kind: "ORDER", Text: "during reset"}); err != nil {
			t.Fatal(err)
		}
	})
	c := newCLI(nc.dir)
	beforeOwner := statedir.SessionFile(d, "harness-pid")
	err := harnessrt.ResetCodex(&c.Env, context.Background(), 1, false, terminals.RealTermRun, func(context.Context, int) error {
		if !harnessrt.CodexResetPending(d) {
			t.Fatal("released before watcher was ready")
		}
		if got := strings.TrimSpace(statedir.SessionFile(d, "harness-id")); got != next {
			t.Fatalf("watcher started on %s", got)
		}
		if items, _ := nc.s.q.Take(nc.s.dir, 1, 7); len(items) != 0 {
			t.Fatal("queue released before ready")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if harnessrt.CodexResetPending(d) {
		t.Fatal("ready reset stays suspended")
	}
	if statedir.SessionFile(d, "harness-pid") != beforeOwner {
		t.Fatal("daemon replaced Codex owner")
	}
	if items, _ := nc.s.q.Take(nc.s.dir, 1, 8); len(items) != 1 || items[0].ID != "during" {
		t.Fatalf("lost reset arrivals: %v", items)
	}
}

func TestCodexResetRetainsFailuresAndRecoversWithoutAnotherNew(t *testing.T) {
	for _, failure := range []string{"unchanged", "typing", "partial", "watcher", "binding"} {
		t.Run(failure, func(t *testing.T) {
			nc, d := codexStatusFixture(t)
			statedir.WriteFile(filepath.Join(d, "harness-id"), statusThread+"\n")
			nc.screen = codexIdleScreen()
			next := "019abcde-12a4-7b00-8c00-0000a00b0002"
			reported := next
			if failure == "unchanged" {
				reported = statusThread
			}
			resetTerminal(nc, statusThread, reported, nil)
			terminal := terminals.RealTermRun
			terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
				out, err := terminal(ctx, argv, dir)
				last := argv[len(argv)-1]
				if failure == "typing" && last == "/new" {
					return "", errors.New("type failed")
				}
				if failure == "partial" && len(nc.typed) >= 4 && last == "Enter" {
					return "", errors.New("enter outcome unknown")
				}
				return out, err
			}
			oldWrite := ownership.WriteBinding
			if failure == "binding" {
				ownership.WriteBinding = func(path, text string) error {
					if strings.HasSuffix(path, "harness-id") {
						return errors.New("disk full")
					}
					return oldWrite(path, text)
				}
			}
			t.Cleanup(func() { ownership.WriteBinding = oldWrite })
			ready := func(context.Context, int) error {
				if failure == "watcher" {
					return errors.New("watcher not ready")
				}
				return nil
			}
			if err := harnessrt.ResetCodex(&clienv.Env{Dir: nc.dir}, context.Background(), 1, false, terminals.RealTermRun, ready); err == nil {
				t.Fatal("failed reset succeeded")
			}
			if !harnessrt.CodexResetPending(d) {
				t.Fatal("failed reset released messages")
			}
			r, err := harnessrt.ReadCodexReset(d)
			if err != nil {
				t.Fatal(err)
			}
			if !r.Started {
				t.Fatal("reset intent not durable")
			}
			typed := len(nc.typed)
			ownership.WriteBinding = oldWrite
			// A later native status proves the selected new thread, even after a fresh CLI instance.
			terminals.RealTermRun = terminal
			nc.screen = codexIdleScreen()
			resetTerminal(nc, next, next, nil)
			if err := harnessrt.ResetCodex(&clienv.Env{Dir: nc.dir}, context.Background(), 1, true, terminals.RealTermRun, func(context.Context, int) error { return nil }); err != nil {
				t.Fatal(err)
			}
			for _, argv := range nc.typed[typed:] {
				if argv[len(argv)-1] == "/new" {
					t.Fatal("recovery issued a second reset")
				}
			}
			if harnessrt.CodexResetPending(d) || strings.TrimSpace(statedir.SessionFile(d, "harness-id")) != next {
				t.Fatal("recovery did not finish")
			}
		})
	}
}

func TestCodexResetRecoveryCannotReleaseUnchangedUncertainThread(t *testing.T) {
	nc, d := codexStatusFixture(t)
	statedir.WriteFile(filepath.Join(d, "harness-id"), statusThread+"\n")
	nc.screen = codexIdleScreen()
	resetTerminal(nc, statusThread, statusThread, nil)
	if err := harnessrt.ResetCodex(&clienv.Env{Dir: nc.dir}, context.Background(), 1, false, terminals.RealTermRun, func(context.Context, int) error { return nil }); err == nil {
		t.Fatal("unchanged reset succeeded")
	}
	nc.screen = codexIdleScreen()
	if err := harnessrt.ResetCodex(&clienv.Env{Dir: nc.dir}, context.Background(), 1, true, terminals.RealTermRun, func(context.Context, int) error { return nil }); err == nil {
		t.Fatal("recovery released uncertain old thread")
	}
	if !harnessrt.CodexResetPending(d) {
		t.Fatal("old destination released")
	}
}

// Two sessions with one id make every lookup by that id find nobody. A pane that reports a
// thread another session holds must not move this session onto it, on the plain path or on the
// recover path, and the messages keep waiting.
func TestCodexResetNeverTakesAThreadAnotherSessionHolds(t *testing.T) {
	nc, d := codexStatusFixture(t)
	statedir.WriteFile(filepath.Join(d, "harness-id"), statusThread+"\n")
	held := "019abcde-12a4-7b00-8c00-0000a00b0002"
	two := filepath.Join(nc.dir, "sessions", "2")
	if err := os.MkdirAll(two, 0700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(two, "harness-id"), held+"\n")
	ids := func() string {
		one, err1 := os.ReadFile(filepath.Join(d, "harness-id"))
		other, err2 := os.ReadFile(filepath.Join(two, "harness-id"))
		if err1 != nil || err2 != nil {
			t.Fatal(err1, err2)
		}
		return string(one) + "|" + string(other)
	}
	was := ids()
	nc.screen = codexIdleScreen()
	resetTerminal(nc, statusThread, held, nil)
	for _, recover := range []bool{false, true} {
		err := harnessrt.ResetCodex(&clienv.Env{Dir: nc.dir}, context.Background(), 1, recover, terminals.RealTermRun, func(context.Context, int) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "session #2 already holds this harness id") {
			t.Fatalf("recover %v: reset onto a held thread gave %v", recover, err)
		}
		if got := ids(); got != was {
			t.Fatalf("recover %v: ids became %q, want %q", recover, got, was)
		}
		if !harnessrt.CodexResetPending(d) {
			t.Fatalf("recover %v: a refused reset released the messages", recover)
		}
		nc.screen = codexIdleScreen()
	}
}

func TestCodexResetNeverTypesWithoutDurableState(t *testing.T) {
	nc, d := codexStatusFixture(t)
	nc.screen = codexIdleScreen()
	if err := os.Mkdir(harnessrt.ResetPath(d), 0700); err != nil {
		t.Fatal(err)
	}
	if err := harnessrt.ResetCodex(&clienv.Env{Dir: nc.dir}, context.Background(), 1, false, terminals.RealTermRun, func(context.Context, int) error { return nil }); err == nil {
		t.Fatal("reset with unreadable state succeeded")
	}
	if len(nc.typed) != 0 {
		t.Fatalf("typed without durable suspension: %v", nc.typed)
	}
	if !harnessrt.CodexResetPending(d) {
		t.Fatal("corrupt reset failed open")
	}
}

func TestCodexResetRejectsObsoleteAttemptAndChangedOwner(t *testing.T) {
	for _, change := range []string{"attempt", "owner"} {
		t.Run(change, func(t *testing.T) {
			nc, d := codexStatusFixture(t)
			statedir.WriteFile(filepath.Join(d, "harness-id"), statusThread+"\n")
			nc.screen = codexIdleScreen()
			next := "019abcde-12a4-7b00-8c00-0000a00b0002"
			resetTerminal(nc, statusThread, next, nil)
			err := harnessrt.ResetCodex(&clienv.Env{Dir: nc.dir}, context.Background(), 1, false, terminals.RealTermRun, func(context.Context, int) error {
				if change == "attempt" {
					r, err := harnessrt.ReadCodexReset(d)
					if err != nil {
						return err
					}
					r.Attempt = "later-attempt"
					return harnessrt.SaveCodexReset(r)
				}
				return statedir.WriteFile(filepath.Join(d, "codex-home"), t.TempDir()+"\n")
			})
			if err == nil || !harnessrt.CodexResetPending(d) {
				t.Fatalf("stale completion released messages: %v", err)
			}
		})
	}
}

func TestCodexResetSharedHandoffCannotRaceResetStart(t *testing.T) {
	nc, d := codexStatusFixture(t)
	unlock, err := harnessrt.CodexHandoffLock(d, false)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := harnessrt.ResetCodex(&clienv.Env{Dir: nc.dir}, context.Background(), 1, false, terminals.RealTermRun, func(context.Context, int) error { return nil }); !errors.Is(err, harnessrt.ErrCodexResetPending) {
		t.Fatalf("reset raced admission: %v", err)
	}
	if len(nc.typed) != 0 {
		t.Fatal("reset typed during admission")
	}
}
