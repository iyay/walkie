// Package clienv holds the value every walkie command runs with, its small shared methods,
// and the code that reads or writes the state of a session or of the state folder.
package clienv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"walkie/internal/daemonapi"
	"walkie/internal/platform"
	"walkie/internal/wire"
)

// Env is what one command runs with: the state folder, its input and output, and three flags.
type Env struct {
	Dir string
	In  io.Reader
	Out io.Writer
	Err io.Writer
	// OnBehalf is a resume that runs for a session's harness from some other process, like
	// resume all inside another agent. That process is not the session's owner, so its own
	// process, pane and PATH are never written onto the session.
	OnBehalf bool
	// ViaUp is a start that walkie up runs. The questions it prints then name walkie up, so the
	// answer comes back through up and its watcher still starts.
	ViaUp bool
	// KeepChat is a close that leaves its group but keeps the chat, so a last line written there
	// stays readable. Only the daemon's exit word sets it.
	KeepChat bool
	// HookWait is how long a board hook waits for the daemon. Zero means the hook's own
	// limit; a test sets a short one so a daemon that hangs does not hold it for seconds.
	HookWait time.Duration
}

// SessionsDir is where one folder per session number lives.
func (c *Env) SessionsDir() string { return filepath.Join(c.Dir, "sessions") }

// SessionDir is one session's folder.
func (c *Env) SessionDir(n int) string {
	return filepath.Join(c.SessionsDir(), strconv.Itoa(n))
}

// SessionExists says whether the state folder holds this session.
func (c *Env) SessionExists(n int) bool {
	st, err := os.Stat(c.SessionDir(n))
	return err == nil && st.IsDir()
}

// askTimeout is how long the CLI waits for the daemon's answer. A file is read and uploaded
// before it is sent, which takes up to daemonapi.UploadTimeout, and the send after it takes up to
// daemonapi.RequestTimeout, so the CLI waits for both.
func askTimeout(cmd string) time.Duration {
	if cmd == "senddoc" || cmd == "sendimage" {
		return daemonapi.UploadTimeout + daemonapi.RequestTimeout
	}
	return 60 * time.Second
}

// Ask sends one request to the daemon on this state folder's socket.
func (c *Env) Ask(r wire.Request) (daemonapi.Response, error) {
	conn, err := net.DialTimeout("unix", c.Socket(), 2*time.Second)
	if err != nil {
		return daemonapi.Response{}, daemonapi.ErrNoDaemon
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(askTimeout(r.Cmd)))
	if err := json.NewEncoder(conn).Encode(r); err != nil {
		return daemonapi.Response{}, daemonapi.ErrNoDaemon
	}
	var resp daemonapi.Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return daemonapi.Response{}, fmt.Errorf("no answer from the walkie daemon")
	}
	return resp, nil
}

// AskText sends one request and gives its answer with the reason as text when it failed.
func (c *Env) AskText(r wire.Request) (daemonapi.Response, string) {
	resp, err := c.Ask(r)
	if errors.Is(err, daemonapi.ErrNoDaemon) {
		return daemonapi.Response{}, "walkie daemon is not running"
	}
	if err != nil {
		// The request reached the daemon and no answer came, so it may have acted on it.
		return daemonapi.Response{}, daemonapi.NoAnswer
	}
	return resp, resp.Error
}

// Socket is where this state folder's daemon listens.
func (c *Env) Socket() string { return filepath.Join(c.Dir, "meow.sock") }

// Ensure starts the daemon when it is not running, so a command always has one to talk to.
func (c *Env) Ensure(ctx context.Context) error { return platform.NewLifecycle(c.Dir).Ensure(ctx) }
