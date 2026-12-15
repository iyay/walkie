package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/watching"
)

// holdThreadLock holds a thread's writer lock the way a live Codex does: an exclusive flock on
// its own open file. A second open of the same file is a separate lock, so a probe in this
// process sees it as taken.
func holdThreadLock(t *testing.T, home, thread string) func() {
	t.Helper()
	dir := filepath.Join(home, "thread-writer-locks")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, thread+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }
}

func TestCodexRuntimeWriterLiveness(t *testing.T) {
	home := t.TempDir()
	lock := filepath.Join(home, "thread-writer-locks", "t1.lock")

	// A missing lock means nobody writes the thread, and probing never creates it.
	if alive, err := harnessrt.ThreadWriterAlive(home, "t1"); alive || err != nil {
		t.Fatalf("missing lock: alive %v err %v", alive, err)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatalf("the probe created the lock: %v", err)
	}

	// A held lock is a live writer.
	release := holdThreadLock(t, home, "t1")
	if alive, err := harnessrt.ThreadWriterAlive(home, "t1"); !alive || err != nil {
		t.Fatalf("held lock: alive %v err %v", alive, err)
	}
	release()

	// A free lock is a stopped writer, and the probe does not keep it.
	if alive, err := harnessrt.ThreadWriterAlive(home, "t1"); alive || err != nil {
		t.Fatalf("free lock: alive %v err %v", alive, err)
	}
	release = holdThreadLock(t, home, "t1")
	release()

	// An unsafe lock path is no proof of life: it fails with a reason.
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "elsewhere"), lock); err != nil {
		t.Fatal(err)
	}
	if alive, err := harnessrt.ThreadWriterAlive(home, "t1"); alive || err == nil {
		t.Fatalf("symlinked lock: alive %v err %v, want an error", alive, err)
	}
	for _, bad := range []struct{ home, thread string }{{"relative/home", "t1"}, {home, "../t1"}, {home, ""}} {
		if alive, err := harnessrt.ThreadWriterAlive(bad.home, bad.thread); alive || err == nil {
			t.Fatalf("probe(%q, %q): alive %v err %v, want an error", bad.home, bad.thread, alive, err)
		}
	}
}

func TestCodexRuntimeStartBindsTheHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	dir := codexTestSession(t)
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "codex-home")); got != home {
		t.Fatalf("codex-home %q, want %q", got, home)
	}
	b, ok := harnessrt.CodexBindingFor(&clienv.Env{Dir: dir}, 1)
	if !ok || b.Thread != "thread-1" || b.Home != home {
		t.Fatalf("binding %+v %v", b, ok)
	}
	// Another home in this shell later never changes the snapshot.
	t.Setenv("CODEX_HOME", t.TempDir())
	harnessrt.BackfillCodexHome(&clienv.Env{Dir: dir}, 1)
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "codex-home")); got != home {
		t.Fatalf("codex-home changed to %q", got)
	}
}

func TestCodexRuntimeBackfillOnlyForTheOwningThread(t *testing.T) {
	home := t.TempDir()
	dir := codexTestSession(t)
	// An old session has no home on record.
	if err := os.Remove(filepath.Join(dir, "sessions", "1", "codex-home")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	c := &cli{Env: clienv.Env{Dir: dir}}

	// A shell of another thread must not lend its home.
	t.Setenv("CODEX_HOME", home)
	t.Setenv("CODEX_THREAD_ID", "thread-other")
	t.Setenv("CODEX_SESSION_ID", "")
	harnessrt.BackfillCodexHome(&c.Env, 1)
	if _, ok := harnessrt.CodexBindingFor(&c.Env, 1); ok {
		t.Fatal("another thread's home was borrowed")
	}

	// The owning thread's own shell may fill it in.
	t.Setenv("CODEX_THREAD_ID", "thread-1")
	harnessrt.BackfillCodexHome(&c.Env, 1)
	if b, ok := harnessrt.CodexBindingFor(&c.Env, 1); !ok || b.Home != home {
		t.Fatalf("binding %+v %v after the owner's backfill", b, ok)
	}
}

func TestCodexRuntimeAdapterUsesTheBoundHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	dir := codexTestSession(t)
	bin := t.TempDir()
	record := filepath.Join(bin, "home")
	script := "#!/bin/sh\nprintf %s \"$CODEX_HOME\" > '" + record + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// The watcher's own shell has another home; the queue call still uses the session's.
	t.Setenv("CODEX_HOME", t.TempDir())
	a := watching.AdapterFor(&clienv.Env{Dir: dir}, 1)
	if _, err := a.Admit(context.Background(), delivery.Routed{N: 1, Kind: "ORDER", ID: "item-9"}, delivery.Record{Session: 1, Source: "item-9", HarnessID: "thread-1", Text: "x"}); err != nil {
		t.Fatalf("admit: %v", err)
	}
	if data, _ := os.ReadFile(record); string(data) != home {
		t.Fatalf("codex ran with CODEX_HOME %q, want %q", data, home)
	}
}

