package delivery

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"walkie/internal/statedir"
)

// Ordinary replies keep their old limit; packages also hold the original member metadata.
const MaxRecordBytes = 64 << 10

// A queue line is at most 4 MiB; JSON formatting and the saved members need more room.
const maxPackageRecordBytes = 16 << 20

func recordByteLimit(rec Record) int {
	if rec.Item != nil && len(rec.Item.Members) > 0 {
		return maxPackageRecordBytes
	}
	return MaxRecordBytes
}

// maxSourceID is the longest queue item id a record may be named after.
const maxSourceID = 128

// DoneDir is the folder inside one session's delivery folder where a confirmed record goes. A
// confirmed reply is final, so keeping it out of the open folder keeps the lists short.
const DoneDir = "done"

// Admission says how far one reply got towards its harness. Queued, confirmed and uncertain
// are the three states a user is asked to tell apart; inflight is the moment between the
// record and the answer, so a crash there leaves the reply uncertain, never lost.
type Admission string

const (
	AdmissionQueued    Admission = "queued"
	AdmissionInflight  Admission = "inflight"
	AdmissionConfirmed Admission = "confirmed"
	AdmissionUncertain Admission = "uncertain"
	// AdmissionHeld is a reply kept back because its Codex thread stopped; the user picks
	// another session for it with walkie reroute.
	AdmissionHeld Admission = "held"
	// AdmissionRefused is a reply the harness refused four times in a row. The detached
	// watcher parks it here and goes on; walkie replies retry hands it over again.
	AdmissionRefused Admission = "refused"
)

// Record is one attempt to hand one queued reply to the harness of its session. It
// is written before the harness is called, so a crash cannot erase the attempt.
type Record struct {
	Version   int       `json:"v"`
	Session   int       `json:"session"`
	Source    string    `json:"source"`
	Group     string    `json:"group"`
	Harness   string    `json:"harness"`
	HarnessID string    `json:"harness_id,omitempty"`
	Text      string    `json:"text"`
	State     Admission `json:"state"`
	Attempts  int       `json:"attempts,omitempty"`
	At        time.Time `json:"at"`
	Updated   time.Time `json:"updated,omitempty"`
	// Refusals is how many times in a row the harness refused this reply. A retry by hand
	// starts the count over.
	Refusals int `json:"refusals,omitempty"`
	// Parked says the detached watcher set this reply aside and dropped its queue item. Only
	// such a record is handed over again from the store after a retry: any other queued record
	// still has its item in the queue.
	Parked bool `json:"parked,omitempty"`
	// Told says the daemon was asked to put a 💭 on this order and said yes. A batch
	// that comes back is not told again: its order may be answered by now, and a second
	// 💭 would never close.
	Told bool `json:"told,omitempty"`
	// Item is the reply as the queue held it, without its text (Text above keeps that), so a
	// reply handed over again from the store looks the same to the harness as the first time.
	Item *Routed `json:"item,omitempty"`
	// History is one short line per change, so a manual resolution keeps what happened.
	History []string `json:"history,omitempty"`
	// Unreadable is set by List on an entry made from a file it could not read. Such an entry
	// has only its id and the uncertain state, no text, so nothing may hand it over.
	Unreadable bool `json:"-"`
}

// Store is the private folder of handoff records. The old application never reads
// it, and it changes neither the queue nor the session format.
type Store struct {
	dir string // the state folder
}

func NewStore(state string) *Store { return &Store{dir: state} }

// CheckSourceID refuses an id that cannot be one file name.
func CheckSourceID(id string) error {
	if id == "" {
		return errors.New("a delivery record needs the queue item id it came from")
	}
	if len(id) > maxSourceID {
		return fmt.Errorf("queue item id is longer than %d characters", maxSourceID)
	}
	if strings.ContainsAny(id, "/\\") || strings.Contains(id, "..") {
		return errors.New("queue item id holds a path part")
	}
	for _, r := range id {
		if r < 32 || r == 127 {
			return errors.New("queue item id must be one line")
		}
	}
	return nil
}

// Path is where one record lives. It refuses an id that would leave its session folder, and
// is the only way a caller names a record.
func (s *Store) Path(n int, source string) string {
	if err := CheckSourceID(source); err != nil {
		// Callers check first; this keeps a bug from writing outside the folder.
		source = strings.ReplaceAll(source, string(filepath.Separator), "_")
	}
	return filepath.Join(s.dir, "delivery", strconv.Itoa(n), source+".json")
}

