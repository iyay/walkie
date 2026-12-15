package lifecycle

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
)

// PruneGrace is how long a folder with no harness record must sit unchanged before prune treats
// it as a start that never finished.
var PruneGrace = 5 * time.Minute

// PruneBeforeRemove runs between the scan and the removal. A test swaps the folder there, so the
// identity check has something to catch.
var PruneBeforeRemove = func(int) {}

// PruneAfterClaim runs once the folder is renamed away and before it is removed. A test puts a
// new session on the number there, so the cleanup cannot touch it.
var PruneAfterClaim = func(int) {}

// PruneRestoreMarker marks a placeholder folder RestoreClaim made, so a later run can finish a
// restore that was cut short without touching a folder a start made.
const PruneRestoreMarker = ".prune-restore"

// RestoreStaleClaims puts back a folder a failed or interrupted prune left under a private name,
// so the next run can see it again.
func RestoreStaleClaims(c *clienv.Env) {
	claims, _ := filepath.Glob(filepath.Join(c.SessionsDir(), ".prune-*"))
	for _, claimed := range claims {
		var n, pid int
		if _, err := fmt.Sscanf(filepath.Base(claimed), ".prune-%d-%d", &n, &pid); err != nil {
			continue
		}
		// A live pid is a prune still working on it.
		if pid > 0 && statedir.ProcessAlive(pid) {
			continue
		}
		RestoreClaim(c, n, claimed)
	}
}

// RestoreClaim puts a folder prune moved aside back under its number. The number is claimed with
// Mkdir, the same atomic step a start uses, so a folder that appeared meanwhile is never replaced;
// when the number is taken the folder stays where it is and the caller is told where.
func RestoreClaim(c *clienv.Env, n int, claimed string) {
	d := c.SessionDir(n)
	// The number is claimed with Mkdir, the atomic step a start also uses. A marker inside the
	// folder proves the placeholder is ours, so a half-finished restore can continue on the next
	// run while a folder a start made is never written into.
	marker := filepath.Join(d, PruneRestoreMarker)
	ours, created := false, false
	if err := os.Mkdir(d, 0700); err == nil {
		if statedir.WriteFile(marker, "1") != nil {
			os.Remove(d)
			fmt.Fprintf(c.Out, "session #%d: its folder is kept at %s\n", n, claimed)
			return
		}
		ours, created = true, true
	} else if _, err := os.Stat(marker); err == nil {
		ours = true
	}
	if !ours {
		fmt.Fprintf(c.Out, "session #%d: its folder is kept at %s\n", n, claimed)
		return
	}
	// The folder's own time says how old the session is, so the restored folder keeps it.
	at, statErr := os.Stat(claimed)
	entries, err := os.ReadDir(claimed)
	if err != nil {
		// Only a placeholder this call made goes whole; a folder a session adopted keeps its
		// files, and the marker goes with them.
		if created {
			os.RemoveAll(d)
		} else {
			os.Remove(marker)
			os.Remove(d)
		}
		fmt.Fprintf(c.Out, "session #%d: its folder is kept at %s: %v\n", n, claimed, err)
		return
	}
	for _, e := range entries {
		target := filepath.Join(d, e.Name())
		// A session may have adopted this folder after the restore was cut, so its newer copy
		// stays and the stale one is dropped with the claim.
		if _, err := os.Lstat(target); err == nil {
			continue
		}
		if err := os.Rename(filepath.Join(claimed, e.Name()), target); err != nil {
			fmt.Fprintf(c.Out, "session #%d: its folder is kept at %s: %v\n", n, claimed, err)
			return
		}
	}
	os.Remove(marker)
	if err := os.RemoveAll(claimed); err != nil {
		fmt.Fprintf(c.Out, "session #%d: its empty folder stays at %s: %v\n", n, claimed, err)
	}
	if statErr == nil {
		os.Chtimes(d, at.ModTime(), at.ModTime())
	}
}

// pruneScan is the folder prune proved dead: its inode and the records a start or a takeover
// rewrites. A removal acts only while all of them still match.
type pruneScan struct {
	ID         clienv.FolderID
	HarnessID  string
	Owner      string
	HarnessPID string
}

// ScanOf reads what a removal must still find.
func ScanOf(c *clienv.Env, n int) pruneScan { return ScanOfPath(c, c.SessionDir(n)) }

// ScanOfPath reads the identity of one session folder.
func ScanOfPath(c *clienv.Env, d string) pruneScan {
	// The folder identity reuses the watcher's check, so a replaced folder is caught by device
	// and inode even when every recorded id is empty.
	id, _ := clienv.FolderIdentity(d)
	return pruneScan{
		ID:         id,
		HarnessID:  strings.TrimSpace(statedir.SessionFile(d, "harness-id")),
		Owner:      strings.TrimSpace(statedir.SessionFile(d, "owner")),
		HarnessPID: strings.TrimSpace(statedir.SessionFile(d, "harness-pid")),
	}
}

// NewestChange is the newest modification time in a session folder, or the folder's own when it
// cannot be read.
func NewestChange(d string) (time.Time, error) {
	st, err := os.Stat(d)
	if err != nil {
		return time.Time{}, err
	}
	newest := st.ModTime()
	entries, err := os.ReadDir(d)
	if err != nil {
		return newest, nil
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	return newest, nil
}
