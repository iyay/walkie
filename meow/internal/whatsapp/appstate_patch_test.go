package whatsapp

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waServerSync"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

// memAppStateStore keeps app state versions and MACs in memory, so a patch can be decoded
// without a database.
type memAppStateStore struct {
	versions map[string]appstate.HashState
	macs     map[string][]byte
}

func newMemAppStateStore() *memAppStateStore {
	return &memAppStateStore{versions: map[string]appstate.HashState{}, macs: map[string][]byte{}}
}

func (m *memAppStateStore) PutAppStateVersion(_ context.Context, name string, version uint64, hash [128]byte) error {
	m.versions[name] = appstate.HashState{Version: version, Hash: hash}
	return nil
}

func (m *memAppStateStore) GetAppStateVersion(_ context.Context, name string) (uint64, [128]byte, error) {
	s := m.versions[name]
	return s.Version, s.Hash, nil
}

func (m *memAppStateStore) DeleteAppStateVersion(_ context.Context, name string) error {
	delete(m.versions, name)
	return nil
}

func (m *memAppStateStore) PutAppStateMutationMACs(_ context.Context, name string, _ uint64, mutations []store.AppStateMutationMAC) error {
	for _, mut := range mutations {
		m.macs[name+string(mut.IndexMAC)] = mut.ValueMAC
	}
	return nil
}

func (m *memAppStateStore) DeleteAppStateMutationMACs(_ context.Context, name string, indexMACs [][]byte) error {
	for _, indexMAC := range indexMACs {
		delete(m.macs, name+string(indexMAC))
	}
	return nil
}

func (m *memAppStateStore) GetAppStateMutationMAC(_ context.Context, name string, indexMAC []byte) ([]byte, error) {
	return m.macs[name+string(indexMAC)], nil
}

// memKeyStore holds the one app state key the test uses.
type memKeyStore struct {
	keys map[string]store.AppStateSyncKey
}

func (m *memKeyStore) PutAppStateSyncKey(_ context.Context, id []byte, key store.AppStateSyncKey) error {
	m.keys[string(id)] = key
	return nil
}

func (m *memKeyStore) GetAppStateSyncKey(_ context.Context, id []byte) (*store.AppStateSyncKey, error) {
	key, ok := m.keys[string(id)]
	if !ok {
		return nil, nil
	}
	return &key, nil
}

func (m *memKeyStore) GetLatestAppStateSyncKeyID(context.Context) ([]byte, error) {
	for id := range m.keys {
		return []byte(id), nil
	}
	return nil, nil
}

func (m *memKeyStore) GetAllAppStateSyncKeys(context.Context) ([]*store.AppStateSyncKey, error) {
	all := make([]*store.AppStateSyncKey, 0, len(m.keys))
	for _, key := range m.keys {
		all = append(all, &key)
	}
	return all, nil
}

// hashOf gives a hash state filled with one byte, so two states differ in a way the
// snapshot MAC can see. A zero byte gives the empty hash of a missing local copy.
func hashOf(b byte, version uint64) appstate.HashState {
	var h [128]byte
	if b != 0 {
		copy(h[:], bytes.Repeat([]byte{b}, len(h)))
	}
	return appstate.HashState{Version: version, Hash: h}
}

// TestPatchWithAValidPatchMACIsAccepted checks that whatsmeow applies a patch whose patch MAC
// is valid even when the local hash differs, the way WhatsApp Web does. A broken patch MAC,
// a skipped version and an empty local hash must still be refused, so a missing local copy
// is never hidden.
func TestPatchWithAValidPatchMACIsAccepted(t *testing.T) {
	const n = 5
	keyID := []byte{1, 2}
	encodedOn := hashOf(0x11, n)
	for _, c := range []struct {
		name       string
		decodeFrom appstate.HashState
		breakMAC   bool
		wantErr    error
		refused    bool
	}{
		{name: "other non-empty hash at the same version", decodeFrom: hashOf(0x22, n)},
		{name: "broken patch MAC", decodeFrom: hashOf(0x22, n), breakMAC: true, refused: true},
		{name: "patch skips a version", decodeFrom: hashOf(0x22, n-1), refused: true, wantErr: appstate.ErrMismatchingLTHash},
		{name: "empty local hash above version 1", decodeFrom: hashOf(0, n), refused: true, wantErr: appstate.ErrMismatchingLTHash},
		{name: "the very state it was made on", decodeFrom: encodedOn},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			keys := &memKeyStore{keys: map[string]store.AppStateSyncKey{
				string(keyID): {Data: bytes.Repeat([]byte{7}, 32)},
			}}
			proc := appstate.NewProcessor(&store.Device{AppStateKeys: keys, AppState: newMemAppStateStore()}, waLog.Noop)

			info := appstate.BuildMute(types.NewJID("42", types.GroupServer), true, time.Hour)
			raw, err := proc.EncodePatch(ctx, keyID, encodedOn, info)
			if err != nil {
				t.Fatal(err)
			}
			// EncodePatch leaves the version out because the server fills it in on the way
			// back. Put it back the way the server does.
			var patch waServerSync.SyncdPatch
			if err := proto.Unmarshal(raw, &patch); err != nil {
				t.Fatal(err)
			}
			patch.Version = &waServerSync.SyncdVersion{Version: proto.Uint64(n + 1)}
			if c.breakMAC {
				patch.PatchMAC[0] ^= 0xff
			}

			list := &appstate.PatchList{Name: info.Type, Patches: []*waServerSync.SyncdPatch{&patch}}
			mutations, state, err := proc.DecodePatches(ctx, list, c.decodeFrom, true)
			if c.refused {
				if err == nil {
					t.Fatalf("patch was accepted at v%d, want it refused", state.Version)
				}
				if c.wantErr != nil && !errors.Is(err, c.wantErr) {
					t.Fatalf("error = %v, want %v", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("patch was refused: %v", err)
			}
			if state.Version != n+1 || len(mutations) != 1 {
				t.Fatalf("got v%d with %d mutations, want v%d with 1", state.Version, len(mutations), n+1)
			}
		})
	}
}
