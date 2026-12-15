package clienv

import (
	"fmt"
	"slices"
	"strings"

	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// CallerScope is the workspaces a dispatcher or worker shell may act on. A dispatcher asked to
// "exit all sessions" once closed other workspaces' sessions and dispatchers, so a shell that
// runs one of a workspace's agents only reaches that workspace. It guards against a mistaken
// order; an agent that clears its own environment can still get past it.
type CallerScope struct {
	Workspaces map[string]bool
	// Own are the sessions this shell's harness started; only "stop all" includes them.
	Own  map[int]bool
	Role string
}

func (s CallerScope) Scoped() bool { return len(s.Workspaces) > 0 }

// Refusal is the line for a named session this scope may not touch, or "" when it may.
func (s CallerScope) Refusal(c *Env, n int) string {
	if !s.Scoped() {
		return ""
	}
	ws := strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), workspaces.File))
	if s.Workspaces[ws] {
		return ""
	}
	return fmt.Sprintf("session #%d is in workspace %s, not %s; nothing done to it.", n, WorkspaceLabel(c, ws), s.Label(c))
}

// Label names the scope's workspaces for a refusal line.
func (s CallerScope) Label(c *Env) string {
	var names []string
	for id := range s.Workspaces {
		names = append(names, WorkspaceLabel(c, id))
	}
	slices.Sort(names)
	return strings.Join(names, " or ")
}

// WorkspaceLabel is a workspace's name, its id when the record is gone, or "no workspace".
func WorkspaceLabel(c *Env, id string) string {
	if id == "" {
		return "no workspace"
	}
	if w, err := workspaces.LoadIn(c.Dir, id); err == nil && w.Name != "" {
		return w.Name
	}
	return id
}
