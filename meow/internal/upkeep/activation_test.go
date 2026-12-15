package upkeep

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDaemonNeverConnectsPastAnUnrecordedActivation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ActivationFile)
	// A record that cannot be updated must stop the daemon before it talks to WhatsApp, or
	// a later recover would restore a backup over live messages and pairing.
	os.WriteFile(path, []byte("{not json"), 0600)
	connected := false
	connect := func() error { connected = true; return nil }
	if _, err := ConnectActivated(dir, connect, nil); err == nil || !strings.Contains(err.Error(), "remove it") {
		t.Fatalf("an unrecorded activation was let through: %v", err)
	}
	if connected {
		t.Fatal("the daemon connected although the activation was not recorded")
	}
	if data, _ := os.ReadFile(path); string(data) != "{not json" {
		t.Fatalf("a failed record changed the file: %q", data)
	}

	// A good record is marked activated before the connection, and written whole.
	os.WriteFile(path, []byte(`{"v":1,"backup":"b.tar.gz"}`+"\n"), 0600)
	connect = func() error {
		state, err := ReadMigrationState(dir)
		if err != nil || !state.Activated {
			t.Fatalf("connected before the activation was recorded: %+v %v", state, err)
		}
		connected = true
		return nil
	}
	if _, err := ConnectActivated(dir, connect, nil); err != nil || !connected {
		t.Fatalf("activated connect: %v %v", err, connected)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, ActivationFile+".*")); len(leftovers) > 0 {
		t.Fatalf("the atomic write left files behind: %v", leftovers)
	}

	// With no migration recorded there is nothing to mark, and the daemon connects.
	if _, err := ConnectActivated(t.TempDir(), func() error { return nil }, nil); err != nil {
		t.Fatalf("no migration: %v", err)
	}
}

func TestActivationStaysOnlyOnceAnAccountIsPaired(t *testing.T) {
	record := `{"v":1,"from":"/old","to":"/new","backup":"b.tar.gz","at":"2026-10-28T00:00:00Z","activated":false}` + "\n"
	setup := func(t *testing.T) (string, string) {
		dir := t.TempDir()
		path := filepath.Join(dir, ActivationFile)
		if err := os.WriteFile(path, []byte(record), 0600); err != nil {
			t.Fatal(err)
		}
		return dir, path
	}
	same := func(t *testing.T, path, step string) {
		t.Helper()
		if data, _ := os.ReadFile(path); string(data) != record {
			t.Fatalf("%s: the record was not put back byte for byte: %q", step, data)
		}
		if leftovers, _ := filepath.Glob(path + ".*"); len(leftovers) > 0 {
			t.Fatalf("%s: the put-back left files behind: %v", step, leftovers)
		}
	}

	// A connect that fails never reached a paired account: the record goes back.
	dir, path := setup(t)
	if _, err := ConnectActivated(dir, func() error { return errors.New("no network") }, nil); err == nil {
		t.Fatal("a failed connect was reported as a success")
	}
	same(t, path, "connect error")

	// A daemon that ends before pairing (no login socket, an expired code, a signal) puts
	// the record back too.
	dir, path = setup(t)
	act, err := ConnectActivated(dir, func() error { return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if state, _ := ReadMigrationState(dir); !state.Activated {
		t.Fatal("the record must say activated while the daemon may touch WhatsApp")
	}
	if err := act.Release(false); err != nil {
		t.Fatalf("unpaired release: %v", err)
	}
	same(t, path, "unpaired exit")

	// A paired account keeps it activated.
	dir, _ = setup(t)
	act, err = ConnectActivated(dir, func() error { return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := act.Release(true); err != nil {
		t.Fatalf("paired release: %v", err)
	}
	if state, _ := ReadMigrationState(dir); !state.Activated {
		t.Fatal("a paired account lost its activation")
	}

	// No migration recorded: nothing is written either way.
	empty := t.TempDir()
	act, err = ConnectActivated(empty, func() error { return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := act.Release(false); err != nil {
		t.Fatalf("no record: %v", err)
	}
	if _, err := os.Stat(filepath.Join(empty, ActivationFile)); !os.IsNotExist(err) {
		t.Fatalf("a record appeared where there was none: %v", err)
	}

	// A put-back that cannot be written is an error that names the file.
	if os.Getuid() == 0 {
		t.Skip("root writes into a read-only folder")
	}
	dir, path = setup(t)
	act, err = ConnectActivated(dir, func() error { return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(dir, 0500)
	t.Cleanup(func() { os.Chmod(dir, 0700) })
	if err := act.Release(false); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("a failed put-back did not name the file: %v", err)
	}
}

func TestASignalDuringConnectPutsTheRecordBack(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ActivationFile)
	record := `{"v":1,"backup":"b.tar.gz","activated":false}` + "\n"
	os.WriteFile(path, []byte(record), 0600)
	// The handle must reach the daemon before the connection is tried: a signal can land at
	// any moment after the record is marked, and its handler needs the handle to put it back.
	var held *Activation
	// A signal right after the mark, before the dial, must find the handle too.
	hold := func(a *Activation) {
		held = a
		if data, _ := os.ReadFile(path); string(data) != record {
			t.Fatalf("the record was marked before the daemon held the handle: %q", data)
		}
	}
	connect := func() error {
		if held == nil {
			t.Fatal("connect ran before the daemon held the activation handle")
		}
		// The signal handler runs here, while the dial is still going.
		if err := held.Release(false); err != nil {
			t.Fatalf("release during connect: %v", err)
		}
		return nil
	}
	if _, err := ConnectActivated(dir, connect, hold); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != record {
		t.Fatalf("a signal during connect left the record %q", data)
	}
}
