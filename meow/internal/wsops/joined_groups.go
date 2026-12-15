package wsops

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/parking"
	"walkie/internal/releases"
	"walkie/internal/statedir"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

// errChangedSinceScan stops a drop step whose file no longer holds the value the scan read.
// Something wrote it while WhatsApp answered, so the step would hit the wrong thing.
var errChangedSinceScan = errors.New("it changed while the joined groups were read")

// ApplyGone makes the changes once the backup is written. Sessions close first, so a record
// is only removed when no session is left on it. The scan was read before the joined list, so
// each step first checks that the file still holds the scanned value, and skips it if not.
func ApplyGone(ctx context.Context, dir string, scan chatgroups.GoneScan, gone func(string) bool) {
	c := &clienv.Env{Dir: dir, Out: os.Stderr, Err: os.Stderr}
	for n, group := range scan.Sessions {
		if !gone(group) {
			continue
		}
		// The session may have moved to a new group, or a new start may have taken the number.
		// Either way it is no longer the session in the gone group.
		d := c.SessionDir(n)
		if strings.TrimSpace(statedir.SessionFile(d, "group")) != group {
			fmt.Fprintf(os.Stderr, "walkie: session #%d stays: %v\n", n, errChangedSinceScan)
			continue
		}
		EndSessionAt(c, ctx, n, d, clienv.GroupGone)
	}
	for _, w := range scan.Records {
		switch {
		case gone(w.Community):
			logGoneClear(w.ID, "community", clearGoneField(dir, w.ID, w.Community, func(cur *workspaces.Workspace) *string { return &cur.Community }))
		case gone(w.Announcement):
			logGoneClear(w.ID, "Announcement", clearGoneField(dir, w.ID, w.Announcement, func(cur *workspaces.Workspace) *string { return &cur.Announcement }))
		}
		for _, g := range w.Groups {
			if gone(g) {
				if err := parking.DropWorkspaceGroup(dir, g); err != nil {
					fmt.Fprintf(os.Stderr, "walkie: gone group %s stays on a workspace: %v\n", g, err)
				}
			}
		}
	}
	for _, w := range scan.Records {
		if gone(w.Community) {
			if err := removeGoneWorkspace(dir, w.ID, w.Community); err != nil {
				fmt.Fprintf(os.Stderr, "walkie: workspace %s stays: %v\n", w.ID, err)
			}
		}
	}
	for _, p := range scan.Parked {
		if gone(p.ID) {
			if err := removeParkedIfSame(dir, p); err != nil {
				fmt.Fprintf(os.Stderr, "walkie: gone parked group %s stays listed: %v\n", p.ID, err)
			}
		}
	}
}

// clearGoneField clears a gone community or Announcement, but only while the record still
// names the scanned id. A start may have put a new one there during the read, and that one
// must stay. A gone community takes its Announcement and stage with it.
func clearGoneField(state, id, scanned string, field func(*workspaces.Workspace) *string) error {
	_, err := workspaces.UpdateCheck(state, id, func(cur *workspaces.Workspace) error {
		f := field(cur)
		if *f != scanned {
			return errChangedSinceScan
		}
		if f == &cur.Community {
			cur.ForgetCommunity()
		} else {
			cur.Announcement, cur.AnnouncementPin = "", 0
		}
		return nil
	})
	return err
}

// logGoneClear writes one line when a clear did not happen.
func logGoneClear(id, what string, err error) {
	switch {
	case err == nil:
	case errors.Is(err, errChangedSinceScan):
		fmt.Fprintf(os.Stderr, "walkie: workspace %s keeps its %s: %v\n", id, what, err)
	default:
		fmt.Fprintf(os.Stderr, "walkie: workspace %s: the gone %s could not be cleared: %v\n", id, what, err)
	}
}

