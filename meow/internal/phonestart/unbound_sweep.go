package phonestart

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"walkie/internal/chatgroups"
	"walkie/internal/launcher"
	"walkie/internal/platform"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// UnboundScreen reads a launch terminal's screen. Tests replace it, since a real read needs a
// live terminal.
var UnboundScreen = func(ctx context.Context, pane terminals.PaneRecord) (string, error) {
	return terminals.PaneCapture(ctx, terminals.RealTermRun, pane)
}

// HarnessInstalled says whether a harness program is found on the login PATH walkie launches
// with, or on the daemon's own PATH when none was saved. Tests replace it.
var HarnessInstalled = func(loginPath, program string) bool {
	if strings.ContainsRune(program, os.PathSeparator) {
		info, err := os.Stat(program)
		return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
	}
	for _, dir := range filepath.SplitList(loginPath) {
		if dir == "" {
			continue
		}
		if info, err := os.Stat(filepath.Join(dir, program)); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return true
		}
	}
	if loginPath == "" {
		_, err := platform.LookProgram(program)
		return err == nil
	}
	return false
}

// InstalledHarnesses are the harnesses whose program is there. HarnessChoices lists every
// built-in one, so offering those would ask for a harness this machine cannot run.
func InstalledHarnesses(dir string) ([]string, error) {
	cfg, err := launcher.LaunchCommands(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for name, argv := range cfg.Commands {
		if len(argv) > 0 && HarnessInstalled(cfg.LoginPath, argv[0]) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, nil
}

// UnboundFacts gathers what the notice says about one launch: its harness, its terminal and,
// when walkie can read it, its screen.
func UnboundFacts(ctx context.Context, dir string, p chatgroups.PendingGroup) terminals.UnboundFacts {
	f := terminals.UnboundFacts{Harness: "new", Terminal: "launch", Gone: true}
	w, err := workspaces.LoadIn(dir, p.Workspace)
	if err != nil {
		return f
	}
	if harnesses, err := InstalledHarnesses(dir); err == nil {
		f.OneHarness = len(harnesses) <= 1
		f.Choices = UnboundChoices(dir, w, harnesses, "Pick another harness to start here instead.")
	}
	i := w.WorkerIndex(p.Launch)
	if i < 0 {
		return f
	}
	e := w.Workers[i]
	f.Harness = e.Harness
	_, place, err := terminals.WorkerTerminal(dir, w, e)
	if err != nil {
		return f
	}
	f.Terminal = place.Backend
	if f.Gone = !wsops.LaunchMayLive(dir, p); f.Gone {
		return f
	}
	pane := terminals.PaneRecord{Backend: place.Backend, Pane: e.Terminal, Session: place.Container, Socket: place.Socket, Program: place.Program}
	if !terminals.PaneReadable(pane) {
		return f
	}
	if screen, err := UnboundScreen(ctx, pane); err == nil {
		f.Screen, f.Readable = screen, true
	}
	return f
}
