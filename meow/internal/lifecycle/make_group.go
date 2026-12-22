package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/launcher"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// MakeGroup gives session n its own WhatsApp group, named by clienv.GroupNameFor, and its first pin.
// With no group the start fails: the group is the only place to talk.
func MakeGroup(c *clienv.Env, ctx context.Context, n int, label, d string, ident harnessrt.Identity, model string) error {
	status, err := c.Ask(wire.Request{Cmd: "status"})
	if err != nil || status.Status != "linked" {
		return fmt.Errorf("no session group: the walkie daemon is unavailable or unlinked")
	}
	// A daemon that cannot fence group creation would let every retry make another group, so
	// this caller creates nothing against it and says what to do instead.
	if status.Parts["group_create"] != "1" {
		return fmt.Errorf("no session group: this walkie daemon does not guard group creation; restart the daemon with the current walkie, then try once more")
	}
	// The dispatcher pin reads the model and runs-in files, so they are saved before the
	// dispatcher joins the Announcement below.
	shown, where, savedNotes := SaveModelAndRunsIn(n, d, ident, model)
	// A session a workspace launch started talks in its workspace: the dispatcher in the
	// Announcement, anyone else in a group the workspace owns, so the router finds it there.
	wsID := strings.TrimSpace(statedir.SessionFile(d, workspaces.File))
	if wsID != "" && statedir.IsDispatcherRole(d) {
		for _, note := range savedNotes {
			fmt.Fprint(c.Err, note)
		}
		had := statedir.SessionFile(d, "group")
		if err := JoinAnnouncement(c, n, d, wsID); err != nil {
			return err
		}
		// A dispatcher that takes its role back still talks where it did, so nothing started there.
		if statedir.SessionFile(d, "group") != had {
			tellSessionStarted(c, n, "")
		}
		return nil
	}
	var made daemonapi.Response
	phone, bound := chatgroups.BoundGroup(c, wsID)
	if !bound && strings.TrimSpace(os.Getenv("WALKIE_GROUP")) != "" && !chatgroups.StaleClaim(c) {
		return fmt.Errorf("no session group: invalid phone-group claim; no group created")
	}
	if bound {
		// The user made this group on the phone and this start was launched for it.
		made = daemonapi.Response{OK: true, ID: phone.Group}
	} else {
		ask := wire.Request{Cmd: "mkgroup", Name: clienv.GroupNameFor(c, n, label)}
		if wsID != "" {
			if err := workspaces.WaitForDispatcherBind(ctx, c.Dir, wsID, c.Err); err != nil {
				if errors.Is(err, workspaces.ErrDispatcherNotBound) {
					return err
				}
				// The start was stopped while it waited. Say which step it stopped in.
				return fmt.Errorf("no session group: %w", err)
			}
			ask = wire.Request{Cmd: "workspacegroup", To: wsID, Name: clienv.GroupNameFor(c, n, label)}
		}
		if made, err = c.Ask(ask); err != nil || made.ID == "" {
			return fmt.Errorf("no session group: the walkie daemon could not make it: %s", made.Error)
		}
	}
	// The group exists but the daemon could not own it. The session must not pretend it can
	// talk there, and the id is kept for cleanup rather than thrown away.
	if !made.OK {
		workspaces.AddOrphanGroup(c.Dir, made.ID)
		return fmt.Errorf("no session group: group %s was made but the walkie daemon could not own it: %s", made.ID, made.Error)
	}
	// A group that came from the parked list is never an orphan to leave: a start that
	// cannot keep it hands it back, so the next start can take it.
	taken := made.Status == "taken"
	if err := statedir.WriteFile(filepath.Join(d, "group"), made.ID+"\n"); err != nil {
		if taken {
			if back, why := c.AskText(wire.Request{Cmd: "parkedreturn", To: made.ID}); !back.OK {
				fmt.Fprintf(c.Err, "session #%d: group %s stays claimed: %s\n", n, made.ID, why)
			}
			return fmt.Errorf("no session group: cannot save group %s", made.ID)
		}
		// The group is real but no session will know it, so prune all leaves it from here.
		workspaces.AddOrphanGroup(c.Dir, made.ID)
		return fmt.Errorf("no session group: cannot save group %s", made.ID)
	}
	if taken {
		// The session owns the group now, so the claim that guarded it ends.
		if resp, why := c.AskText(wire.Request{Cmd: "parkedbound", To: made.ID}); !resp.OK {
			fmt.Fprintf(c.Err, "session #%d: group %s saved, but its claim stayed: %s\n", n, made.ID, why)
		}
	}
	if bound {
		// A lost choice only changes how a later agent for this session starts, so the start
		// goes on and says so.
		if err := harnesskit.SaveLaunchTuning(d, harnesskit.LaunchTuning{Model: phone.Model, Effort: phone.Effort}); err != nil {
			fmt.Fprintf(c.Err, "session #%d: cannot keep its model and effort: %v\n", n, err)
		}
		adopt := wire.Request{Cmd: "adoptgroup", To: phone.Group, Name: clienv.GroupNameFor(c, n, label), Parts: map[string]string{"launch": phone.Launch}}
		if resp, why := c.AskText(adopt); !resp.OK {
			fmt.Fprintf(c.Err, "session #%d: group name: %s\n", n, why)
		}
	}
	// The group is saved: tell the daemon exactly which attempt that was, so its guard stops
	// fencing and nobody creates a second group. A failed confirmation keeps the evidence.
	// The daemon already closed a workspace group's attempt when it recorded the group.
	if made.Attempt != "" && wsID == "" {
		if resp, why := c.AskText(wire.Request{Cmd: "groupregistered", To: made.Attempt}); !resp.OK {
			fmt.Fprintf(c.Err, "session #%d: group %s saved, but the daemon did not confirm it: %s\n", n, made.ID, why)
		}
	}
	// The one pin: a worker group pins the intro without the harness, which its icon already
	// shows; a dispatcher never gets here, since it joins the Announcement and pins nothing. A
	// legacy session keeps the intro it always had, so an existing chat is never rewritten. The
	// project is the folder captured at start, not the label, so a rename never makes the pin
	// disagree with the folder.
	parts := map[string]string{"mark": "💤"}
	pin := ""
	// These lines print after the invite link line, as they always did, so the output order
	// stays the same now that the three requests below run together.
	var pinNotes []string
	project := strings.TrimSpace(statedir.SessionFile(d, "project"))
	// A folder that cannot be read leaves the path empty, which the pin writes as unknown.
	cwd, _ := os.Getwd()
	home, _ := os.UserHomeDir()
	// A /new from WhatsApp pins this intro again later, and the daemon cannot see the folder,
	// so it is kept. A file that cannot be written only makes that pin say unknown.
	if err := statedir.WriteFile(filepath.Join(d, "start-dir"), cwd+"\n"); err != nil {
		pinNotes = append(pinNotes, fmt.Sprintf("session #%d: start folder not saved: %v\n", n, err))
	}
	pinNotes = append(pinNotes, savedNotes...)
	switch {
	case project == "":
		pinNotes = append(pinNotes, fmt.Sprintf("session #%d: no pin: this session has no repository name\n", n))
	case strings.TrimSpace(statedir.SessionFile(d, workspaces.File)) != "":
		parts["repo"] = project
		pin = launcher.WorkerPinText(n, strings.TrimSpace(statedir.SessionFile(d, "name")), project, where, launcher.PinDir(cwd, home), workspaces.BranchIn("."), shown)
	default:
		parts["repo"] = ident.Name + " • " + project
		pin = launcher.PinText(n, strings.TrimSpace(statedir.SessionFile(d, "name")), ident.Name, project, where, launcher.PinDir(cwd, home), workspaces.BranchIn("."), shown)
	}
	// The icon, the invite link and the pin do not depend on each other, so they go to the
	// daemon together, each on its own connection. The pin text does not use the link. Their
	// answers are read after all three finish, so the lines come out in one fixed order.
	var (
		wg     sync.WaitGroup
		photo  daemonapi.Response
		why    string
		link   daemonapi.Response
		linkEr error
		pinned daemonapi.Response
		pinEr  error
	)
	wg.Add(3)
	// The new group takes the icon of the harness that talks there. A build without that asset,
	// or a refused picture, warns: the group is real and the session stays usable.
	go func() {
		defer wg.Done()
		photo, why = c.AskText(wire.Request{Cmd: "groupphoto", To: made.ID, Parts: map[string]string{"harness": ident.Name}})
	}()
	// The push opens the group through its invite link; no link only means the push opens WhatsApp.
	go func() {
		defer wg.Done()
		link, linkEr = c.Ask(wire.Request{Cmd: "invitelink", To: made.ID})
	}()
	go func() {
		defer wg.Done()
		pinned, pinEr = c.Ask(wire.Request{Cmd: "status", To: strconv.Itoa(n), Parts: parts, Pin: pin})
	}()
	wg.Wait()
	if !photo.OK {
		fmt.Fprintf(c.Err, "session #%d: no group icon: %s\n", n, why)
	}
	if linkEr == nil && link.OK {
		statedir.WriteFile(filepath.Join(d, "link"), link.ID+"\n")
	} else {
		fmt.Fprintf(c.Err, "session #%d: no invite link: %s\n", n, link.Error)
	}
	for _, note := range pinNotes {
		fmt.Fprint(c.Err, note)
	}
	if pinEr != nil || !pinned.OK {
		fmt.Fprintf(c.Err, "session #%d: status pin failed: %s\n", n, pinned.Error)
	}
	// Only a group made on the phone comes with an effort, and it is empty for any other.
	tellSessionStarted(c, n, phone.Effort)
	return nil
}