// removeGoneWorkspace removes one record and its own side files under the record lock, but
// only while its community is still empty or the gone one and no session is bound to it. A
// record that got a new community or a session during the read is in use again. The lock
// files stay, since another process may be waiting on them.
func removeGoneWorkspace(state, id, community string) error {
	unlock, err := workspaces.LockFile(state, id, ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	path, err := workspaces.PathIn(state, id)
	if err != nil {
		return err
	}
	cur, err := workspaces.LoadIn(state, id)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if cur.Community != "" && cur.Community != community {
		return errChangedSinceScan
	}
	if len(SessionsByWorkspace(state)[id]) > 0 {
		return nil
	}
	for _, f := range append([]string{path}, SideFiles(state, id)...) {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// removeParkedIfSame drops a gone parked entry only while it is still the one the scan read.
// An entry parked again during the read is a new one and stays.
func removeParkedIfSame(dir string, scanned workspaces.ParkedGroup) error {
	unlock, err := parking.LockParked(dir)
	if err != nil {
		return err
	}
	defer unlock()
	list, err := parking.LoadParked(dir)
	if err != nil {
		return err
	}
	same := func(g workspaces.ParkedGroup) bool {
		return g.ID == scanned.ID && g.Number == scanned.Number && g.Parked.Equal(scanned.Parked)
	}
	kept := slices.DeleteFunc(slices.Clone(list), same)
	if len(kept) == len(list) {
		if slices.ContainsFunc(list, func(g workspaces.ParkedGroup) bool { return g.ID == scanned.ID }) {
			return errChangedSinceScan
		}
		return nil
	}
	return parking.SaveParked(dir, kept)
}

// goneReason names the backup folder a drop of gone groups writes.
const goneReason = "gone"

// dropGoneMu lets one drop run at a time, so a connect and a delete event never both close
// the same session.
var dropGoneMu sync.Mutex

// DropGoneGroups forgets what the saved state holds about groups the phone no longer has. It
// trusts only a good joined list; anything else drops nothing and logs one line. From a good
// list a gone community clears its workspace, which goes when no session is left; a session
// in a gone group closes with no park; a gone parked group leaves the list. Every file it will
// change or remove is backed up first.
func DropGoneGroups(ctx context.Context, wa whatsapp.Service, dir string) {
	dropGoneMu.Lock()
	defer dropGoneMu.Unlock()
	// The saved state is read before the list. A group made while WhatsApp answers is then
	// missing from the scan too, so its live session is never taken for a gone one.
	scan, err := chatgroups.ReadGoneScan(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: no gone groups dropped: the saved state cannot be read:", err)
		return
	}
	joined, readErr := JoinedGroups(ctx, wa)
	if ok, why := whatsapp.JoinedListTrusted(joined, readErr, scan.Named()); !ok {
		fmt.Fprintln(os.Stderr, "walkie: no gone groups dropped:", why)
		return
	}
	gone := func(id string) bool {
		_, ok := joined[id]
		return id != "" && !ok
	}
	backup, err := backupGone(dir, scan, gone)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: no gone groups dropped:", err)
		return
	}
	if backup == "" {
		return
	}
	ApplyGone(ctx, dir, scan, gone)
	fmt.Fprintln(os.Stderr, "walkie: dropped the records of groups gone from WhatsApp; the old files are in", backup)
}

// backupGone copies every file the drop may change or remove. It returns "" when nothing is
// gone, so a run with nothing to do writes no backup.
func backupGone(state string, scan chatgroups.GoneScan, gone func(string) bool) (string, error) {
	var paths []string
	for n, group := range scan.Sessions {
		if gone(group) {
			paths = append(paths, regularFiles(statedir.SessionDir(state, n))...)
			paths = append(paths, regularFiles(filepath.Join(state, "delivery", strconv.Itoa(n)))...)
			// The close also removes the session's queued Codex wakes, so they are kept too.
			wakes, _ := filepath.Glob(filepath.Join(state, "codex-wake-"+strconv.Itoa(n)+".queued-*"))
			paths = append(paths, wakes...)
		}
	}
	for _, w := range scan.Records {
		if gone(w.Community) || gone(w.Announcement) || slices.ContainsFunc(w.Groups, gone) {
			path, _ := workspaces.PathIn(state, w.ID)
			paths = append(paths, path)
			paths = append(paths, SideFiles(state, w.ID)...)
		}
	}
	if slices.ContainsFunc(scan.Parked, func(p workspaces.ParkedGroup) bool { return gone(p.ID) }) {
		paths = append(paths, filepath.Join(state, parking.ParkedGroupsFile))
	}
	if len(paths) == 0 {
		return "", nil
	}
	// A closing session also changes the record it is bound to, so every record is kept.
	for _, w := range scan.Records {
		path, _ := workspaces.PathIn(state, w.ID)
		paths = append(paths, path)
	}
	return releases.BackupFiles(state, goneReason, paths)
}

// regularFiles lists the plain files under dir, none when it cannot be read.
func regularFiles(dir string) []string {
	var out []string
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			out = append(out, path)
		}
		return nil
	})
	return out
}
