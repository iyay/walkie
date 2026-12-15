package wsops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"walkie/internal/parking"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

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

// goneBackups lists the backup folders a drop of gone groups wrote.
func goneBackups(t *testing.T, dir string) []string {
	t.Helper()
	found, _ := filepath.Glob(filepath.Join(dir, "backup-*-gone"))
	return found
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

func TestDropGoneGroupsDropsOnlyFromATrustedList(t *testing.T) {
	ctx := context.Background()

	// A trusted list without p1: p1 is backed up, then leaves the parked list.
	dir := parkedState(t)
	DropGoneGroups(ctx, dirWA{joined: map[string]string{"p2@g.us": "free"}}, dir)
	if ids := parkedIDs(t, dir); len(ids) != 1 || ids[0] != "p2@g.us" {
		t.Fatalf("parked after a drop: %v", ids)
	}
	backups := goneBackups(t, dir)
	if len(backups) != 1 {
		t.Fatalf("backups %v", backups)
	}
	if _, err := os.Stat(filepath.Join(backups[0], parking.ParkedGroupsFile)); err != nil {
		t.Fatalf("the parked list was not backed up: %v", err)
	}

	// Every group still joined: nothing changes and no backup is written.
	dir = parkedState(t)
	DropGoneGroups(ctx, dirWA{joined: map[string]string{"p1@g.us": "a", "p2@g.us": "b"}}, dir)
	if ids := parkedIDs(t, dir); len(ids) != 2 || len(goneBackups(t, dir)) != 0 {
		t.Fatalf("all joined: parked %v, backups %v", ids, goneBackups(t, dir))
	}

	// A list that cannot be trusted drops nothing: one with none of the recorded groups, a read
	// that fails, and a connection that cannot list groups.
	for _, wa := range []whatsapp.Service{
		dirWA{joined: map[string]string{"other@g.us": "x"}},
		dirWA{joinedErr: errors.New("offline")},
		bareWA{},
	} {
		dir = parkedState(t)
		DropGoneGroups(ctx, wa, dir)
		if ids := parkedIDs(t, dir); len(ids) != 2 || len(goneBackups(t, dir)) != 0 {
			t.Fatalf("%T: parked %v, backups %v", wa, ids, goneBackups(t, dir))
		}
	}

	// A drop that starts while another runs waits for it, then still drops.
	dir = parkedState(t)
	waitsForLock(t, &dropGoneMu, func() { DropGoneGroups(ctx, dirWA{joined: map[string]string{"p2@g.us": "free"}}, dir) })
	if ids := parkedIDs(t, dir); len(ids) != 1 {
		t.Fatalf("parked after a waiting drop: %v", ids)
	}
}

func TestAfterConnectDropsGoneGroupsOnlyWhenWhatsAppCanList(t *testing.T) {
	dir := parkedState(t)
	AfterConnect(dirWA{joined: map[string]string{"p2@g.us": "free"}}, dir)
	if ids := parkedIDs(t, dir); len(ids) != 1 || ids[0] != "p2@g.us" {
		t.Fatalf("parked after a connect: %v", ids)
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
}
