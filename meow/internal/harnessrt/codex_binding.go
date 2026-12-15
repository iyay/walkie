package harnessrt

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
)

// A Codex thread is alive while its writer holds <home>/thread-writer-locks/<thread>.lock.
// `codex queue` to a dead thread still exits 0, so delivery checks this lock too.
// A retained lock does not prove which thread the CLI selected after /new; native /status
// proves that during a reset. The home is bound at start, because another shell
// may run with another CODEX_HOME.

// CodexBinding is a Codex session's thread and the home that thread lives in.
type CodexBinding struct {
	Thread string
	Home   string
}

// CodexBindingFor reads the thread and home a session was bound to. A session with no home on
// record has no binding: borrowing this shell's home could point at another account's threads.
func CodexBindingFor(c *clienv.Env, n int) (CodexBinding, bool) {
	d := c.SessionDir(n)
	if strings.TrimSpace(statedir.SessionFile(d, "harness")) != "Codex" {
		return CodexBinding{}, false
	}
	b := CodexBinding{Thread: strings.TrimSpace(statedir.SessionFile(d, "harness-id")), Home: strings.TrimSpace(statedir.SessionFile(d, "codex-home"))}
	if CheckThreadID(b.Thread) != nil || !filepath.IsAbs(b.Home) {
		return CodexBinding{}, false
	}
	return b, true
}

// BackfillCodexHome fills in the home of an older Codex session, but only from that session's
// own thread: the shell must name the same thread the session was started for.
func BackfillCodexHome(c *clienv.Env, n int) {
	d := c.SessionDir(n)
	if strings.TrimSpace(statedir.SessionFile(d, "harness")) != "Codex" {
		return
	}
	thread := strings.TrimSpace(statedir.SessionFile(d, "harness-id"))
	// Either id this shell has for its thread counts: start may have been given either one.
	if thread == "" || (thread != os.Getenv("CODEX_THREAD_ID") && thread != os.Getenv("CODEX_SESSION_ID")) {
		return
	}
	BindCodexHome(d)
}

// codexCaller is this shell's own Codex thread in this shell's Codex home, the owner a
// takeover records for a Codex session.
func codexCaller(thread string) (SessionOwner, bool) {
	home, err := CodexHomeFromEnv()
	if CheckThreadID(thread) != nil || err != nil {
		return SessionOwner{}, false
	}
	return SessionOwner{ID: thread, Evidence: home}, true
}

// codexOwnerState reads the thread and home Codex session n names and says why the session may
// not move: that thread is alive, or nobody can tell. An empty reason means it has stopped.
func codexOwnerState(c *clienv.Env, n int) (SessionOwner, string) {
	b, ok := CodexBindingFor(c, n)
	from := SessionOwner{ID: b.Thread, Evidence: b.Home}
	if !ok {
		return from, "cannot tell whether its Codex thread stopped: it has no thread and home on record"
	}
	alive, err := ThreadWriterAlive(b.Home, b.Thread)
	if err != nil {
		return from, fmt.Sprintf("cannot tell whether its Codex thread %s stopped: %v", b.Thread, err)
	}
	if alive {
		return from, fmt.Sprintf("its Codex thread %s is still alive; resume it from that thread", b.Thread)
	}
	return from, ""
}
