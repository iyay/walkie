package whatsapp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/appstate/lthash"
	"go.mau.fi/whatsmeow/proto/waServerSync"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

// fillKit builds a fake server copy of one collection, signed with one app state key.
type fillKit struct {
	t     *testing.T
	keyID []byte
	keys  *memKeyStore
	proc  *appstate.Processor
}

func newFillKit(t *testing.T) *fillKit {
	keyID := []byte{3, 4}
	keys := &memKeyStore{keys: map[string]store.AppStateSyncKey{
		string(keyID): {Data: bytes.Repeat([]byte{9}, 32)},
	}}
	proc := appstate.NewProcessor(&store.Device{AppStateKeys: keys, AppState: newMemAppStateStore()}, waLog.Noop)
	return &fillKit{t: t, keyID: keyID, keys: keys, proc: proc}
}

// encode builds one patch that unarchives each chat, made on top of state, with the version
// the server would give it.
func (k *fillKit) encode(state appstate.HashState, chats ...int) *waServerSync.SyncdPatch {
	k.t.Helper()
	info := appstate.PatchInfo{Type: appstate.WAPatchRegularLow}
	for _, c := range chats {
		one := appstate.BuildArchive(types.NewJID(strconv.Itoa(c), types.GroupServer), false, time.Time{}, nil)
		info.Mutations = append(info.Mutations, one.Mutations...)
	}
	raw, err := k.proc.EncodePatch(context.Background(), k.keyID, state, info)
	if err != nil {
		k.t.Fatal(err)
	}
	var patch waServerSync.SyncdPatch
	if err := proto.Unmarshal(raw, &patch); err != nil {
		k.t.Fatal(err)
	}
	patch.Version = &waServerSync.SyncdVersion{Version: proto.Uint64(state.Version + 1)}
	return &patch
}

// serverCopy is a snapshot at version snap with one record per chat in records, then one
// patch per entry of patches, each setting that chat. Its snapshot MAC is wrong on purpose,
// like the server copies of 2026-11-26. It also gives the hash and the rows a fill must end with.
func (k *fillKit) serverCopy(snap uint64, records []int, patches []int) (*appstate.PatchList, filled) {
	k.t.Helper()
	var hash [128]byte
	latest := map[string]filledRow{}
	add := func(rec *waServerSync.SyncdRecord, version uint64) {
		index := rec.GetIndex().GetBlob()
		blob := rec.GetValue().GetBlob()
		value := blob[len(blob)-32:]
		var old [][]byte
		if prev, ok := latest[string(index)]; ok {
			old = [][]byte{prev.ValueMAC}
		}
		lthash.WAPatchIntegrity.SubtractThenAddInPlace(hash[:], old, [][]byte{value})
		latest[string(index)] = filledRow{IndexMAC: index, ValueMAC: value, Version: version}
	}

	ss := &waServerSync.SyncdSnapshot{
		Version: &waServerSync.SyncdVersion{Version: proto.Uint64(snap)},
		Mac:     bytes.Repeat([]byte{0xab}, 32),
		KeyID:   &waServerSync.KeyId{ID: k.keyID},
	}
	if len(records) > 0 {
		for _, m := range k.encode(appstate.HashState{}, records...).GetMutations() {
			ss.Records = append(ss.Records, m.GetRecord())
			add(m.GetRecord(), snap)
		}
	}
	list := &appstate.PatchList{Name: appstate.WAPatchRegularLow, Snapshot: ss}
	state := appstate.HashState{Version: snap, Hash: hash}
	for _, chat := range patches {
		p := k.encode(state, chat)
		list.Patches = append(list.Patches, p)
		for _, m := range p.GetMutations() {
			add(m.GetRecord(), state.Version+1)
		}
		state = appstate.HashState{Version: state.Version + 1, Hash: hash}
	}

	want := filled{Version: state.Version, Hash: hash}
	for _, row := range latest {
		want.Rows = append(want.Rows, row)
	}
	sortRows(want.Rows)
	return list, want
}

func sortRows(rows []filledRow) {
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Version != rows[j].Version {
			return rows[i].Version < rows[j].Version
		}
		return bytes.Compare(rows[i].IndexMAC, rows[j].IndexMAC) < 0
	})
}

