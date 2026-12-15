package app

import (
	"context"
	"errors"
	"io"
	"os"
	"time"

	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/harnessrt"
	"walkie/internal/queue"
	"walkie/internal/terminals"
)

// acceptCodexRecovery authenticates the local caller before returning its active turn.
func (s *server) acceptCodexRecovery(n, caller int) daemonapi.Response {
	c := &cli{Env: clienv.Env{Dir: s.dir, Out: io.Discard, Err: os.Stderr}}
	if queue.SessionOfProcess(&c.Env, caller) != n {
		return daemonapi.Fail("Codex recovery must be requested by its owning process")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	unlock, err := harnessrt.CodexHandoffLock(c.SessionDir(n), true)
	if err != nil {
		return daemonapi.Fail(err.Error())
	}
	target, err := harnessrt.CodexStatusTargetFor(&c.Env, ctx, n, terminals.RealTermRun)
	if err != nil {
		unlock()
		return daemonapi.Fail(err.Error())
	}
	r, _, err := harnessrt.ResetRecord(target, true)
	unlock()
	if err != nil {
		return daemonapi.Fail(err.Error())
	}
	s.background(func() {
		err := harnessrt.ResetCodexAttempt(&c.Env, context.Background(), n, true, terminals.RealTermRun, func(ctx context.Context, n int) error { return codexResetWatcherReady(c, ctx, n) }, r.Attempt)
		if errors.Is(err, harnessrt.ErrCodexResetObsolete) {
			return
		}
		if err != nil {
			s.wakeReply(n, "Codex resume: "+brief.Line(err.Error()))
			return
		}
		s.q.WakeCodex(n)
		// Only a phone /new marks Started. Its chat still waits for the fresh start it asked for.
		if r.Started {
			s.wakeReply(n, "Fresh session, empty context."+s.newClearAndPin(n, c.SessionDir(n)))
			return
		}
		s.wakeReply(n, "Codex session verified; messages can resume.")
	})
	return daemonapi.Response{OK: true}
}
