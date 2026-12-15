package orderbook

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestHeldListAndTurnEndKeepEveryField(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sessions", "1"), 0o700); err != nil {
		t.Fatal(err)
	}
	items := []HeldItem{
		{OpenOrder: OpenOrder{ID: "O1", Chat: "g@g.us", Text: "first", Mark: "A1"}, Answer: "A1", AnswerChat: "g@g.us"},
		{OpenOrder: OpenOrder{ID: "R1", Chat: "a@g.us", Kind: "reaction", Target: "M1"}, Answer: "A1", AnswerChat: "g@g.us"},
	}
	if err := WriteHeld(dir, 1, items); err != nil {
		t.Fatal(err)
	}
	if got := ReadHeld(dir, 1); !slices.Equal(got, items) {
		t.Fatalf("held %+v, want %+v", got, items)
	}
	at := time.Date(2026, 12, 12, 22, 0, 0, 0, time.UTC)
	rec := TurnEnd{SessionID: "claude-1", HarnessPID: `{"pid":42,"start":7}`, At: at}
	if err := WriteTurnEnd(dir, 1, rec); err != nil {
		t.Fatal(err)
	}
	if got, ok := ReadTurnEnd(dir, 1); !ok || got.SessionID != rec.SessionID || got.HarnessPID != rec.HarnessPID || !got.At.Equal(at) {
		t.Fatalf("turn end %+v %v, want %+v", got, ok, rec)
	}
	// An empty list leaves no file behind, so nothing reads as held.
	if err := WriteHeld(dir, 1, nil); err != nil {
		t.Fatal(err)
	}
	if got := ReadHeld(dir, 1); len(got) != 0 {
		t.Fatalf("held after clearing %+v", got)
	}
}

// A file that is missing or broken must never read as proof or as held work: either would
// keep a 💭 on the phone that nothing ever takes off.
func TestHeldListAndTurnEndReadBrokenFilesAsNone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	d := filepath.Join(dir, "sessions", "1")
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := ReadHeld(dir, 1); len(got) != 0 {
		t.Fatalf("missing held file read as %+v", got)
	}
	if _, ok := ReadTurnEnd(dir, 1); ok {
		t.Fatal("missing turn-end file read as a record")
	}
	os.WriteFile(filepath.Join(d, "held"), []byte("not json\n{\"chat\":\"g@g.us\"}\n{\"id\":\"O1\",\"answer\":\"A1\"}\n"), 0o600)
	if got := ReadHeld(dir, 1); len(got) != 1 || got[0].ID != "O1" {
		t.Fatalf("held %+v, want only the line with an id", got)
	}
	for _, body := range []string{"not json", `{"harness_pid":"x"}`, `{"session_id":"claude-1"}`} {
		os.WriteFile(filepath.Join(d, "turn-end"), []byte(body), 0o600)
		if got, ok := ReadTurnEnd(dir, 1); ok {
			t.Fatalf("turn end %q read as %+v", body, got)
		}
	}
}