func sameFilled(a, b filled) bool {
	if a.Verified != b.Verified || a.Version != b.Version || a.Hash != b.Hash || len(a.Rows) != len(b.Rows) {
		return false
	}
	for i := range a.Rows {
		x, y := a.Rows[i], b.Rows[i]
		if x.Version != y.Version || !bytes.Equal(x.IndexMAC, y.IndexMAC) || !bytes.Equal(x.ValueMAC, y.ValueMAC) {
			return false
		}
	}
	return true
}

// TestFillFromServerCopy checks the walk over a server copy: the snapshot is taken without its
// hash check, every patch after it keeps all of its checks, and any refusal gives no rows.
func TestFillFromServerCopy(t *testing.T) {
	for _, c := range []struct {
		name    string
		snap    uint64
		records []int
		patches []int
		ask     appstate.WAPatchName
		emptyKS bool
		change  func(k *fillKit, list *appstate.PatchList, end filled)
		wantErr error
	}{
		{name: "snapshot alone with a mismatching snapshot MAC", snap: 7, records: []int{1, 2, 3}},
		{name: "snapshot then patches", snap: 7, records: []int{1, 2}, patches: []int{3, 4, 5}},
		{name: "a patch sets a chat the snapshot holds", snap: 7, records: []int{1, 2}, patches: []int{1, 3}},
		{name: "no snapshot", snap: 7, records: []int{1}, patches: []int{2},
			change: func(_ *fillKit, l *appstate.PatchList, _ filled) { l.Snapshot = nil }, wantErr: errFillNoSnapshot},
		{name: "snapshot with zero records", snap: 7, wantErr: errFillEmptySnapshot},
		{name: "snapshot version 0", snap: 0, records: []int{1}, wantErr: errFillSnapshotVersionZero},
		{name: "list for another collection", snap: 7, records: []int{1}, ask: appstate.WAPatchRegularHigh, wantErr: errFillOtherCollection},
		{name: "broken patch MAC", snap: 7, records: []int{1}, patches: []int{2, 3},
			change:  func(_ *fillKit, l *appstate.PatchList, _ filled) { l.Patches[1].PatchMAC[0] ^= 0xff },
			wantErr: ErrFillPatchRefused},
		{name: "patch skips a version", snap: 7, records: []int{1}, patches: []int{2},
			change: func(k *fillKit, l *appstate.PatchList, end filled) {
				// Made on the state one version on, so its snapshot MAC fits the skipped version
				// and only the version gap is wrong.
				l.Patches = append(l.Patches, k.encode(appstate.HashState{Version: end.Version + 1, Hash: end.Hash}, 9))
			},
			wantErr: ErrFillPatchRefused},
		{name: "patch content that does not match its value MAC", snap: 7, records: []int{1}, patches: []int{2},
			change: func(_ *fillKit, l *appstate.PatchList, _ filled) {
				l.Patches[0].GetMutations()[0].GetRecord().GetValue().Blob[20] ^= 0xff
			},
			wantErr: ErrFillPatchRefused},
		{name: "key of the snapshot is missing", snap: 7, records: []int{1}, emptyKS: true, wantErr: ErrFillKeyMissing},
		{name: "key of a patch is missing", snap: 7, records: []int{1}, patches: []int{2},
			change: func(_ *fillKit, l *appstate.PatchList, _ filled) {
				l.Patches[0].KeyID = &waServerSync.KeyId{ID: []byte{8, 8}}
			},
			wantErr: ErrFillKeyMissing},
		// whatsmeow cuts a value MAC, an IV and at least one block from each value blob. A
		// shorter blob made it panic, which took the whole daemon down.
		{name: "a 20 byte value blob in the snapshot", snap: 7, records: []int{1, 2},
			change:  func(_ *fillKit, l *appstate.PatchList, _ filled) { cutBlob(l.Snapshot.Records[1], 20) },
			wantErr: ErrFillPatchRefused},
		{name: "a 40 byte value blob in the snapshot", snap: 7, records: []int{1, 2},
			change:  func(_ *fillKit, l *appstate.PatchList, _ filled) { cutBlob(l.Snapshot.Records[1], 40) },
			wantErr: ErrFillPatchRefused},
		// With no keys whatsmeow would stop at the missing key. The short blob is refused first,
		// so this row fails if only the panic catch stands in for the length check.
		{name: "a 40 byte value blob is refused before any key is read", snap: 7, records: []int{1, 2}, emptyKS: true,
			change:  func(_ *fillKit, l *appstate.PatchList, _ filled) { cutBlob(l.Snapshot.Records[1], 40) },
			wantErr: ErrFillPatchRefused},
		{name: "a 20 byte value blob in a patch", snap: 7, records: []int{1}, patches: []int{2},
			change: func(_ *fillKit, l *appstate.PatchList, _ filled) {
				cutBlob(l.Patches[0].GetMutations()[0].GetRecord(), 20)
			},
			wantErr: ErrFillPatchRefused},
	} {
		t.Run(c.name, func(t *testing.T) {
			k := newFillKit(t)
			list, want := k.serverCopy(c.snap, c.records, c.patches)
			if c.change != nil {
				c.change(k, list, want)
			}
			ask := c.ask
			if ask == "" {
				ask = appstate.WAPatchRegularLow
			}
			var keys store.AppStateSyncKeyStore = k.keys
			if c.emptyKS {
				keys = &memKeyStore{keys: map[string]store.AppStateSyncKey{}}
			}
			got, err := fillFromServerCopy(context.Background(), ask, list, keys)
			if c.wantErr != nil {
				// The error is one of the fixed ones, so its text holds no key id from whatsmeow.
				if err != c.wantErr {
					t.Fatalf("error = %v, want %v", err, c.wantErr)
				}
				if got.Verified || got.Version != 0 || got.Hash != ([128]byte{}) || len(got.Rows) != 0 {
					t.Fatalf("a refused fill gave v%d with %d rows, want nothing", got.Version, len(got.Rows))
				}
				return
			}
			if err != nil {
				t.Fatalf("fill refused: %v", err)
			}
			sortRows(got.Rows)
			if !sameFilled(got, want) {
				t.Fatalf("got v%d with %d rows, want v%d with %d rows and the hash of the records", got.Version, len(got.Rows), want.Version, len(want.Rows))
			}
		})
	}
}

