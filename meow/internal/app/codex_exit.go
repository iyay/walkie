package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/harnessrt"
	"walkie/internal/lifecycle"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/wsops"
)

type codexExitCoordinator struct {
	store    *codexExitStore
	run      terminals.TermRun
	now      func() time.Time
	wait     func(context.Context, time.Duration) error
	shutdown <-chan struct{}
	mu       sync.Mutex
	running  map[string]chan struct{}
}

func newCodexExitCoordinator(dir string, shutdown <-chan struct{}) *codexExitCoordinator {
	return &codexExitCoordinator{store: &codexExitStore{dir: dir}, run: terminals.RealTermRun, now: time.Now, shutdown: shutdown, running: make(map[string]chan struct{}), wait: func(ctx context.Context, d time.Duration) error {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}}
}

func (c *codexExitCoordinator) admit(ctx context.Context, r wire.Request) daemonapi.Response {
	n, err := strconv.Atoi(r.To)
	if err != nil || n < 1 || n > statedir.MaxSession {
		return daemonapi.Fail("Codex exit needs a session number")
	}
	target, err := codexExitTargetFor(ctx, c.store.dir, n, r.Parts["thread"], c.run)
	if err != nil {
		return daemonapi.Fail(err.Error())
	}
	program, pid, ok := lifecycle.HarnessAncestor(r.CallerPID, ownership.Tree())
	if !ok || program != "codex" || pid != target.Owner.Pid {
		return daemonapi.Fail("Codex exit caller does not own this CLI")
	}
	op, err := c.store.admit(target, c.now())
	if err != nil {
		return daemonapi.Fail("cannot retain Codex exit: " + err.Error())
	}
	resp := exitOperationResponse(op)
	resp.AfterAnswer = func() { c.start(op.ID) }
	return resp
}

func exitOperationResponse(op codexExitOperation) daemonapi.Response {
	return daemonapi.Response{OK: true, ID: op.ID, Status: op.Stage, Text: fmt.Sprintf("%s: %s\nresume with: %s", op.Stage, op.Result, op.Resume), Parts: map[string]string{"resume": op.Resume, "marker": harnessrt.CodexExitMarker(op.ID)}}
}

func (c *codexExitCoordinator) status(id string) daemonapi.Response {
	op, err := c.store.load(id)
	if err != nil {
		return daemonapi.Fail("cannot read Codex exit: " + err.Error())
	}
	c.mu.Lock()
	active := c.running[id] != nil
	c.mu.Unlock()
	if op.Stage != "pending" && harnessrt.ExitStageActive(op.Stage) && !active {
		op.Stage = "uncertain"
		op.Result = "operation interrupted; cleanup or CLI exit is unconfirmed"
	}
	return exitOperationResponse(op)
}

func (c *codexExitCoordinator) start(id string) <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if done := c.running[id]; done != nil {
		return done
	}
	done := make(chan struct{})
	c.running[id] = done
	go func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			select {
			case <-c.shutdown:
				cancel()
			case <-ctx.Done():
			}
		}()
		c.process(ctx, id)
		c.mu.Lock()
		delete(c.running, id)
		close(done)
		c.mu.Unlock()
	}()
	return done
}

func (c *codexExitCoordinator) move(id, from, to, result string) bool {
	if _, err := c.store.move(id, from, to, result); err != nil {
		log.Printf("walkie: Codex exit %s: cannot retain %s: %v", id, to, err)
		return false
	}
	return true
}

