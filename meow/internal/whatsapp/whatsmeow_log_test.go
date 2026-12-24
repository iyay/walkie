package whatsapp

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
)

// whatsmeow prints a whole node when one is slow. The key of a scheduled message is in there.
func TestWhatsmeowLogKeepsNoScheduledKey(t *testing.T) {
	key := waBinary.Node{Tag: "key", Attrs: waBinary.Attrs{"rkid": "RK-1"}, Content: bytes.Repeat([]byte{0xab}, 32)}
	for _, tc := range []struct {
		name string
		node *waBinary.Node
		want string
	}{
		{"message", &waBinary.Node{Tag: "message", Attrs: waBinary.Attrs{"id": "M1"}, Content: []waBinary.Node{{Tag: "meta", Content: []waBinary.Node{key}}}},
			`<message id="M1"/>`},
		{"notification", &waBinary.Node{Tag: "notification", Attrs: waBinary.Attrs{"id": "N1"}, Content: []byte(`{"rkid":"RK-1"}`)},
			`<notification id="N1"/>`},
		{"any other node stays whole", &waBinary.Node{Tag: "stream:error", Content: []waBinary.Node{{Tag: "conflict"}}},
			`<stream:error><conflict/></stream:error>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			NewLog(&buf, "Client").Warnf("Node handling took %s for %s", "6s", tc.node)
			if got, want := buf.String(), "walkie: whatsmeow Client: WARN Node handling took 6s for "+tc.want+"\n"; got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

func TestPrivateDaemonLogTightensAWorldReadableFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.log")
	if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := PrivateDaemonLog(dir); err != nil {
		t.Fatalf("PrivateDaemonLog: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("daemon.log mode = %o, want 600", mode)
	}
}