// cutBlob keeps only the first n bytes of a record's value blob.
func cutBlob(rec *waServerSync.SyncdRecord, n int) {
	rec.GetValue().Blob = rec.GetValue().GetBlob()[:n]
}

// panicKeyStore panics on every key read. No record shape gets past the length check and
// still makes whatsmeow panic, so this stands in for anything else that might.
type panicKeyStore struct{ *memKeyStore }

func (panicKeyStore) GetAppStateSyncKey(context.Context, []byte) (*store.AppStateSyncKey, error) {
	panic("key store broke")
}

// A panic anywhere inside the in-memory fill comes back as a refusal, so it cannot take the
// daemon down.
func TestFillFromServerCopyTurnsAPanicIntoARefusal(t *testing.T) {
	k := newFillKit(t)
	list, _ := k.serverCopy(7, []int{1, 2}, []int{3})
	got, err := fillFromServerCopy(context.Background(), appstate.WAPatchRegularLow, list, panicKeyStore{k.keys})
	if err != ErrFillPatchRefused || !sameFilled(got, filled{}) {
		t.Fatalf("a panic in the fill: verified %v, v%d, %d rows, error %v; want patch refused and nothing", got.Verified, got.Version, len(got.Rows), err)
	}
}

// TestFillFromServerCopyPages checks that the pages of a server copy are joined in order, that
// a server which keeps saying "more" is stopped with an error, never cut short in silence, and
// that a failed fetch is named by a fixed word.
func TestFillFromServerCopyPages(t *testing.T) {
	const snap = 10
	pager := func(pages int, name appstate.WAPatchName, fail error) (fetchPatches, *[]string) {
		var calls []string
		return func(_ context.Context, n appstate.WAPatchName, from uint64, snapshot bool) (*appstate.PatchList, error) {
			calls = append(calls, strconv.FormatUint(from, 10)+" "+strconv.FormatBool(snapshot))
			page := len(calls)
			if fail != nil && page == 2 {
				return nil, fail
			}
			list := &appstate.PatchList{Name: n, HasMorePatches: page < pages}
			if page == 1 {
				list.Snapshot = &waServerSync.SyncdSnapshot{Version: &waServerSync.SyncdVersion{Version: proto.Uint64(snap)}}
			} else if name != "" {
				list.Name = name
			}
			// Two patches a page, so the next page starts after the last one of this page.
			for i := range 2 {
				v := uint64(snap + (page-1)*2 + i + 1)
				list.Patches = append(list.Patches, &waServerSync.SyncdPatch{Version: &waServerSync.SyncdVersion{Version: proto.Uint64(v)}})
			}
			return list, nil
		}, &calls
	}

	t.Run("50 pages are joined in order", func(t *testing.T) {
		fetch, calls := pager(50, "", nil)
		list, err := collectServerCopy(context.Background(), appstate.WAPatchRegularLow, fetch)
		if err != nil {
			t.Fatal(err)
		}
		if len(*calls) != 50 || (*calls)[0] != "0 true" || (*calls)[1] != "12 false" || (*calls)[49] != "108 false" {
			t.Fatalf("calls = %d, first %q, second %q", len(*calls), (*calls)[0], (*calls)[1])
		}
		if list.Snapshot == nil || len(list.Patches) != 100 || list.HasMorePatches {
			t.Fatalf("joined list has %d patches, more %v", len(list.Patches), list.HasMorePatches)
		}
		for i, p := range list.Patches {
			if p.GetVersion().GetVersion() != uint64(snap+i+1) {
				t.Fatalf("patch %d has v%d, want v%d", i, p.GetVersion().GetVersion(), snap+i+1)
			}
		}
	})
	for _, c := range []struct {
		name    string
		pages   int
		other   appstate.WAPatchName
		fail    error
		wantErr error
	}{
		{name: "51 pages are an error", pages: 51, wantErr: errFillTooManyPages},
		{name: "a later page for another collection", pages: 3, other: appstate.WAPatchRegularHigh, wantErr: errFillOtherCollection},
		{name: "a fetch that fails", pages: 3, fail: errors.New("server said no to 12345@g.us"), wantErr: ErrFillFetch},
		{name: "a fetch the server rate limits", pages: 3, fail: &whatsmeow.IQError{Code: 429}, wantErr: ErrFillRateLimited},
	} {
		t.Run(c.name, func(t *testing.T) {
			fetch, _ := pager(c.pages, c.other, c.fail)
			list, err := collectServerCopy(context.Background(), appstate.WAPatchRegularLow, fetch)
			if err != c.wantErr || list != nil {
				t.Fatalf("got list %v, error %v, want no list and %v", list != nil, err, c.wantErr)
			}
		})
	}
}

