package lifecycle

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// JoinAnnouncement makes the workspace's Announcement this dispatcher's channel. Nothing is
// created while the community still exists: the Announcement belongs to the workspace and
// outlives every dispatcher. A community the phone deleted is provisioned again first.
func JoinAnnouncement(c *clienv.Env, n int, d, wsID string) error {
	w, err := workspaces.LoadIn(c.Dir, wsID)
	if err != nil {
		return fmt.Errorf("no session group: workspace %s is not on record: %w", wsID, err)
	}
	// A dispatcher makes no group, so the group step that saves the start folder never runs
	// for it. walkie resume all reopens a session in that folder, so it is saved here.
	if strings.TrimSpace(statedir.SessionFile(d, "start-dir")) == "" {
		if cwd, err := os.Getwd(); err == nil {
			if err := statedir.WriteFile(filepath.Join(d, "start-dir"), cwd+"\n"); err != nil {
				fmt.Fprintf(c.Err, "session #%d: start folder not saved: %v\n", n, err)
			}
		}
	}
	// A community deleted on the phone takes its Announcement with it, so the workspace is
	// provisioned again before this dispatcher binds to a chat that no longer exists.
	if resp, why := c.AskText(wire.Request{Cmd: "workspaceprovision", To: wsID}); !resp.OK {
		return fmt.Errorf("no session group: workspace %s could not be provisioned: %s", wsID, why)
	}
	if w, err = workspaces.LoadIn(c.Dir, wsID); err != nil {
		return fmt.Errorf("no session group: workspace %s is not on record: %w", wsID, err)
	}
	if w.Announcement == "" {
		return fmt.Errorf("no session group: workspace %s has no Announcement yet", wsID)
	}
	if err := statedir.WriteFile(filepath.Join(d, "group"), w.Announcement+"\n"); err != nil {
		return fmt.Errorf("no session group: cannot save the Announcement %s", w.Announcement)
	}
	resp, why := c.AskText(wire.Request{Cmd: "workspacebind", To: wsID, Parts: map[string]string{"session": strconv.Itoa(n)}})
	if !resp.OK {
		return fmt.Errorf("no session group: cannot bind the dispatcher: %s", why)
	}
	if warning := resp.Parts["pin_warning"]; warning != "" {
		fmt.Fprintf(c.Err, "session #%d: warning: %s\n", n, warning)
	}
	return nil
}
