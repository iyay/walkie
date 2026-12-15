package cmdline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/resumeall"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
)

func init() { resumeall.NewRecoverAll = RealRecoverAll }

// RealRecoverAll is a run with the real checks.
func RealRecoverAll(c *clienv.Env) *resumeall.RecoverAll {
	return &resumeall.RecoverAll{
		C:          c,
		Caller:     func(ctx context.Context) (terminals.Backend, error) { return callerTerminal(ctx, c.Dir) },
		Owner:      harnessrt.RecoveryOwner(c),
		Watched:    func(n int) bool { return clienv.Watched(c, n) },
		ResumeLive: func(ctx context.Context, n int) error { return resumeLiveWatcher(ctx, c, n) },
		Restore: func(ctx context.Context, backend terminals.Backend, claimed resumeall.RecoveryResult, release func()) (resumeall.RecoveryResult, string) {
			return NewSessionRecovery(c.Dir, backend).RecoverSession(ctx, claimed, release)
		},
	}
}

// resumeLiveWatcher brings back the watcher of a session whose harness runs. Codex and OpenCode
// come back through their detached watcher, as their own resume does. The others own their
// watcher, so the daemon types the resume into their pane, the path a resume from someone else
// already takes.
func resumeLiveWatcher(ctx context.Context, c *clienv.Env, n int) error {
	d := c.SessionDir(n)
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	if harness == "Codex" || harness == "OpenCode" {
		return ResumeAs(c.Dir)(ctx, n, harness, strings.TrimSpace(statedir.SessionFile(d, "harness-id")))
	}
	resp, why := c.AskText(wire.Request{Cmd: "deliverresume", To: strconv.Itoa(n)})
	if why != "" {
		return errors.New(why)
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	return nil
}

// callerTerminal is the backend of the terminal resume all runs in. Walkie checks it can reach
// it before anything launches, and never falls back to a workspace's older backend.
func callerTerminal(ctx context.Context, state string) (terminals.Backend, error) {
	var name string
	switch {
	case strings.TrimSpace(os.Getenv("REX_SERVER")) != "" && terminals.RexSession() != "":
		name = "rex"
	case os.Getenv("TMUX") != "":
		name = "tmux"
	case os.Getenv("HERDR_ENV") != "":
		name = "herdr"
	case os.Getenv("TERM_PROGRAM") == "Apple_Terminal":
		name = "terminal"
	default:
		return nil, errors.New("walkie does not know this terminal, so it cannot open dead sessions here; run walkie resume all inside Rex, tmux, Herdr or Terminal")
	}
	if name == "rex" {
		server, err := terminals.RexServerFromEnv()
		if err != nil {
			return nil, err
		}
		if _, err := terminals.RealTermRun(ctx, []string{server.Program, "--autostart=false", "-S", server.Socket, "ls"}, ""); err != nil {
			return nil, fmt.Errorf("cannot reach Rex: %v", err)
		}
		if err := terminals.SaveRexServer(state, server); err != nil {
			return nil, err
		}
	}
	return terminals.BackendFor(name, terminals.RealTermRun)
}