// validCopy is a server copy whose snapshot MAC fits its records, the kind whatsmeow takes by
// itself. It is the first patch made on an empty state, turned into a snapshot at version 1.
func (k *fillKit) validCopy(chats ...int) *appstate.PatchList {
	k.t.Helper()
	p := k.encode(appstate.HashState{}, chats...)
	ss := &waServerSync.SyncdSnapshot{
		Version: &waServerSync.SyncdVersion{Version: proto.Uint64(1)},
		Mac:     p.GetSnapshotMAC(),
		KeyID:   &waServerSync.KeyId{ID: k.keyID},
	}
	for _, m := range p.GetMutations() {
		ss.Records = append(ss.Records, m.GetRecord())
	}
	return &appstate.PatchList{Name: appstate.WAPatchRegularLow, Snapshot: ss}
}

// A snapshot that passes the strict check is left to whatsmeow's own fetch: the fill gives no
// rows of its own. Only a mismatching hash lets the fill go on without the check; any other
// failure of the strict check is a refusal.
func TestFillFromServerCopyLeavesAVerifiedSnapshotToWhatsmeow(t *testing.T) {
	k := newFillKit(t)
	got, err := fillFromServerCopy(context.Background(), appstate.WAPatchRegularLow, k.validCopy(1, 2), k.keys)
	if err != nil || !sameFilled(got, filled{Verified: true}) {
		t.Fatalf("valid snapshot: verified %v, v%d, %d rows, error %v; want verified and nothing else", got.Verified, got.Version, len(got.Rows), err)
	}

	broken := k.validCopy(1, 2)
	broken.Snapshot.Records[0].GetValue().Blob[20] ^= 0xff
	got, err = fillFromServerCopy(context.Background(), appstate.WAPatchRegularLow, broken, k.keys)
	if err != ErrFillPatchRefused || !sameFilled(got, filled{}) {
		t.Fatalf("a record that fails its content MAC: verified %v, %d rows, error %v", got.Verified, len(got.Rows), err)
	}
}

