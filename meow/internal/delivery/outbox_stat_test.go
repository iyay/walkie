package delivery

import (
	"os"
	"path/filepath"
	"testing"
)

// Only an item that is really gone counts as gone. A folder that cannot be read must not look
// like a sent item, or the loop would skip it and ask again at once, over and over.
func TestOnlyAMissingItemCountsAsGone(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder, so the unreadable case cannot be made")
	}
	dir := t.TempDir()
	o := NewOutbox(dir)
	kept := queueText(t, o, outboxGroup, "A1", "a")
	gone := queueText(t, o, outboxGroup, "A2", "b")
	if err := o.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if !o.Has(kept) {
		t.Fatal("an item that waits reads as gone")
	}
	if o.Has(gone) {
		t.Fatal("a removed item reads as there")
	}
	group := filepath.Join(dir, "outbox", outboxGroup)
	if err := os.Chmod(group, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(group, 0o700) })
	if !o.Has(kept) {
		t.Fatal("an item whose folder cannot be read reads as gone")
	}
}
