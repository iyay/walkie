package whatsapp

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
)

func TestWhatsmeowLogKeepsWarnAndError(t *testing.T) {
	var buf bytes.Buffer
	l := NewLog(&buf, "Client")
	l.Warnf("No app state recovery data received for %s", "abc")
	l.Errorf("Failed to get version: %v", "boom")
	want := "walkie: whatsmeow Client: WARN No app state recovery data received for abc\n" +
		"walkie: whatsmeow Client: ERROR Failed to get version: boom\n"
	if got := buf.String(); got != want {
		t.Fatalf("log lines:\n got %q\nwant %q", got, want)
	}
}

func TestWhatsmeowLogDropsInfoAndDebug(t *testing.T) {
	var buf bytes.Buffer
	l := NewLog(&buf, "Client")
	l.Infof("Synced app state %s", "regular_low")
	l.Debugf("Handling recovery for %s", "abc")
	if got := buf.String(); got != "" {
		t.Fatalf("info and debug should write nothing, got %q", got)
	}
}

func TestWhatsmeowLogSubNamesTheSubModule(t *testing.T) {
	var buf bytes.Buffer
	l := NewLog(&buf, "Client").Sub("AppState")
	l.Warnf("conflict")
	want := "walkie: whatsmeow Client/AppState: WARN conflict\n"
	if got := buf.String(); got != want {
		t.Fatalf("sub logger line:\n got %q\nwant %q", got, want)
	}
}

func TestWhatsmeowLogKeepsRecoveryDebugAndInfo(t *testing.T) {
	var buf bytes.Buffer
	l := NewLog(&buf, "Client")
	l.Infof("Ignoring app state recovery response for %s as current version %d is newer", "abc", 7191)
	l.Debugf("Finished handling app state recovery response for %s", "abc")
	l.Infof("Sending key request for app state keys %v", "k")
	l.Debugf("Synced app state %s", "regular_low")
	want := "walkie: whatsmeow Client: INFO Ignoring app state recovery response for abc as current version 7191 is newer\n" +
		"walkie: whatsmeow Client: DEBUG Finished handling app state recovery response for abc\n"
	if got := buf.String(); got != want {
		t.Fatalf("recovery lines:\n got %q\nwant %q", got, want)
	}
}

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

func TestPrivateDaemonLogLeavesAMissingFileMissing(t *testing.T) {
	dir := t.TempDir()
	if err := PrivateDaemonLog(dir); err != nil {
		t.Fatalf("PrivateDaemonLog on a missing file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "daemon.log")); !os.IsNotExist(err) {
		t.Fatalf("daemon.log should still be missing, stat err = %v", err)
	}
}

func TestPrivateDaemonLogReportsAFailedChmod(t *testing.T) {
	// A state "folder" that is really a file makes the chmod fail with an error that is not
	// "missing", so the caller gets it back to log.
	notDir := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PrivateDaemonLog(notDir); err == nil {
		t.Fatal("PrivateDaemonLog should fail when the state folder is a file")
	}
}