func (c *codexExitCoordinator) process(ctx context.Context, id string) {
	op, err := c.store.load(id)
	if err != nil {
		log.Printf("walkie: Codex exit %s: %v", id, err)
		return
	}
	if op.Stage != "pending" {
		return
	}
	var readiness error
	for {
		if ctx.Err() != nil {
			return
		}
		if !op.Target.MatchesSession(c.store.dir) {
			c.move(id, "pending", "failed", "session binding changed before cleanup")
			return
		}
		if err := op.Target.Owned(ctx, c.run); err != nil {
			c.move(id, "pending", "failed", err.Error())
			return
		}
		if !c.now().Before(op.Deadline) {
			c.move(id, "pending", "failed", fmt.Sprintf("idle proof timed out; session kept: %v", readiness))
			return
		}
		readiness = op.Target.Ready(ctx, c.run, id, "")
		if readiness == nil {
			break
		}
		if err := c.wait(ctx, 2*time.Second); err != nil {
			if ctx.Err() == nil {
				c.move(id, "pending", "failed", "idle wait stopped; session kept: "+err.Error())
			}
			return
		}
	}
	if !c.move(id, "pending", "closing", "") {
		return
	}
	if err := c.cleanup(ctx, op); err != nil {
		c.move(id, "closing", "failed", err.Error())
		return
	}
	if !c.move(id, "closing", "closed", "Walkie session closed; Codex CLI still running") {
		return
	}
	if !c.move(id, "closed", "quitting", "Walkie session closed; normal CLI exit unconfirmed") {
		return
	}
	if err := op.Target.Quit(ctx, c.run, id); err != nil {
		c.move(id, "quitting", "uncertain", "Walkie session closed; quit unconfirmed: "+err.Error())
		return
	}
	deadline := c.now().Add(10 * time.Second)
	for {
		alive, why := ownership.State(op.Target.Owner)
		if !alive && why == "" {
			c.move(id, "quitting", "completed", "Walkie session closed and Codex CLI exited normally")
			return
		}
		if !c.now().Before(deadline) {
			c.move(id, "quitting", "uncertain", "Walkie session closed; Codex CLI exit was not confirmed within 10 seconds")
			return
		}
		if err := c.wait(ctx, 2*time.Second); err != nil {
			c.move(id, "quitting", "uncertain", "Walkie session closed; exit confirmation interrupted")
			return
		}
	}
}

// Claim the old folder before cleanup so a reused number cannot redirect close.
func (c *codexExitCoordinator) cleanup(ctx context.Context, op codexExitOperation) error {
	target := op.Target
	if !target.MatchesSession(c.store.dir) {
		return errors.New("session binding changed before cleanup")
	}
	if err := target.Owned(ctx, c.run); err != nil {
		return err
	}
	cli := newCLI(c.store.dir)
	var output bytes.Buffer
	cli.Out = &output
	cli.Err = &output
	claimed := filepath.Join(c.store.dir, "codex-exits", "claimed-"+op.ID)
	if _, err := os.Lstat(claimed); !os.IsNotExist(err) {
		return errors.New("a prior cleanup claim needs inspection")
	}
	if err := os.Rename(cli.SessionDir(target.Session), claimed); err != nil {
		return err
	}
	if !target.MatchesFolder(claimed) {
		lifecycle.RestoreClaim(&cli.Env, target.Session, claimed)
		return errors.New("session changed while claiming cleanup; session kept")
	}
	if code := wsops.EndSessionAt(&cli.Env, ctx, target.Session, claimed, clienv.ParkGroup); code != 0 {
		lifecycle.RestoreClaim(&cli.Env, target.Session, claimed)
		return fmt.Errorf("Walkie cleanup incomplete; Codex kept running: %s", output.String())
	}
	return nil
}

func (c *codexExitCoordinator) recover() error {
	ops, err := c.store.all()
	if err != nil {
		return err
	}
	for _, op := range ops {
		c.mu.Lock()
		active := c.running[op.ID] != nil
		c.mu.Unlock()
		if active {
			continue
		}
		if op.Stage == "pending" {
			c.start(op.ID)
			continue
		}
		if !harnessrt.ExitStageActive(op.Stage) {
			continue
		}
		stage, result := "uncertain", "daemon restarted during cleanup or quit; inspect the retained operation before acting"
		if op.Stage == "quitting" {
			alive, why := ownership.State(op.Target.Owner)
			if !alive && why == "" {
				stage, result = "completed", "Walkie session closed and recorded Codex process is gone"
			}
		}
		if !c.move(op.ID, op.Stage, stage, result) {
			return errors.New("cannot retain recovered Codex exit result")
		}
	}
	return nil
}
