package upkeep

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/statedir"
)

// receivedKeep is how long received media and inbox lines stay on disk.
const receivedKeep = 30 * 24 * time.Hour

// PruneReceived drops received media files, inbox lines and held package files older than 30
// days. It runs at daemon start and then once a day. A failure in one part must not skip the
// others, so errors are joined. A package file waits for its age, not its record: for Codex a
// confirmed record only means the message is queued, and the agent reads the file later.
func PruneReceived(dir string, now time.Time) error {
	cutoff := now.Add(-receivedKeep)
	errs := []error{pruneMedia(filepath.Join(dir, "media"), cutoff), pruneInbox(filepath.Join(dir, "inbox.jsonl"), cutoff)}
	packages, _ := filepath.Glob(filepath.Join(dir, "sessions", "*", "packages"))
	for _, p := range packages {
		errs = append(errs, pruneMedia(p, cutoff))
	}
	return errors.Join(errs...)
}

// pruneMedia removes files in the media folder whose mtime is before the cutoff. A file
// exactly 30 days old stays. It never follows a link: a media folder that is a link is left
// alone, and a link inside it is removed as a link. Subfolders are left alone.
func pruneMedia(media string, cutoff time.Time) error {
	info, err := os.Lstat(media)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(media)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
			continue
		}
		if fi.ModTime().Before(cutoff) {
			if err := os.Remove(filepath.Join(media, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// pruneInbox drops inbox lines whose time is before the cutoff. A line exactly 30 days old
// stays. A line with no time, or one that does not parse, stays: we cannot tell its age.
// The file is rewritten only when a line was dropped.
func pruneInbox(path string, cutoff time.Time) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var kept strings.Builder
	dropped := false
	for _, line := range strings.SplitAfter(string(data), "\n") {
		if line != "" && inboxLineOlder(line, cutoff) {
			dropped = true
			continue
		}
		kept.WriteString(line)
	}
	if !dropped {
		return nil
	}
	return statedir.WriteFile(path, kept.String())
}

// inboxLineOlder says whether the line has a unix-seconds time before the cutoff.
func inboxLineOlder(line string, cutoff time.Time) bool {
	var rec struct {
		Time json.Number `json:"time"`
	}
	if json.Unmarshal([]byte(line), &rec) != nil || rec.Time == "" {
		return false
	}
	secs, err := strconv.ParseFloat(rec.Time.String(), 64)
	if err != nil {
		return false
	}
	return secs < float64(cutoff.Unix())
}

// PruneEvery is how often the prune runs while the daemon is up, so no store grows without
// end between restarts.
const PruneEvery = 24 * time.Hour
