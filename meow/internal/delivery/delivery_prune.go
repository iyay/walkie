package delivery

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

// doneKeep is how long a confirmed record stays in done/ before the daemon removes it.
const doneKeep = 30 * 24 * time.Hour

// Tidy runs once at daemon start. In every session's delivery folder it moves the
// confirmed records still in the open folder into done/, then removes records in done/ that
// are older than 30 days, with their claim files. A missing delivery folder is not an error.
// One bad session or record must not skip the rest, so errors are joined.
func Tidy(dir string, now time.Time) error {
	s := NewStore(dir)
	entries, err := os.ReadDir(filepath.Join(dir, "delivery"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		n, err := strconv.Atoi(e.Name())
		if !e.IsDir() || err != nil || n < 1 {
			continue
		}
		errs = append(errs, s.moveConfirmed(n), s.ageDone(n, now.Add(-doneKeep)))
	}
	return errors.Join(errs...)
}

// RecordSources lists the queue item ids of the record files in one folder. Claim files and
// folders are not records.
func RecordSources(folder string) ([]string, error) {
	entries, err := os.ReadDir(folder)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if ok && !e.IsDir() && CheckSourceID(id) == nil {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// moveConfirmed moves every confirmed record of one session out of the open folder. A record
// that cannot be read stays where it is: List reports it, Tidy does not judge it. A held claim
// skips that record quietly (moveToDone does that).
func (s *Store) moveConfirmed(n int) error {
	ids, err := RecordSources(filepath.Dir(s.Path(n, "x")))
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		rec, err := s.Load(n, id)
		if err != nil || rec.State != AdmissionConfirmed {
			continue
		}
		errs = append(errs, s.moveToDone(n, id))
	}
	return errors.Join(errs...)
}

// ageDone removes the confirmed records in done/ whose age is past the cutoff, together with
// their claim files. A record in done/ in any other state is a stale copy that dropDone owns,
// so it stays.
func (s *Store) ageDone(n int, cutoff time.Time) error {
	ids, err := RecordSources(filepath.Dir(s.DonePath(n, "x")))
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		errs = append(errs, s.dropIfOld(n, id, cutoff))
	}
	return errors.Join(errs...)
}

// dropIfOld removes one record of done/ and its claim file when it is older than the cutoff. It
// holds the claim while it works, so it never removes a record someone is using. A record
// exactly at the cutoff stays.
func (s *Store) dropIfOld(n int, source string, cutoff time.Time) error {
	path := s.DonePath(n, source)
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	// The updated field is the age of the record. A file with no usable updated field (it is
	// missing, or the file is damaged) is aged by its mtime instead.
	updated := st.ModTime()
	var rec Record
	if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &rec) == nil {
		if rec.State != AdmissionConfirmed {
			return nil
		}
		if !rec.Updated.IsZero() {
			updated = rec.Updated
		}
	}
	if !updated.Before(cutoff) {
		return nil
	}
	release, err := s.Claim(n, source)
	if errors.Is(err, ErrClaimed) {
		return nil
	}
	if err != nil {
		return err
	}
	defer release()
	// The record goes first: a claim file with no record is harmless, a record with no claim
	// file is not.
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Remove(s.ClaimPath(n, source)); err != nil && !os.IsNotExist(err) {
		return err
	}
	// A long order's file goes with its record. It stays until now, since the agent may read
	// it any time after the harness took the short line.
	if err := os.Remove(filepath.Join(statedir.SessionDir(s.dir, n), "long-orders", source+".txt")); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