// txnKey marks the context a fake transaction hands to its function, so the test can see that
// every store call runs inside it.
type txnKey struct{}

// recordingStore is an in-memory app state store that notes each call, can fail one kind of
// call, and notes any call made outside the fake transaction.
type recordingStore struct {
	*memAppStateStore
	calls   []string
	failOn  string
	readErr error
}

func (r *recordingStore) note(ctx context.Context, call string) error {
	if ctx.Value(txnKey{}) == nil {
		call += " outside the transaction"
	}
	r.calls = append(r.calls, call)
	if r.failOn != "" && strings.HasPrefix(call, r.failOn) {
		return errors.New("disk full")
	}
	return nil
}

func (r *recordingStore) GetAppStateVersion(ctx context.Context, name string) (uint64, [128]byte, error) {
	if err := r.note(ctx, "get"); err != nil {
		return 0, [128]byte{}, err
	}
	if r.readErr != nil {
		return 0, [128]byte{}, r.readErr
	}
	return r.memAppStateStore.GetAppStateVersion(ctx, name)
}

func (r *recordingStore) PutAppStateVersion(ctx context.Context, name string, version uint64, hash [128]byte) error {
	if err := r.note(ctx, "put version "+strconv.FormatUint(version, 10)); err != nil {
		return err
	}
	return r.memAppStateStore.PutAppStateVersion(ctx, name, version, hash)
}

func (r *recordingStore) PutAppStateMutationMACs(ctx context.Context, name string, version uint64, macs []store.AppStateMutationMAC) error {
	if err := r.note(ctx, "put macs v"+strconv.FormatUint(version, 10)+" x"+strconv.Itoa(len(macs))); err != nil {
		return err
	}
	return r.memAppStateStore.PutAppStateMutationMACs(ctx, name, version, macs)
}

// fakeTxn runs fn the way a database transaction does: on an error, everything fn wrote is
// put back as it was.
func fakeTxn(st *recordingStore) func(context.Context, func(context.Context) error) error {
	return func(ctx context.Context, fn func(context.Context) error) error {
		versions, macs := map[string]appstate.HashState{}, map[string][]byte{}
		for k, v := range st.versions {
			versions[k] = v
		}
		for k, v := range st.macs {
			macs[k] = v
		}
		err := fn(context.WithValue(ctx, txnKey{}, true))
		if err != nil {
			st.versions, st.macs = versions, macs
		}
		return err
	}
}

// The fill writes in one transaction: it reads the version again, writes the version with its
// hash, then the MAC rows of each version. A collection that is no longer empty, or any failed
// store call, leaves the store as it was.
func TestFillFromServerCopyWritesInOneTransaction(t *testing.T) {
	name := string(appstate.WAPatchRegularLow)
	result := filled{Version: 9, Hash: [128]byte{5}, Rows: []filledRow{
		{IndexMAC: bytes.Repeat([]byte{1}, 32), ValueMAC: bytes.Repeat([]byte{2}, 32), Version: 7},
		{IndexMAC: bytes.Repeat([]byte{3}, 32), ValueMAC: bytes.Repeat([]byte{4}, 32), Version: 7},
		{IndexMAC: bytes.Repeat([]byte{5}, 32), ValueMAC: bytes.Repeat([]byte{6}, 32), Version: 9},
	}}
	for _, c := range []struct {
		name      string
		before    uint64
		failOn    string
		readErr   error
		txnErr    error
		wantErr   error
		wantCalls string
	}{
		{name: "an empty collection is written", wantCalls: "get; put version 9; put macs v7 x2; put macs v9 x1"},
		{name: "a collection filled meanwhile is left alone", before: 5, wantErr: ErrFillNoLongerEmpty, wantCalls: "get"},
		{name: "a version that cannot be read", readErr: errors.New("invalid saved app state version 0"), wantErr: ErrFillStore, wantCalls: "get"},
		{name: "a failed version write", failOn: "put version", wantErr: ErrFillStore, wantCalls: "get; put version 9"},
		{name: "a failed MAC write", failOn: "put macs v9", wantErr: ErrFillStore, wantCalls: "get; put version 9; put macs v7 x2; put macs v9 x1"},
		{name: "a transaction that cannot commit", txnErr: errors.New("database is locked"), wantErr: ErrFillStore, wantCalls: "get; put version 9; put macs v7 x2; put macs v9 x1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := &recordingStore{memAppStateStore: newMemAppStateStore(), failOn: c.failOn, readErr: c.readErr}
			if c.before > 0 {
				st.versions[name] = appstate.HashState{Version: c.before, Hash: [128]byte{8}}
			}
			txn := fakeTxn(st)
			if c.txnErr != nil {
				inner := txn
				txn = func(ctx context.Context, fn func(context.Context) error) error {
					// The writes ran, then the commit failed, so the database drops them all.
					_ = inner(ctx, func(ctx context.Context) error {
						if err := fn(ctx); err != nil {
							return err
						}
						return c.txnErr
					})
					return c.txnErr
				}
			}
			err := writeFill(context.Background(), st, txn, appstate.WAPatchRegularLow, result)
			if err != c.wantErr {
				t.Fatalf("error = %v, want %v", err, c.wantErr)
			}
			if got := strings.Join(st.calls, "; "); got != c.wantCalls {
				t.Fatalf("calls = %q, want %q", got, c.wantCalls)
			}
			v, h, _ := st.memAppStateStore.GetAppStateVersion(context.Background(), name)
			mac, _ := st.memAppStateStore.GetAppStateMutationMAC(context.Background(), name, result.Rows[2].IndexMAC)
			if c.wantErr == nil {
				if v != 9 || h != result.Hash || !bytes.Equal(mac, result.Rows[2].ValueMAC) {
					t.Fatalf("store holds v%d, row %x", v, mac)
				}
				return
			}
			if v != c.before || mac != nil || len(st.macs) != 0 {
				t.Fatalf("a failed write left v%d and %d rows, want v%d and none", v, len(st.macs), c.before)
			}
		})
	}
}

