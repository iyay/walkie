package whatsapp

import (
	"bytes"
	"context"
	"errors"
	"sort"
	"sync"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/store"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// A fill rebuilds one app state collection from the server's copy when the local copy is
// empty. The server's snapshot of some collections carries a MAC that does not match its own
// records, so whatsmeow refuses it and the collection stays empty for good (BUG-0111). The
// fill takes the snapshot without that one check. Every patch after it keeps all its checks.

// The fill errors are fixed words. whatsmeow's own error text names key ids, and a fill error
// can end up in a log line.
var (
	errFillNoSnapshot          = errors.New("no snapshot")
	errFillEmptySnapshot       = errors.New("empty snapshot")
	errFillSnapshotVersionZero = errors.New("snapshot at version 0")
	errFillOtherCollection     = errors.New("other collection")
	ErrFillPatchRefused        = errors.New("patch refused")
	ErrFillKeyMissing          = errors.New("key missing")
	errFillTooManyPages        = errors.New("too many pages")
	ErrFillFetch               = errors.New("fetch failed")
	ErrFillRateLimited         = errors.New("rate limited")
	ErrFillStore               = errors.New("store failed")
	ErrFillNoLongerEmpty       = errors.New("no longer empty")
	ErrFillTimedOut            = errors.New("timed out")
	// ErrFillTriedBefore is no failure of its own: a fill of this collection already failed
	// in this daemon run, so the write asks the phone instead.
	ErrFillTriedBefore = errors.New("fill failed earlier in this run")
)

// fillClasses are the words a write log line may show for a failed fill.
var fillClasses = []error{
	errFillNoSnapshot, errFillEmptySnapshot, errFillSnapshotVersionZero, errFillOtherCollection,
	ErrFillPatchRefused, ErrFillKeyMissing, errFillTooManyPages, ErrFillFetch, ErrFillRateLimited,
	ErrFillStore, ErrFillNoLongerEmpty, ErrFillTimedOut,
}

// FillClass names a failed fill with a fixed word, never with error text from the server.
func FillClass(err error) string {
	for _, c := range fillClasses {
		if errors.Is(err, c) {
			return c.Error()
		}
	}
	return "other"
}

// fillPages caps the pages of one server copy, so a server that always says "more" cannot
// keep the fill going.
const fillPages = 50

// filledRow is one MAC row the local store needs: which record, its value MAC, and the
// version of the snapshot or patch that wrote it.
type filledRow struct {
	IndexMAC []byte
	ValueMAC []byte
	Version  uint64
}

// filled is the whole state a fill ends with. Verified says the snapshot passed whatsmeow's
// own strict check, so whatsmeow can fetch the collection itself and walkie writes nothing.
type filled struct {
	Verified bool
	Version  uint64
	Hash     [128]byte
	Rows     []filledRow
}

// fetchPatches asks the server for one page of a collection. It is
// DangerousInternals().FetchAppStatePatches in the daemon and a fake in tests.
type fetchPatches func(ctx context.Context, name appstate.WAPatchName, from uint64, snapshot bool) (*appstate.PatchList, error)

// collectServerCopy fetches the snapshot and then every page of patches after it, and joins
// them into one list. More than fillPages pages is an error, never a silent cut, since a cut
// list would leave the collection behind the server.
func collectServerCopy(ctx context.Context, name appstate.WAPatchName, fetch fetchPatches) (*appstate.PatchList, error) {
	list, err := fetch(ctx, name, 0, true)
	if err != nil {
		return nil, fetchClass(err)
	}
	if list.Name != name {
		return nil, errFillOtherCollection
	}
	if list.Snapshot == nil {
		return nil, errFillNoSnapshot
	}
	joined := &appstate.PatchList{Name: name, Snapshot: list.Snapshot, Patches: list.Patches}
	for pages := 1; list.HasMorePatches; pages++ {
		if pages == fillPages {
			return nil, errFillTooManyPages
		}
		from := joined.Snapshot.GetVersion().GetVersion()
		if n := len(joined.Patches); n > 0 {
			from = joined.Patches[n-1].GetVersion().GetVersion()
		}
		list, err = fetch(ctx, name, from, false)
		if err != nil {
			return nil, fetchClass(err)
		}
		if list.Name != name {
			return nil, errFillOtherCollection
		}
		// A snapshot only comes when it is asked for. One here means the pages do not fit.
		if list.Snapshot != nil {
			return nil, ErrFillPatchRefused
		}
		joined.Patches = append(joined.Patches, list.Patches...)
	}
	return joined, nil
}

// fetchClass turns a fetch error into a fixed word. A 429 gets its own word, so the log shows
// the server asked us to slow down.
func fetchClass(err error) error {
	var iq *whatsmeow.IQError
	if errors.As(err, &iq) && iq.Code == 429 {
		return ErrFillRateLimited
	}
	return ErrFillFetch
}

// minValueBlob is the shortest value blob whatsmeow can cut up without a panic: a 32 byte
// value MAC at the end, a 16 byte IV at the start, and the content between. With no content
// whatsmeow gives an error, not a panic, so 48 is enough. It cuts the blob of every record,
// in the snapshot and in the patches, with the check on or off.
const minValueBlob = 32 + 16

// fillFromServerCopy walks a server copy in memory and gives back the state it ends with. It
// sends nothing and writes nothing to the real store, so a refusal leaves no trace.
func fillFromServerCopy(ctx context.Context, name appstate.WAPatchName, list *appstate.PatchList, keys store.AppStateSyncKeyStore) (f filled, err error) {
	// The fill runs on a request goroutine with nothing above it to catch a panic. One odd
	// record from the server that makes whatsmeow panic would kill the daemon, and the next
	// write would fetch the same copy and kill it again. So any panic here is a refused copy.
	defer func() {
		if recover() != nil {
			f, err = filled{}, ErrFillPatchRefused
		}
	}()
	if list == nil || list.Snapshot == nil {
		return filled{}, errFillNoSnapshot
	}
	if list.Name != name {
		return filled{}, errFillOtherCollection
	}
	ss := list.Snapshot
	if len(ss.GetRecords()) == 0 {
		return filled{}, errFillEmptySnapshot
	}
	if ss.GetVersion().GetVersion() == 0 {
		return filled{}, errFillSnapshotVersionZero
	}
	// Each patch must come right after the one before. A gap means patches are missing, and the
	// state built without them would be wrong.
	next := ss.GetVersion().GetVersion() + 1
	for _, p := range list.Patches {
		if p.GetVersion().GetVersion() != next {
			return filled{}, ErrFillPatchRefused
		}
		next++
	}
	if !blobsLongEnough(list) {
		return filled{}, ErrFillPatchRefused
	}

	// Only the two stores are set: keys are read from the real key store, and everything the
	// decode writes goes to a memory store. The no-op log drops warnings that name key ids.
	procOn := func(mem *fillStore) *appstate.Processor {
		return appstate.NewProcessor(&store.Device{AppState: mem, AppStateKeys: keys}, waLog.Noop)
	}
	snapOnly := &appstate.PatchList{Name: name, Snapshot: ss}
	// The strict check first. A snapshot that passes it is one whatsmeow takes by itself, and
	// whatsmeow may be fetching it right now under its own lock; two writers would clash. Only
	// a mismatching hash is what the fill is for. Any other failure is a refusal.
	_, _, err = procOn(newFillStore()).DecodePatches(ctx, snapOnly, appstate.HashState{}, true)
	if err == nil {
		return filled{Verified: true}, nil
	}
	if !errors.Is(err, appstate.ErrMismatchingLTHash) {
		return filled{}, decodeClass(err)
	}

	mem := newFillStore()
	proc := procOn(mem)
	_, state, err := proc.DecodePatches(ctx, snapOnly, appstate.HashState{}, false)
	if err != nil {
		return filled{}, decodeClass(err)
	}
	if len(list.Patches) > 0 {
		_, state, err = proc.DecodePatches(ctx, &appstate.PatchList{Name: name, Patches: list.Patches}, state, true)
		if err != nil {
			return filled{}, decodeClass(err)
		}
	}
	return filled{Version: state.Version, Hash: state.Hash, Rows: mem.rows()}, nil
}

// blobsLongEnough says whether every record of the snapshot and of the patches has a value
// blob of at least minValueBlob bytes. A short one in a patch makes whatsmeow panic even with
// every check on, since it cuts the value MAC off before it checks anything.
func blobsLongEnough(list *appstate.PatchList) bool {
	for _, rec := range list.Snapshot.GetRecords() {
		if len(rec.GetValue().GetBlob()) < minValueBlob {
			return false
		}
	}
	for _, p := range list.Patches {
		for _, m := range p.GetMutations() {
			if len(m.GetRecord().GetValue().GetBlob()) < minValueBlob {
				return false
			}
		}
	}
	return true
}

// decodeClass turns a decode error into a fixed word.
func decodeClass(err error) error {
	if errors.Is(err, appstate.ErrKeyNotFound) {
		return ErrFillKeyMissing
	}
	return ErrFillPatchRefused
}

// fillStore is the app state store a fill decodes into. It lives in memory only and keeps,
// for each record, the newest value MAC and the version that wrote it.
type fillStore struct {
	version uint64
	hash    [128]byte
	macs    map[string]filledRow
}

func newFillStore() *fillStore { return &fillStore{macs: map[string]filledRow{}} }

func (m *fillStore) PutAppStateVersion(_ context.Context, _ string, version uint64, hash [128]byte) error {
	m.version, m.hash = version, hash
	return nil
}

func (m *fillStore) GetAppStateVersion(context.Context, string) (uint64, [128]byte, error) {
	return m.version, m.hash, nil
}

func (m *fillStore) DeleteAppStateVersion(context.Context, string) error {
	m.version, m.hash, m.macs = 0, [128]byte{}, map[string]filledRow{}
	return nil
}

func (m *fillStore) PutAppStateMutationMACs(_ context.Context, _ string, version uint64, mutations []store.AppStateMutationMAC) error {
	for _, mut := range mutations {
		m.macs[string(mut.IndexMAC)] = filledRow{IndexMAC: bytes.Clone(mut.IndexMAC), ValueMAC: bytes.Clone(mut.ValueMAC), Version: version}
	}
	return nil
}

func (m *fillStore) DeleteAppStateMutationMACs(_ context.Context, _ string, indexMACs [][]byte) error {
	for _, im := range indexMACs {
		delete(m.macs, string(im))
	}
	return nil
}

func (m *fillStore) GetAppStateMutationMAC(_ context.Context, _ string, indexMAC []byte) ([]byte, error) {
	return m.macs[string(indexMAC)].ValueMAC, nil
}

// rows lists the kept MAC rows by version and then by record, so the store writes go in a
// steady order.
func (m *fillStore) rows() []filledRow {
	rows := make([]filledRow, 0, len(m.macs))
	for _, r := range m.macs {
		rows = append(rows, r)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Version != rows[j].Version {
			return rows[i].Version < rows[j].Version
		}
		return bytes.Compare(rows[i].IndexMAC, rows[j].IndexMAC) < 0
	})
	return rows
}

