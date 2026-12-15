package app

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

// Every harness, Codex and OpenCode too, gets its process recorded with its start time, so the
// daemon can later tell which session a caller belongs to.
func TestEverySessionRecordsHarnessPID(t *testing.T) {
	self := os.Getpid()
	at := time.Date(2026, 10, 29, 8, 33, 26, 0, time.UTC)
	for _, tc := range []struct {
		harness, program string
	}{
		{"Claude Code", "/Users/u/.local/bin/claude"},
		{"Codex", "/opt/homebrew/bin/codex"},
		{"OpenCode", "/opt/homebrew/bin/opencode"},
		{"OMP", "bun /opt/omp/bin/omp"},
	} {
		t.Run(tc.harness, func(t *testing.T) {
			useFakeProcs(t, map[int]fakeProc{
				self:    {ppid: 9000001, command: "/tmp/walkie.test", start: lstart(at)},
				9000001: {ppid: 9000002, command: "/bin/zsh -c walkie start", start: lstart(at)},
				9000002: {ppid: 1, command: tc.program, start: lstart(at)},
			})
			d := t.TempDir()
			terminals.RecordHarnessPID(d, tc.harness)
			got, ok := ownership.SessionHarnessPID(d)
			if !ok || got.Pid != 9000002 || got.Start != at.Unix() {
				t.Fatalf("ownership.SessionHarnessPID = %+v, %v; want pid 9000002 at %d", got, ok, at.Unix())
			}
		})
	}

	t.Run("a session with no record has none", func(t *testing.T) {
		if _, ok := ownership.SessionHarnessPID(t.TempDir()); ok {
			t.Fatal("an empty session reported a harness pid")
		}
	})
}

// walkie start itself writes the record, not only the helper.
func TestStartWritesHarnessPID(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "shop-api")
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	at := time.Date(2026, 10, 29, 8, 33, 26, 0, time.UTC)
	self := os.Getpid()
	useFakeProcs(t, map[int]fakeProc{
		self:    {ppid: 9500000, command: "/tmp/walkie.test", start: lstart(at)},
		9500000: {ppid: 9500001, command: "/bin/zsh -c walkie start", start: lstart(at)},
		9500001: {ppid: 1, command: "claude", start: lstart(at)},
	})
	if n := startSession(t, dir, "work"); n != "1" {
		t.Fatalf("start printed %q", n)
	}
	if got, ok := ownership.SessionHarnessPID(filepath.Join(dir, "sessions", "1")); !ok || got.Pid != 9500001 {
		t.Fatalf("harness-pid after start = %+v, %v", got, ok)
	}
}

// A takeover that cannot find the new harness process must not leave the old one on record:
// the old process would still pass the peer check and speak as the session.
func TestRebindRemovesStaleHarnessPIDWhenRecordFails(t *testing.T) {
	at := time.Date(2026, 10, 29, 8, 33, 26, 0, time.UTC)
	for _, harness := range []string{"Claude Code", "OpenCode"} {
		t.Run(harness, func(t *testing.T) {
			// No harness program anywhere above this process, so the record cannot be made.
			useFakeProcs(t, map[int]fakeProc{
				os.Getpid(): {ppid: 1, command: "/tmp/walkie.test", start: lstart(at)},
			})
			c := newCLI(t.TempDir())
			c.Err = io.Discard
			d := c.SessionDir(1)
			if err := os.MkdirAll(d, 0700); err != nil {
				t.Fatal(err)
			}
			statedir.WriteFile(filepath.Join(d, "harness"), harness+"\n")
			statedir.WriteFile(filepath.Join(d, "harness-id"), "old\n")
			statedir.WriteFile(filepath.Join(d, "harness-pid"), `{"pid":9400001,"start":5}`+"\n")
			if err := harnessrt.RebindSession(&c.Env, 1, harnessrt.SessionOwner{ID: "old"}, harnessrt.SessionOwner{ID: "new", Evidence: `{"pid":9400002}`}); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(d, "harness-pid")); !os.IsNotExist(err) {
				t.Fatalf("the old harness-pid stayed after a failed record: %v", err)
			}
		})
	}
}

// A refresh or start that cannot find the process keeps the record it has: that record may be
// the live owner's, and removing it would cut the session off from its peers.
func TestFailedRecordKeepsAGoodHarnessPID(t *testing.T) {
	at := time.Date(2026, 10, 29, 8, 33, 26, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		os.Getpid(): {ppid: 1, command: "/tmp/walkie.test", start: lstart(at)},
	})
	d := t.TempDir()
	statedir.WriteFile(filepath.Join(d, "harness-pid"), `{"pid":9400001,"start":5}`+"\n")
	if terminals.RecordHarnessPID(d, "OMP") {
		t.Fatal("recorded a process that is not there")
	}
	if _, ok := ownership.SessionHarnessPID(d); !ok {
		t.Fatal("a failed refresh removed the record")
	}
}

// Start saves the folder and the model its intro shows, so a later /new can pin the same intro.
func TestStartSavesTheIntroFolderAndModel(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "shop-api")
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	at := time.Date(2026, 10, 29, 8, 33, 26, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		os.Getpid(): {ppid: 9500000, command: "/tmp/walkie.test", start: lstart(at)},
		9500000:     {ppid: 9500001, command: "/bin/zsh -c walkie start", start: lstart(at)},
		9500001:     {ppid: 1, command: "claude", start: lstart(at)},
	})
	code, out, errOut := runTestCLI(t, dir, "start", "--model", "opus · max", "work")
	if code != 0 || strings.TrimSpace(out) != "1" {
		t.Fatalf("start exit %d, printed %q (%q)", code, out, errOut)
	}
	cwd, _ := os.Getwd()
	if got := readSessionFile(t, dir, 1, "start-dir"); got != cwd+"\n" {
		t.Fatalf("start-dir %q, want %q", got, cwd)
	}
	if got := readSessionFile(t, dir, 1, "model"); got != "opus · max\n" {
		t.Fatalf("model %q", got)
	}
}