// ClaimPath is the file whose lock one submitter holds while the harness answers.
func (s *Store) ClaimPath(n int, source string) string {
	return filepath.Join(s.dir, "delivery", strconv.Itoa(n), source+".claim")
}

// DonePath is where a confirmed record lives: the done folder next to the open records.
func (s *Store) DonePath(n int, source string) string {
	open := s.Path(n, source)
	return filepath.Join(filepath.Dir(open), DoneDir, filepath.Base(open))
}

// Exists says whether a record is in either folder.
func (s *Store) Exists(n int, source string) bool {
	return statedir.FileExists(s.Path(n, source)) || statedir.FileExists(s.DonePath(n, source))
}

// Save writes one record where a crash cannot leave half of it. A confirmed record is final,
// so it ends in done/; any other state is open. A record already in done/ that stays
// confirmed is written there, so a late writer never puts it back in the open folder.
func (s *Store) Save(rec Record) error {
	rec.Version = 1
	open := s.Path(rec.Session, rec.Source)
	inDone := rec.State == AdmissionConfirmed && !statedir.FileExists(open) && statedir.FileExists(s.DonePath(rec.Session, rec.Source))
	path := open
	if inDone {
		path = s.DonePath(rec.Session, rec.Source)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if len(data) > recordByteLimit(rec) {
		return fmt.Errorf("a delivery record may be at most %d bytes", recordByteLimit(rec))
	}
	if err := statedir.WriteFileSynced(path, append(data, '\n')); err != nil {
		return err
	}
	switch {
	case inDone:
		return nil
	case rec.State == AdmissionConfirmed:
		return s.moveToDone(rec.Session, rec.Source)
	default:
		return s.dropDone(rec.Session, rec.Source)
	}
}

// moveToDone moves a confirmed record out of the open folder while it holds the record's claim,
// so it never races a submitter that is writing the same record. The record is already saved
// as confirmed, so a held claim only means the move waits: the record stays open until a
// later write.
func (s *Store) moveToDone(n int, source string) error {
	release, err := s.Claim(n, source)
	if errors.Is(err, ErrClaimed) {
		return nil
	}
	if err != nil {
		return err
	}
	defer release()
	dst := s.DonePath(n, source)
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	return os.Rename(s.Path(n, source), dst)
}

// dropDone removes the old copy in done/ of a record that left confirmed and was saved in the
// open folder. It needs the claim too. If the claim is held, the copy stays: Load reads the
// open folder first, so the stale copy is never seen.
func (s *Store) dropDone(n int, source string) error {
	dst := s.DonePath(n, source)
	if !statedir.FileExists(dst) {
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
	if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Begin writes the first record of an attempt. It refuses a source that already has one, so
// one reply keeps one history.
func (s *Store) Begin(rec Record) error {
	if rec.Session < 1 || rec.Session > statedir.MaxSession {
		return errors.New("a delivery record needs a session number from 1 to 99")
	}
	if err := CheckSourceID(rec.Source); err != nil {
		return err
	}
	if rec.At.IsZero() {
		rec.At = time.Now()
	}
	rec.State = AdmissionQueued
	rec.History = []string{time.Now().Format(time.RFC3339) + " queued"}
	if s.Exists(rec.Session, rec.Source) {
		return fmt.Errorf("a delivery record for %s already exists", rec.Source)
	}
	return s.Save(rec)
}

// Load reads one record, refusing a corrupt, oversized or mismatched one. It looks in the open
// folder first, then in done/, so a confirmed record is still known.
func (s *Store) Load(n int, source string) (Record, error) {
	var rec Record
	if err := CheckSourceID(source); err != nil {
		return rec, err
	}
	for _, path := range []string{s.Path(n, source), s.DonePath(n, source)} {
		st, err := os.Stat(path)
		if err != nil {
			continue
		}
		if st.Size() > maxPackageRecordBytes {
			return rec, fmt.Errorf("delivery record %s is larger than %d bytes", source, maxPackageRecordBytes)
		}
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			// Moved to done/ between the stat and the read.
			continue
		}
		if err != nil {
			return rec, err
		}
		if err := json.Unmarshal(data, &rec); err != nil {
			return rec, fmt.Errorf("delivery record %s is unreadable: %v", source, err)
		}
		if len(data) > recordByteLimit(rec) {
			return rec, fmt.Errorf("delivery record %s is larger than %d bytes", source, recordByteLimit(rec))
		}
		if rec.Source != source || rec.Session != n {
			return rec, fmt.Errorf("delivery record %s belongs to another session", source)
		}
		return rec, nil
	}
	return rec, fmt.Errorf("no delivery record for %s", source)
}

// Mark moves a record to its next state and keeps the line that says why.
func (s *Store) Mark(n int, source string, state Admission, why string) error {
	rec, err := s.Load(n, source)
	if err != nil {
		return err
	}
	rec.State = state
	rec.Updated = time.Now()
	rec.History = append(rec.History, time.Now().Format(time.RFC3339)+" "+string(state)+": "+why)
	return s.Save(rec)
}

// Park moves a record to a state that waits for a person and remembers that the detached
// watcher dropped its queue item.
func (s *Store) Park(n int, source string, state Admission, why string) error {
	rec, err := s.Load(n, source)
	if err != nil {
		return err
	}
	rec.State = state
	rec.Parked = true
	rec.Updated = time.Now()
	rec.History = append(rec.History, time.Now().Format(time.RFC3339)+" "+string(state)+": "+why)
	return s.Save(rec)
}

// Told remembers that the daemon was asked about this order and said yes, so no later run
// asks again. The daemon also says yes when it had nothing to add, so this is not proof of an
// 💭.
func (s *Store) Told(n int, source string) error {
	rec, err := s.Load(n, source)
	if err != nil {
		return err
	}
	rec.Told = true
	rec.Updated = time.Now()
	rec.History = append(rec.History, time.Now().Format(time.RFC3339)+" told the daemon")
	return s.Save(rec)
}

// Refuse notes one more refusal of a reply. The reply goes back to queued, since nothing
// reached the harness, and the count says how many tries in a row it failed.
func (s *Store) Refuse(n int, source, why string) (int, error) {
	rec, err := s.Load(n, source)
	if err != nil {
		return 0, err
	}
	rec.Refusals++
	rec.State = AdmissionQueued
	rec.Updated = time.Now()
	rec.History = append(rec.History, time.Now().Format(time.RFC3339)+" queued: refused: "+why)
	return rec.Refusals, s.Save(rec)
}

// ErrClaimed says another process holds the lock. It is the only claim failure that means
// someone else has the reply.
var ErrClaimed = errors.New("another submitter holds the claim")

// Claim takes the per-record lock without waiting, so at most one submitter is in flight for
// one reply. The lock dies with its process, so a crash frees it.
func (s *Store) Claim(n int, source string) (func(), error) {
	if err := CheckSourceID(source); err != nil {
		return nil, err
	}
	path := s.ClaimPath(n, source)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		// Only a lock held by someone else is a handover. Any other failure is a real error.
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrClaimed
		}
		return nil, fmt.Errorf("cannot lock %s: %w", path, err)
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// List reads every open record of one session, oldest first. Confirmed records in done/ are
// final and are not read. A corrupt record is reported, never skipped: a reply nobody can read
// is still a reply.
func (s *Store) List(n int) ([]Record, error) {
	dir := filepath.Join(s.dir, "delivery", strconv.Itoa(n))
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Record
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		rec, err := s.Load(n, id)
		if err != nil {
			fmt.Fprintln(os.Stderr, "walkie: delivery:", err)
			// The reply may never have reached the harness, so it stays in the list as uncertain,
			// named by its file. Its fields cannot be trusted, so none are kept.
			rec = Record{Session: n, Source: id, State: AdmissionUncertain, Unreadable: true}
			if info, statErr := e.Info(); statErr == nil {
				rec.At = info.ModTime()
			}
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out, nil
}

// Uncertain counts the replies of one session that wait for a person: the ones nobody can
// tell were admitted, and the ones the harness kept refusing.
func (s *Store) Uncertain(n int) int {
	maybe, refused := s.Waiting(n)
	return maybe + refused
}

// Waiting splits those replies in two: the ones that may already be with the harness, and the
// ones the harness refused, which never reached it.
func (s *Store) Waiting(n int) (maybe, refused int) {
	recs, err := s.List(n)
	if err != nil {
		return 0, 0
	}
	for _, rec := range recs {
		switch rec.Attention() {
		case "uncertain":
			maybe++
		case "refused":
			refused++
		}
	}
	return maybe, refused
}

// Attention names how a reply waits for a person: uncertain, refused or parked, or "" when it
// does not. ls, replies and doctor sort replies with it.
func (rec Record) Attention() string {
	switch rec.State {
	// An attempt left inflight is one a crash interrupted: nobody knows if it landed.
	case AdmissionUncertain, AdmissionInflight:
		return "uncertain"
	case AdmissionRefused:
		return "refused"
	case AdmissionHeld:
		return "parked"
	}
	return ""
}