// FillDeps are what a fill needs from the daemon, so a test can give fakes.
type FillDeps struct {
	Fetch fetchPatches
	Keys  store.AppStateSyncKeyStore
	// Own is whatsmeow's own fetch, for a snapshot whatsmeow can verify.
	Own   func(context.Context, appstate.WAPatchName) error
	Store store.AppStateStore
	// Txn runs fn in one database transaction; every store call inside uses the ctx it gets.
	Txn func(context.Context, func(context.Context) error) error
}

// FillCollection fetches the server copy, walks it in memory, and then either lets whatsmeow
// fetch it (a snapshot that verifies) or writes the result itself. Nothing is written unless the
// whole walk worked.
func FillCollection(ctx context.Context, name appstate.WAPatchName, d FillDeps) error {
	list, err := collectServerCopy(ctx, name, d.Fetch)
	if err != nil {
		return err
	}
	f, err := fillFromServerCopy(ctx, name, list, d.Keys)
	if err != nil {
		return err
	}
	if f.Verified {
		if err := d.Own(ctx, name); err != nil {
			if errors.Is(err, whatsmeow.ErrAppStateRateLimited) {
				return ErrFillRateLimited
			}
			return ErrFillFetch
		}
		return nil
	}
	return writeFill(ctx, d.Store, d.Txn, name, f)
}

