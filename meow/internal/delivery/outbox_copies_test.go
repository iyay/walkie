package delivery

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"walkie/internal/wire"
)

func queueFileItem(t *testing.T, o *Outbox, id string, queued time.Time) OutboxItem {
	t.Helper()
	it, err := o.AddFile(OutboxItem{
		ID: id, Kind: OutboxDocument, Queued: queued,
		Req: wire.Request{Cmd: "send", To: outboxGroup, Name: id + ".txt"},
	}, []byte("bytes "+id), 1)
	if err != nil {
		t.Fatalf("AddFile %s: %v", id, err)
	}
	return it
}

func failedJSONs(t *testing.T, o *Outbox) []string {
	t.Helper()
	dir, _ := o.GroupDir(outboxGroup)
	names, err := ItemFiles(filepath.Join(dir, FailedDir))
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	return names
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestAFailedAddLeavesNoCopy(t *testing.T) {
	o := NewOutbox(t.TempDir())
	dir, _ := o.GroupDir(outboxGroup)
	// A folder where the item file should go makes the item write fail after the copy is written.
	if err := os.MkdirAll(filepath.Join(dir, "000001-F1.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := o.AddFile(OutboxItem{
		ID: "F1", Kind: OutboxDocument,
		Req: wire.Request{Cmd: "send", To: outboxGroup, Name: "F1.txt"},
	}, []byte("bytes"), 1)
	if err == nil {
		t.Fatal("the item write should have failed")
	}
	if exists(filepath.Join(dir, "000001-F1")) {
		t.Fatal("the copy folder stayed after the failed add")
	}
}

func TestTheOldestFailedItemGoesWhenTheCapIsPassed(t *testing.T) {
	o := NewOutbox(t.TempDir())
	dir, _ := o.GroupDir(outboxGroup)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < FailedKeep+1; i++ {
		id := "X" + strconv.Itoa(i)
		it := queueFileItem(t, o, id, base.Add(time.Duration(i)*time.Minute))
		if err := o.Fail(it); err != nil {
			t.Fatalf("fail %s: %v", id, err)
		}
	}
	if got := failedJSONs(t, o); len(got) != FailedKeep {
		t.Fatalf("failed/ holds %d items, want %d", len(got), FailedKeep)
	}
	failed := filepath.Join(dir, FailedDir)
	if exists(filepath.Join(failed, "000001-X0.json")) || exists(filepath.Join(failed, "000001-X0")) {
		t.Fatal("the oldest failed item or its copy stayed")
	}
	for _, keep := range []string{"000001-X1.json", "000001-X1", "000001-X50.json", "000001-X50"} {
		if !exists(filepath.Join(failed, keep)) {
			t.Fatalf("%s was dropped but is among the newest", keep)
		}
	}
}

func TestFailedItemsUnderTheCapAllStay(t *testing.T) {
	o := NewOutbox(t.TempDir())
	dir, _ := o.GroupDir(outboxGroup)
	for i := 0; i < 10; i++ {
		it := queueFileItem(t, o, "Y"+strconv.Itoa(i), time.Time{})
		if err := o.Fail(it); err != nil {
			t.Fatal(err)
		}
	}
	if got := failedJSONs(t, o); len(got) != 10 {
		t.Fatalf("failed/ holds %d items, want 10", len(got))
	}
	if !exists(filepath.Join(dir, FailedDir, "000001-Y0")) {
		t.Fatal("a copy under the cap was dropped")
	}
}
