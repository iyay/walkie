package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/wire"
)

// The order an agent reads, plain text or a photo caption, names the mentioned session.
func TestInboxNamesMentionedSessionGroup(t *testing.T) {
	s, _, dir := newTestServer(t)
	own := makeGroup(t, s, "@1")
	other := makeGroup(t, s, "@2")
	// The other group belongs to session 7, the way a started session records its group.
	d := filepath.Join(dir, "sessions", "7")
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "group"), []byte(other+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	n := delivery.ReadSessions(dir, time.Now()).Group[other]
	if n != 7 {
		t.Fatalf("group %q belongs to session %d, want 7", other, n)
	}
	// Session 8 has a name file, so the daemon must read it and add the word to the number.
	named := makeGroup(t, s, "@3")
	d8 := filepath.Join(dir, "sessions", "8")
	if err := os.MkdirAll(d8, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d8, "group"), []byte(named+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d8, "name"), []byte("lucida\n"), 0600); err != nil {
		t.Fatal(err)
	}
	jpeg := func(context.Context) ([]byte, error) { return []byte("jpegbytes"), nil }
	s.onMessage(wire.InMsg{Chat: own, ID: "M1", Text: "kabarin @" + other + " kalo udah land"})
	s.onMessage(wire.InMsg{Chat: own, ID: "M2", Text: "cek @" + other, Image: jpeg})
	s.onMessage(wire.InMsg{Chat: own, ID: "M3", Text: "tanya @" + named + " dulu"})
	data, _ := os.ReadFile(filepath.Join(dir, "inbox.jsonl"))
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 {
		t.Fatalf("inbox = %q", data)
	}
	want := []string{
		"kabarin #" + strconv.Itoa(n) + " kalo udah land",
		"[image " + filepath.Join(dir, "media", "M2.jpg") + "] cek #" + strconv.Itoa(n),
		"tanya #8 lucida dulu",
	}
	for i, w := range want {
		var m wire.InMsg
		json.Unmarshal([]byte(lines[i]), &m)
		if m.Text != w {
			t.Errorf("line %d text = %q, want %q", i, m.Text, w)
		}
	}
}