// writeFill stores a fill in one transaction, so a crash or a failed call leaves the collection
// empty and the next run can fill again. The version row goes first because the MAC rows point
// to it in the database. The version is read again inside, since whatsmeow may have filled the
// collection while the fill fetched.
func writeFill(ctx context.Context, st store.AppStateStore, txn func(context.Context, func(context.Context) error) error, name appstate.WAPatchName, f filled) error {
	err := txn(ctx, func(ctx context.Context) error {
		v, _, err := st.GetAppStateVersion(ctx, string(name))
		if err != nil {
			return ErrFillStore
		}
		if v != 0 {
			return ErrFillNoLongerEmpty
		}
		if err := st.PutAppStateVersion(ctx, string(name), f.Version, f.Hash); err != nil {
			return ErrFillStore
		}
		// The rows are sorted by version, so each run of one version is one call.
		for start := 0; start < len(f.Rows); {
			end := start
			macs := []store.AppStateMutationMAC{}
			for end < len(f.Rows) && f.Rows[end].Version == f.Rows[start].Version {
				macs = append(macs, store.AppStateMutationMAC{IndexMAC: f.Rows[end].IndexMAC, ValueMAC: f.Rows[end].ValueMAC})
				end++
			}
			if err := st.PutAppStateMutationMACs(ctx, string(name), f.Rows[start].Version, macs); err != nil {
				return ErrFillStore
			}
			start = end
		}
		return nil
	})
	if err != nil && !errors.Is(err, ErrFillNoLongerEmpty) {
		return ErrFillStore
	}
	return err
}

// FillMarks keeps, for this daemon run and in memory only, which collections a fill already
// failed for, so a broken server copy is not fetched on every write. Its lock is never held
// across a fill or any other lock.
type FillMarks struct {
	mu     sync.Mutex
	failed map[appstate.WAPatchName]bool
}

func NewFillMarks() *FillMarks { return &FillMarks{failed: map[appstate.WAPatchName]bool{}} }

// Once runs fill unless a fill of name failed earlier in this run. A fill cut short because
// the request's time ran out says nothing about the server copy, so it sets no mark.
func (m *FillMarks) Once(ctx context.Context, name appstate.WAPatchName, fill func(context.Context) error) error {
	m.mu.Lock()
	failed := m.failed[name]
	m.mu.Unlock()
	if failed {
		return ErrFillTriedBefore
	}
	err := fill(ctx)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ErrFillTimedOut
	}
	m.mu.Lock()
	m.failed[name] = true
	m.mu.Unlock()
	return err
}