// The whole fill: a copy with a mismatching snapshot is written by walkie, a copy whatsmeow can
// verify is fetched by whatsmeow itself, and a refused copy touches nothing.
func TestFillFromServerCopyRunsTheWholeFill(t *testing.T) {
	name := appstate.WAPatchRegularLow
	for _, c := range []struct {
		name     string
		valid    bool
		empty    bool
		ownErr   error
		wantErr  error
		wantOwn  int
		wantRows bool
	}{
		{name: "a mismatching snapshot is written by walkie", wantRows: true},
		{name: "a valid snapshot is fetched by whatsmeow", valid: true, wantOwn: 1},
		{name: "whatsmeow's fetch is rate limited", valid: true, ownErr: fmt.Errorf("%w: not until later", whatsmeow.ErrAppStateRateLimited), wantErr: ErrFillRateLimited, wantOwn: 1},
		{name: "whatsmeow's fetch fails", valid: true, ownErr: errors.New("failed to verify patch v3 with key 0304"), wantErr: ErrFillFetch, wantOwn: 1},
		{name: "a refused copy touches nothing", empty: true, wantErr: errFillEmptySnapshot},
	} {
		t.Run(c.name, func(t *testing.T) {
			k := newFillKit(t)
			var list *appstate.PatchList
			switch {
			case c.valid:
				list = k.validCopy(1, 2)
			case c.empty:
				list, _ = k.serverCopy(7, nil, nil)
			default:
				list, _ = k.serverCopy(7, []int{1, 2}, []int{3})
			}
			st := &recordingStore{memAppStateStore: newMemAppStateStore()}
			own := 0
			err := FillCollection(context.Background(), name, FillDeps{
				Fetch: func(context.Context, appstate.WAPatchName, uint64, bool) (*appstate.PatchList, error) {
					return list, nil
				},
				Keys:  k.keys,
				Own:   func(context.Context, appstate.WAPatchName) error { own++; return c.ownErr },
				Store: st,
				Txn:   fakeTxn(st),
			})
			if err != c.wantErr || own != c.wantOwn {
				t.Fatalf("error = %v, whatsmeow fetches %d; want %v and %d", err, own, c.wantErr, c.wantOwn)
			}
			v, _, _ := st.memAppStateStore.GetAppStateVersion(context.Background(), string(name))
			if c.wantRows != (v == 8 && len(st.macs) == 3) || (!c.wantRows && (v != 0 || len(st.macs) != 0)) {
				t.Fatalf("store holds v%d with %d rows, rows wanted %v", v, len(st.macs), c.wantRows)
			}
		})
	}
}
