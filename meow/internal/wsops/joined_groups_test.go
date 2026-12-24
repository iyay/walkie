package wsops

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"walkie/internal/parking"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

// bareWA has none of the methods the group directory funcs look for.
type bareWA struct{ whatsapp.Service }

// parkedState is a state folder with two free parked groups, p1 and p2.
func parkedState(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	list := []workspaces.ParkedGroup{{ID: "p1@g.us", Number: 1, Parked: time.Now()}, {ID: "p2@g.us", Number: 2, Parked: time.Now()}}
	if err := parking.SaveParked(dir, list); err != nil {
		t.Fatal(err)
	}
	return dir
}

// parkedIDs lists the ids left in the parked list.
func parkedIDs(t *testing.T, dir string) []string {
	t.Helper()
	list, err := parking.LoadParked(dir)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, g := range list {
		ids = append(ids, g.ID)
	}
	return ids
}

// waitsForLock says whether run waits while mu is held, and finishes once it is let go.
func waitsForLock(t *testing.T, mu *sync.Mutex, run func()) {
	t.Helper()
	mu.Lock()
	done := make(chan struct{})
	go func() {
		run()
		close(done)
	}()
	select {
	case <-done:
		mu.Unlock()
		t.Fatal("a second call ran while the first held the lock")
	case <-time.After(50 * time.Millisecond):
	}
	mu.Unlock()
	<-done
}

func TestAfterConnectDropsGoneGroupsOnlyWhenWhatsAppCanList(t *testing.T) {
	dir := parkedState(t)
	AfterConnect(dirWA{joined: map[string]string{"p2@g.us": "free"}}, dir)
	if ids := parkedIDs(t, dir); len(ids) != 1 || ids[0] != "p2@g.us" {
		t.Fatalf("parked after a connect: %v", ids)
	}
	// The list was copied before the gone group left it.
	copies, _ := filepath.Glob(filepath.Join(dir, "backup-*-gone", parking.ParkedGroupsFile))
	if len(copies) != 1 {
		t.Fatalf("copies of the parked list: %v", copies)
	}
	for _, wa := range []whatsapp.Service{dirWA{joinedErr: errors.New("offline")}, bareWA{}} {
		dir = parkedState(t)
		AfterConnect(wa, dir)
		if ids := parkedIDs(t, dir); len(ids) != 2 {
			t.Fatalf("%T: parked %v", wa, ids)
		}
	}

	// A repair pass that starts while another runs waits for it.
	dir = parkedState(t)
	waitsForLock(t, &afterConnectMu, func() { AfterConnect(dirWA{joined: map[string]string{"p2@g.us": "free"}}, dir) })
	if ids := parkedIDs(t, dir); len(ids) != 1 {
		t.Fatalf("parked after a waiting repair pass: %v", ids)
	}

	// A drop of gone groups waits for the one that runs, such as one a delete event began.
	dir = parkedState(t)
	waitsForLock(t, &dropGoneMu, func() { AfterConnect(dirWA{joined: map[string]string{"p2@g.us": "free"}}, dir) })
}
