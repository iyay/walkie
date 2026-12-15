package harnessrt

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"walkie/internal/clienv"
)

// Each branch of RecoveryOwner gives one answer. A Codex session is asked through its thread
// lock; any other harness through its owner record.
func TestRecoveryOwnerAnswersEachCase(t *testing.T) {
	const thread = "thread-1"
	session := func(t *testing.T, files map[string]string) (*clienv.Env, string) {
		t.Helper()
		c := &clienv.Env{Dir: t.TempDir()}
		d := c.SessionDir(1)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return c, d
	}
	codex := func(home string) map[string]string {
		return map[string]string{"harness": "Codex\n", "harness-id": thread + "\n", "codex-home": home + "\n"}
	}
	lockDir := func(t *testing.T, home string) string {
		t.Helper()
		dir := filepath.Join(home, "thread-writer-locks")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(dir, thread+".lock")
	}

	t.Run("another harness asks its owner record", func(t *testing.T) {
		c, _ := session(t, map[string]string{"harness": "Claude Code\n"})
		if got, want := RecoveryOwner(c)(1), OwnerLiveness(c, 1); got != want {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
	t.Run("Codex with no binding is unknown", func(t *testing.T) {
		c, _ := session(t, map[string]string{"harness": "Codex\n"})
		if got := RecoveryOwner(c)(1); got != OwnerUnknown {
			t.Fatalf("got %v, want unknown", got)
		}
	})
	t.Run("Codex with no lock file is gone", func(t *testing.T) {
		c, _ := session(t, codex(t.TempDir()))
		if got := RecoveryOwner(c)(1); got != OwnerGone {
			t.Fatalf("got %v, want gone", got)
		}
	})
	t.Run("Codex with a lock that cannot be read is unknown", func(t *testing.T) {
		home := t.TempDir()
		if err := os.MkdirAll(lockDir(t, home), 0o700); err != nil {
			t.Fatal(err)
		}
		c, _ := session(t, codex(home))
		if got := RecoveryOwner(c)(1); got != OwnerUnknown {
			t.Fatalf("got %v, want unknown", got)
		}
	})
	t.Run("Codex with a held lock is alive", func(t *testing.T) {
		home := t.TempDir()
		path := lockDir(t, home)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			t.Fatal(err)
		}
		c, _ := session(t, codex(home))
		if got := RecoveryOwner(c)(1); got != OwnerAlive {
			t.Fatalf("got %v, want alive", got)
		}
	})
}