func TestCodexRuntimeBackfillAcceptsTheThreadID(t *testing.T) {
	// SKILL.md binds the session with $CODEX_THREAD_ID; a shell that also sets
	// CODEX_SESSION_ID to something else is still that thread's own shell.
	home := t.TempDir()
	dir := codexTestSession(t)
	os.Remove(filepath.Join(dir, "sessions", "1", "codex-home"))
	t.Setenv("CODEX_HOME", home)
	t.Setenv("CODEX_THREAD_ID", "thread-1")
	t.Setenv("CODEX_SESSION_ID", "session-root")
	c := &cli{Env: clienv.Env{Dir: dir}}
	harnessrt.BackfillCodexHome(&c.Env, 1)
	if b, ok := harnessrt.CodexBindingFor(&c.Env, 1); !ok || b.Home != home {
		t.Fatalf("binding %+v %v, want the home filled in", b, ok)
	}
}

func TestCodexRuntimeTakeoverBinding(t *testing.T) {
	// A takeover replaces the thread and the home together. When a write fails, the old pair is
	// put back, and the error says which pair the session names now.
	oldHome, newHome := t.TempDir(), t.TempDir()
	from, to := harnessrt.SessionOwner{ID: "thread-1", Evidence: oldHome}, harnessrt.SessionOwner{ID: "thread-2", Evidence: newHome}
	setup := func(t *testing.T) *cli {
		t.Helper()
		t.Setenv("CODEX_HOME", oldHome)
		c := &cli{Env: clienv.Env{Dir: codexTestSession(t)}}
		old := ownership.WriteBinding
		t.Cleanup(func() { ownership.WriteBinding = old })
		return c
	}
	// failOn makes the given writes fail, counted from one, and lets every other write through.
	failOn := func(calls ...int) {
		n, real := 0, ownership.WriteBinding
		ownership.WriteBinding = func(path, data string) error {
			n++
			for _, c := range calls {
				if c == n {
					return errors.New("disk full")
				}
			}
			return real(path, data)
		}
	}
	check := func(t *testing.T, c *cli, want harnessrt.SessionOwner) {
		t.Helper()
		if b, ok := harnessrt.CodexBindingFor(&c.Env, 1); !ok || b.Thread != want.ID || b.Home != want.Evidence {
			t.Fatalf("binding %+v %v, want %+v", b, ok, want)
		}
	}

	c := setup(t)
	if err := harnessrt.RebindSession(&c.Env, 1, from, to); err != nil {
		t.Fatalf("rebind: %v", err)
	}
	check(t, c, to)

	c = setup(t)
	failOn(1)
	if err := harnessrt.RebindSession(&c.Env, 1, from, to); err == nil || !strings.Contains(err.Error(), "thread-1") {
		t.Fatalf("first write failed: %v, want an error naming the old thread", err)
	}
	check(t, c, from)

	c = setup(t)
	failOn(2)
	if err := harnessrt.RebindSession(&c.Env, 1, from, to); err == nil || !strings.Contains(err.Error(), "thread-1") {
		t.Fatalf("second write failed: %v, want an error naming the old thread", err)
	}
	check(t, c, from)

	// Even putting the home back failed: the session names a mix, and the error says so.
	c = setup(t)
	failOn(2, 3)
	err := harnessrt.RebindSession(&c.Env, 1, from, to)
	if err == nil || !strings.Contains(err.Error(), "thread-1") || !strings.Contains(err.Error(), newHome) {
		t.Fatalf("both writes failed: %v, want an error naming thread-1 in %s", err, newHome)
	}
	check(t, c, harnessrt.SessionOwner{ID: "thread-1", Evidence: newHome})
}
