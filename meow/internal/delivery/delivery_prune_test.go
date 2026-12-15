package delivery

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"walkie/internal/statedir"
)

func TestTidyDeliveriesNeedsNoFolder(t *testing.T) {
	// A state folder with no delivery folder is a fresh install, not an error.
	if err := Tidy(t.TempDir(), time.Now()); err != nil {
		t.Fatalf("missing delivery folder: %v", err)
	}
	// A session folder with no done/ folder and no records is fine too.
	state := t.TempDir()
	if err := os.MkdirAll(filepath.Join(state, "delivery", "3"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := Tidy(state, time.Now()); err != nil {
		t.Fatalf("empty session folder: %v", err)
	}
}

// putRecord writes a record file by hand, in the open folder or in done/, with the given
// updated time (zero leaves the field out) and file mtime.
func putRecord(t *testing.T, s *Store, rec Record, inDone bool, mtime time.Time) string {
	t.Helper()
	path := s.Path(rec.Session, rec.Source)
	if inDone {
		path = s.DonePath(rec.Session, rec.Source)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return path
}

// makeClaimFile leaves a claim file on disk the way a finished submitter does.
func makeClaimFile(t *testing.T, s *Store, n int, source string) {
	t.Helper()
	release, err := s.Claim(n, source)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if !statedir.FileExists(s.ClaimPath(n, source)) {
		t.Fatal("claim file was not made")
	}
}

func TestTidyDeliveries(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	state := t.TempDir()
	s := NewStore(state)
	rec := func(source string, state Admission, updated time.Time) Record {
		return Record{Version: 1, Session: 1, Source: source, Group: "g", Harness: "Claude Code", Text: "hi", State: state, At: updated, Updated: updated}
	}

	// Open folder: a confirmed record moves, an uncertain one stays, a held one stays.
	confirmed := putRecord(t, s, rec("open-confirmed", AdmissionConfirmed, now.Add(-time.Hour)), false, now)
	uncertain := putRecord(t, s, rec("open-uncertain", AdmissionUncertain, now.Add(-90*day)), false, now.Add(-90*day))
	heldOpen := putRecord(t, s, rec("open-held", AdmissionConfirmed, now.Add(-time.Hour)), false, now)
	releaseHeld, err := s.Claim(1, "open-held")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseHeld()
	// A confirmed record that is already past the age limit goes all the way in one pass.
	stale := putRecord(t, s, rec("open-stale", AdmissionConfirmed, now.Add(-40*day)), false, now)

	// done/: age is judged by the updated field.
	d31 := putRecord(t, s, rec("done-31", AdmissionConfirmed, now.Add(-31*day)), true, now)
	d29 := putRecord(t, s, rec("done-29", AdmissionConfirmed, now.Add(-29*day)), true, now)
	d30 := putRecord(t, s, rec("done-30", AdmissionConfirmed, now.Add(-30*day)), true, now)
	dHeld := putRecord(t, s, rec("done-held", AdmissionConfirmed, now.Add(-60*day)), true, now)
	// A record in done/ with another state is not a final record: it stays whatever its age.
	dOdd := putRecord(t, s, rec("done-odd", AdmissionUncertain, now.Add(-60*day)), true, now)
	// No updated field: the file mtime decides.
	oldMtime := putRecord(t, s, rec("done-mtime-old", AdmissionConfirmed, time.Time{}), true, now.Add(-45*day))
	newMtime := putRecord(t, s, rec("done-mtime-new", AdmissionConfirmed, time.Time{}), true, now.Add(-2*day))
	for _, id := range []string{"done-31", "done-29", "done-30", "done-held", "done-mtime-old", "open-stale"} {
		makeClaimFile(t, s, 1, id)
	}
	// A long order's file lives as long as its record, since the agent may read it any time
	// before then.
	longFile := func(id string) string {
		path := filepath.Join(state, "sessions", "1", "long-orders", id+".txt")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("long"), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	long31, long29 := longFile("done-31"), longFile("done-29")
	releaseDoneHeld, err := s.Claim(1, "done-held")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseDoneHeld()

	if err := Tidy(state, now); err != nil {
		t.Fatalf("delivery.Tidy: %v", err)
	}

	gone := func(what, path string) {
		t.Helper()
		if statedir.FileExists(path) {
			t.Errorf("%s should be gone: %s", what, path)
		}
	}
	kept := func(what, path string) {
		t.Helper()
		if !statedir.FileExists(path) {
			t.Errorf("%s should stay: %s", what, path)
		}
	}

	gone("confirmed record in the open folder", confirmed)
	kept("confirmed record moved to done/", s.DonePath(1, "open-confirmed"))
	kept("uncertain record", uncertain)
	kept("confirmed record whose claim is held", heldOpen)
	gone("held record in done/", s.DonePath(1, "open-held"))
	gone("stale confirmed record in the open folder", stale)
	gone("stale confirmed record after the move", s.DonePath(1, "open-stale"))
	gone("claim file of the stale record", s.ClaimPath(1, "open-stale"))

	gone("31 day record", d31)
	gone("claim file of the 31 day record", s.ClaimPath(1, "done-31"))
	gone("long order file of the 31 day record", long31)
	kept("long order file of the 29 day record", long29)
	kept("29 day record", d29)
	kept("claim file of the 29 day record", s.ClaimPath(1, "done-29"))
	kept("exactly 30 day record", d30)
	kept("claim file of the 30 day record", s.ClaimPath(1, "done-30"))
	kept("old record whose claim is held", dHeld)
	kept("claim file that is held", s.ClaimPath(1, "done-held"))
	kept("done record in another state", dOdd)
	gone("record with no updated field and an old mtime", oldMtime)
	gone("claim file of the old mtime record", s.ClaimPath(1, "done-mtime-old"))
	kept("record with no updated field and a new mtime", newMtime)

	// A moved record is still known to load.
	got, err := s.Load(1, "open-confirmed")
	if err != nil || got.State != AdmissionConfirmed {
		t.Errorf("moved record: %+v, %v", got, err)
	}
}
