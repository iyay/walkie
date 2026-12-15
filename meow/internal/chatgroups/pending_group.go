// Package chatgroups holds the free code about WhatsApp groups: the guard on how many groups
// walkie makes, a group that waits for its session, the Announcement of a workspace, the
// gone scan, and the words and pictures a group wears.
package chatgroups

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

// PhoneGroup is what the daemon needs from WhatsApp's "you joined a group" event.
type PhoneGroup struct {
	ID, Type, Parent, Topic string
	// Senders are the forms of who made the group: the LID, the phone number or both.
	Senders []string
	Default bool
}

// PendingGroup is one phone group waiting for its agent. Launch is the token of the launch that
// may bind it, so nothing else can take the group.
type PendingGroup struct {
	Group     string `json:"group"`
	Workspace string `json:"workspace"`
	Launch    string `json:"launch,omitempty"`
	// Dead marks a launch that may have started something. The group never launches again.
	Dead bool `json:"dead,omitempty"`
	// ClaimedAt is when the launch was claimed, so a launch that never binds can be told from
	// one still starting.
	ClaimedAt time.Time `json:"claimed_at,omitempty"`
	// Native is set once the claim went to a native app launch (native_claim.go).
	Native *harnessrt.NativeLaunch `json:"native,omitempty"`
	// Model and Effort are what the reply asked the agent to start with; empty leaves the
	// harness's own default.
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	// NotifiedAt is when the group was told its agent has not joined. It is saved before the
	// notice goes, so a restarted daemon never tells the group twice.
	NotifiedAt time.Time `json:"notified_at,omitempty"`
	// From is the chat where /start asked for this group. It hears the session name once
	// the agent binds. A group made on the phone has none.
	From string `json:"from,omitempty"`
}

// PendingGrace is how long a claimed launch may take to bind. It matches what a dispatcher's
// launch gets. After that the user can answer again, and the old token stops working.
const PendingGrace = 3 * time.Minute

func PendingGroupPath(dir, group string) (string, error) {
	if !whatsapp.GroupIDPattern.MatchString(group) {
		return "", fmt.Errorf("bad group id %q", group)
	}
	return filepath.Join(dir, "pending-groups", group+".json"), nil
}

func LoadPendingGroup(dir, group string) (PendingGroup, error) {
	path, err := PendingGroupPath(dir, group)
	if err != nil {
		return PendingGroup{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return PendingGroup{}, err
	}
	var p PendingGroup
	if err := json.Unmarshal(data, &p); err != nil {
		return PendingGroup{}, fmt.Errorf("pending group %s: %w", group, err)
	}
	return p, nil
}

// SavePendingGroup writes through a temp file, so a reader never sees half a record.
func SavePendingGroup(dir string, p PendingGroup) error {
	path, err := PendingGroupPath(dir, p.Group)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return statedir.WriteFile(path, string(data))
}

func DropPendingGroup(dir, group string) error {
	path, err := PendingGroupPath(dir, group)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// WorkspaceOfCommunity finds the workspace a community belongs to. A record nobody can read is
// skipped: it cannot be the one that takes a group.
func WorkspaceOfCommunity(state, community string) (workspaces.Workspace, bool) {
	entries, err := os.ReadDir(filepath.Join(state, workspaces.DirName))
	if err != nil {
		return workspaces.Workspace{}, false
	}
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok {
			continue
		}
		if w, err := workspaces.LoadIn(state, id); err == nil && w.Community == community {
			return w, true
		}
	}
	return workspaces.Workspace{}, false
}

// CreatingName is what a phone group is called while its agent starts, so the user sees at once
// that walkie took it. The adoption sets the real name later.
const CreatingName = "Creating…"

// GroupLaunchPlace makes the container a phone-group agent opens in and saves it. The caller
// holds the workspace's launch lock. A Rex launch opens in the workspace's first Rex space;
// every other terminal keeps its own record.
func GroupLaunchPlace(ctx context.Context, dir string, w workspaces.Workspace, backend terminals.Backend, terminal string) (workspaces.TerminalPlace, error) {
	place, err := terminals.LoadPlaceFor(dir, w, terminal)
	if os.IsNotExist(err) {
		place = terminals.NewPlace(dir, w, terminal)
	} else if err != nil {
		return workspaces.TerminalPlace{}, err
	}
	if backend.Name() == "rex" {
		place, err = terminals.RexLaunchPlace(ctx, terminals.RealTermRun, dir, w, backend, place)
	} else {
		place, err = backend.Ensure(ctx, place)
	}
	if err != nil {
		return workspaces.TerminalPlace{}, err
	}
	if err := terminals.SavePlaceFor(dir, place, w.Backend); err != nil {
		return workspaces.TerminalPlace{}, err
	}
	return place, nil
}
