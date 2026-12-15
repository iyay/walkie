package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

func codexExitTargetFor(ctx context.Context, dir string, n int, thread string, run terminals.TermRun) (harnessrt.CodexExitTarget, error) {
	var target harnessrt.CodexExitTarget
	c := newCLI(dir)
	d := c.SessionDir(n)
	if _, native, err := harnessrt.SavedNativeApp(d); err != nil || native {
		return target, errors.New("automatic exit is limited to Codex CLI, not a saved app session")
	}
	binding, ok := harnessrt.CodexBindingFor(&c.Env, n)
	if !ok || binding.Thread != thread {
		return target, errors.New("cannot prove this Codex thread owns the Walkie session")
	}
	owner, ok := ownership.SessionHarnessPID(d)
	if !ok {
		return target, errors.New("Codex has no process identity")
	}
	_, command, ok := ownership.Tree().Look(owner.Pid)
	if !ok || !harnessrt.CodexCLICommand(command) {
		return target, errors.New("Codex uses a shared server or unsupported client; resume its CLI with --no-daemon before automatic exit")
	}
	pane, ok := terminals.PaneOwned(ctx, run, d)
	if !ok || !terminals.PaneReadable(pane) {
		return target, errors.New("cannot prove a readable Codex CLI terminal")
	}
	alive, err := harnessrt.ThreadWriterAlive(binding.Home, binding.Thread)
	if err != nil || !alive {
		return target, errors.New("cannot prove the bound Codex thread is active")
	}
	paths, err := filepath.Glob(filepath.Join(binding.Home, "sessions", "*", "*", "*", "rollout-*-"+thread+".jsonl"))
	if err != nil || len(paths) != 1 {
		return target, errors.New("cannot identify one bound Codex rollout")
	}
	turn, err := harnessrt.ReadCodexExitTurn(paths[0])
	if err != nil {
		return target, err
	}
	group := strings.TrimSpace(statedir.SessionFile(d, "group"))
	if group == "" {
		return target, errors.New("Codex session has no group")
	}
	bindingID, ok := clienv.FolderIdentity(d)
	if !ok {
		return target, errors.New("cannot prove session folder identity")
	}
	return harnessrt.CodexExitTarget{Binding: fmt.Sprintf("%d:%d", bindingID.Dev, bindingID.Ino), Session: n, Thread: binding.Thread, Home: binding.Home, Group: group, Owner: owner, Pane: pane, Rollout: paths[0], Turn: turn.ID}, nil
}
