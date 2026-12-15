package wsops

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// CreateWorkspaceIfNone saves a new record under the record lock, but only when none exists at
// that moment. Two first starts can both have read "no record"; the second then gets the record
// the first made, and never writes a blank one over it.
func CreateWorkspaceIfNone(state string, w workspaces.Workspace) (workspaces.Workspace, bool, error) {
	// The first record of a state folder has no folder for its lock file yet.
	if path, err := workspaces.PathIn(state, w.ID); err != nil {
		return workspaces.Workspace{}, false, err
	} else if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return workspaces.Workspace{}, false, err
	}
	unlock, err := workspaces.LockFile(state, w.ID, ".lock")
	if err != nil {
		return workspaces.Workspace{}, false, err
	}
	defer unlock()
	have, err := workspaces.LoadIn(state, w.ID)
	if err == nil {
		return have, false, nil
	}
	if !os.IsNotExist(err) {
		return workspaces.Workspace{}, false, err
	}
	if err := workspaces.SaveIn(state, w); err != nil {
		return workspaces.Workspace{}, false, err
	}
	return w, true, nil
}

func WorkspacePath(c *clienv.Env, id string) (string, error) { return workspaces.PathIn(c.Dir, id) }

func SaveWorkspace(c *clienv.Env, w workspaces.Workspace) error { return workspaces.SaveIn(c.Dir, w) }

func LoadWorkspace(c *clienv.Env, id string) (workspaces.Workspace, error) {
	return workspaces.LoadIn(c.Dir, id)
}

// BindWorkspace records the folder's workspace on a session and saves the record. A session
// that already holds a valid binding keeps it, so a changed working folder never moves it;
// a binding whose record is broken stops the bind instead of being replaced silently.
func BindWorkspace(c *clienv.Env, n int, dir string) (workspaces.Workspace, error) {
	if id := strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), workspaces.File)); id != "" {
		w, err := LoadWorkspace(c, id)
		if err != nil {
			return workspaces.Workspace{}, fmt.Errorf("session #%d keeps workspace %s, which is missing or broken: %w", n, id, err)
		}
		return w, nil
	}
	w, err := workspaces.For(dir)
	if err != nil {
		return workspaces.Workspace{}, err
	}
	if err := SaveWorkspace(c, w); err != nil {
		return workspaces.Workspace{}, err
	}
	if err := statedir.WriteFile(filepath.Join(c.SessionDir(n), workspaces.File), w.ID+"\n"); err != nil {
		return workspaces.Workspace{}, err
	}
	return w, nil
}

// BindWorkspaceID records a workspace the launch named, never one guessed from a folder.
func BindWorkspaceID(c *clienv.Env, n int, id string) (workspaces.Workspace, error) {
	w, err := workspaces.LoadIn(c.Dir, id)
	if err != nil {
		return workspaces.Workspace{}, fmt.Errorf("session #%d was launched for workspace %s, which is not on record: %w", n, id, err)
	}
	// Every launch, group-bound start and fresh start in a folder ends here, so one check covers all.
	if w.Removing {
		return workspaces.Workspace{}, workspaces.ErrRemoving(w.ID)
	}
	if err := statedir.WriteFile(filepath.Join(c.SessionDir(n), workspaces.File), w.ID+"\n"); err != nil {
		return workspaces.Workspace{}, err
	}
	return w, nil
}
