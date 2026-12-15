package harnessrt

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"walkie/internal/harnesskit"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

func ExitStageActive(stage string) bool {
	return stage == "pending" || stage == "closing" || stage == "closed" || stage == "quitting"
}

var ErrCodexResetPending = errors.New("Codex reset is pending; messages stay queued until verified resume")

// The same lock closes the race between starting a reset and admitting an order.
func CodexHandoffLock(d string, exclusive bool) (func(), error) {
	f, err := os.OpenFile(filepath.Join(d, "takeover.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	mode := syscall.LOCK_SH
	if exclusive {
		mode = syscall.LOCK_EX
	}
	if err = syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, ErrCodexResetPending
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

// CheckThreadID refuses an id that cannot safely name a lock file.
func CheckThreadID(id string) error {
	if !harnesskit.CodexThreadID.MatchString(id) || strings.Contains(id, "..") {
		return fmt.Errorf("not a Codex thread id: %q", id)
	}
	return nil
}

// CodexHomeFromEnv is the Codex home this shell uses: CODEX_HOME, else ~/.codex.
func CodexHomeFromEnv() (string, error) {
	if home := os.Getenv("CODEX_HOME"); home != "" {
		if !filepath.IsAbs(home) {
			return "", fmt.Errorf("CODEX_HOME is not an absolute path: %q", home)
		}
		return filepath.Clean(home), nil
	}
	user, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(user) {
		return "", errors.New("cannot find the home folder for ~/.codex")
	}
	return filepath.Join(user, ".codex"), nil
}

// threadLockPath is the writer lock of one thread in one Codex home.
func threadLockPath(home, thread string) (string, error) {
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("the Codex home is not an absolute path: %q", home)
	}
	if err := CheckThreadID(thread); err != nil {
		return "", err
	}
	return filepath.Join(filepath.Clean(home), "thread-writer-locks", thread+".lock"), nil
}

// ThreadWriterAlive says whether a live Codex holds the thread's writer lock. A missing or
// free lock is a stopped thread. Any failure says not alive, with the reason, so nothing is
// ever handed to a thread nobody proved alive. The probe never creates the lock and lets go
// of it at once when it got it.
func ThreadWriterAlive(home, thread string) (bool, error) {
	path, err := threadLockPath(home, thread)
	if err != nil {
		return false, err
	}
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("cannot read the thread lock: %w", err)
	}
	if !st.Mode().IsRegular() {
		return false, fmt.Errorf("the thread lock %s is not a plain file", path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false, fmt.Errorf("cannot open the thread lock: %w", err)
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	switch {
	case err == nil:
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return false, nil
	case errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN):
		return true, nil
	default:
		return false, fmt.Errorf("cannot probe the thread lock: %w", err)
	}
}

// BindCodexHome records the home of a Codex session once. A later shell with another home,
// or a reused session number, never changes a home already on record.
func BindCodexHome(d string) {
	if _, err := os.Stat(filepath.Join(d, "codex-home")); err == nil {
		return
	}
	home, err := CodexHomeFromEnv()
	if err != nil {
		return
	}
	statedir.WriteFile(filepath.Join(d, "codex-home"), home+"\n")
}

// RunInCodexHome runs one command with CODEX_HOME set to home in the child only, so the
// command reaches the thread in the home it was bound to and this process keeps its own.
func RunInCodexHome(ctx context.Context, home string, args ...string) (string, error) {
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "CODEX_HOME=") {
			env = append(env, kv)
		}
	}
	return RunCommandEnv(ctx, append(env, "CODEX_HOME="+home), args...)
}

func CodexStatusIdle(vt string) bool {
	lines := terminals.ScreenTailLines(vt)
	prompt := -1
	for i, l := range lines {
		if strings.HasPrefix(l.Full, "›") {
			prompt = i
		}
	}
	if prompt < 0 || prompt+1 >= len(lines) || strings.TrimSpace(strings.TrimPrefix(lines[prompt].Text, "›")) != "" {
		return false
	}
	footer := strings.TrimSpace(lines[prompt+1].Full)
	if !strings.Contains(footer, " · ") || strings.HasPrefix(footer, "›") || strings.HasPrefix(footer, "$") {
		return false
	}
	for _, l := range lines[prompt+2:] {
		if !strings.HasPrefix(strings.TrimSpace(l.Full), "← for agents · ") {
			return false
		}
	}
	for _, l := range lines {
		v := strings.ToLower(l.Full)
		if strings.Contains(v, "esc to interrupt") || strings.Contains(v, "background terminal running") || strings.Contains(v, "enter select") || strings.Contains(v, "select model") {
			return false
		}
	}
	return true
}
