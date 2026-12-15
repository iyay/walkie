package app

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
)

// claudeEntry writes Claude's own entry for one process into a list in a temp folder, the way
// Claude Code keeps it: sessions/<pid>.json with the start time in UTC.
func claudeEntry(t *testing.T, pid int, id string, at time.Time) string {
	t.Helper()
	config := os.Getenv("CLAUDE_CONFIG_DIR")
	if config == "" {
		config = t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", config)
	}
	dir := filepath.Join(config, "sessions")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]any{"pid": pid, "sessionId": id, "procStart": at.UTC().Format("Mon Jan _2 15:04:05 2006")})
	path := filepath.Join(dir, strconv.Itoa(pid)+".json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// useClaudeList points Claude's own list at an empty temp folder and returns where the entry
// of the caller's Claude process, 9600002 in claudeUnderShell, goes.
func useClaudeList(t *testing.T) string {
	t.Helper()
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	if err := os.MkdirAll(filepath.Join(config, "sessions"), 0700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(config, "sessions", "9600002.json")
}

// claimClock makes the check wait on a clock the test moves by hand. Each sleep moves it on and
// then runs step with the number of sleeps so far, so a test can change the list during the
// wait. It returns that number.
func claimClock(t *testing.T, step func(sleeps int)) *int {
	t.Helper()
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	sleeps := new(int)
	oldSleep, oldNow := harnessrt.ClaimSleep, harnessrt.ClaimNow
	harnessrt.ClaimNow = func() time.Time { return now }
	harnessrt.ClaimSleep = func(d time.Duration) {
		now = now.Add(d)
		*sleeps++
		if step != nil {
			step(*sleeps)
		}
	}
	t.Cleanup(func() { harnessrt.ClaimSleep, harnessrt.ClaimNow = oldSleep, oldNow })
	return sleeps
}

// claimedSession makes session 1 of a Claude Code agent with id conv-1 whose recorded process
// is gone.
func claimedSession(t *testing.T) (*cli, string) {
	t.Helper()
	c := newCLI(t.TempDir())
	d := c.SessionDir(1)
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	const dead = `{"pid":9100001,"start":1}`
	statedir.WriteFile(filepath.Join(d, "harness"), "Claude Code\n")
	statedir.WriteFile(filepath.Join(d, "harness-id"), "conv-1\n")
	statedir.WriteFile(filepath.Join(d, "harness-pid"), dead+"\n")
	statedir.WriteFile(filepath.Join(d, "owner"), dead+"\n")
	return c, d
}

// The check says "another conversation" for one shape only: the caller's own Claude process has
// an entry that names another id for a whole second. Every other input is no objection, and
// asks the list once without a wait.
func TestRunsAnotherConversation(t *testing.T) {
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	entry := func(id string, start time.Time) func(*testing.T, *cli, string) {
		return func(t *testing.T, _ *cli, path string) { claudeEntry(t, 9600002, id, start) }
	}
	write := func(body string) func(*testing.T, *cli, string) {
		return func(t *testing.T, _ *cli, path string) { os.WriteFile(path, []byte(body), 0600) }
	}
	for _, tc := range []struct {
		name      string
		setup     func(t *testing.T, c *cli, path string)
		harness   string
		id        string
		moveAfter int
		want      bool
		sleeps    int
	}{
		{name: "an entry that names another id for the whole second", setup: entry("other-conv", at), want: true, sleeps: 10},
		{name: "an entry that moves to the claimed id on a later read", setup: entry("other-conv", at), moveAfter: 3, sleeps: 3},
		{name: "an entry that names the claimed id", setup: entry("conv-1", at)},
		{name: "no entry", setup: func(*testing.T, *cli, string) {}},
		{name: "an entry that cannot be read", setup: func(t *testing.T, _ *cli, path string) { os.Mkdir(path, 0700) }},
		{name: "an entry that cannot be parsed", setup: write("{not json")},
		{name: "an entry of another process", setup: write(`{"pid":9600099,"sessionId":"other-conv","procStart":"` + at.UTC().Format("Mon Jan _2 15:04:05 2006") + `"}`)},
		{name: "an entry of an earlier process with the same pid", setup: entry("other-conv", at.Add(-time.Hour))},
		{name: "an entry with no start time", setup: write(`{"pid":9600002,"sessionId":"other-conv"}`)},
		{name: "an entry with an empty sessionId", setup: entry("", at)},
		{name: "a harness that is not Claude Code", setup: entry("other-conv", at), harness: "OMP"},
		{name: "no claimed id", setup: entry("other-conv", at), id: "-"},
		{name: "a caller acting for another process", setup: func(t *testing.T, c *cli, path string) {
			claudeEntry(t, 9600002, "other-conv", at)
			c.OnBehalf = true
		}},
		{name: "the session's own recorded process", setup: func(t *testing.T, c *cli, path string) {
			claudeEntry(t, 9600002, "other-conv", at)
			statedir.WriteFile(filepath.Join(c.SessionDir(1), "harness-pid"), `{"pid":9600002,"start":`+strconv.FormatInt(at.Unix(), 10)+"}\n")
		}},
		{name: "no Claude process above the caller", setup: func(t *testing.T, _ *cli, path string) {
			claudeEntry(t, 9600002, "other-conv", at)
			useFakeProcs(t, map[int]fakeProc{os.Getpid(): {ppid: 9600001, command: "/tmp/walkie.test", start: lstart(at)}, 9600001: {ppid: 1, command: "-zsh", start: lstart(at)}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claudeUnderShell(t, at)
			path := useClaudeList(t)
			c, _ := claimedSession(t)
			tc.setup(t, c, path)
			sleeps := claimClock(t, func(n int) {
				if n == tc.moveAfter {
					claudeEntry(t, 9600002, "conv-1", at)
				}
			})
			harness, id := "Claude Code", "conv-1"
			if tc.harness != "" {
				harness = tc.harness
			}
			if tc.id == "-" {
				id = ""
			} else if tc.id != "" {
				id = tc.id
			}
			if got := harnessrt.RunsAnotherConversation(&c.Env, 1, harness, id); got != tc.want || *sleeps != tc.sleeps {
				t.Fatalf("another conversation %v after %d waits, want %v after %d", got, *sleeps, tc.want, tc.sleeps)
			}
		})
	}
}

// A Claude Code process brings session 1's id while the recorded owner is gone. Its entry in
// Claude's list decides: another id leaves every file of the session as it was; its own id or
// no entry lets the record follow it, as before.
func TestRefreshOwnerAsksClaudesList(t *testing.T) {
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, entry string
		moves       bool
	}{
		{name: "an entry that names another id", entry: "other-conv"},
		{name: "an entry that names the claimed id", entry: "conv-1", moves: true},
		{name: "no entry", moves: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claudeUnderShell(t, at)
			useClaudeList(t)
			claimClock(t, nil)
			if tc.entry != "" {
				claudeEntry(t, 9600002, tc.entry, at)
			}
			c, d := claimedSession(t)
			before := sessionFiles(t, d)
			harnessrt.RefreshOwner(&c.Env, 1, harnessrt.Identity{Name: "Claude Code", ID: "conv-1"})
			after := sessionFiles(t, d)
			if !tc.moves {
				if !maps.Equal(before, after) {
					t.Fatalf("the record moved to a process in another conversation:\nbefore %v\nafter  %v", before, after)
				}
				return
			}
			for _, name := range []string{"harness-pid", "owner"} {
				var rec ownership.Record
				if err := json.Unmarshal([]byte(statedir.SessionFile(d, name)), &rec); err != nil || rec.Pid != 9600002 {
					t.Fatalf("%s = %q, want the caller's process 9600002", name, statedir.SessionFile(d, name))
				}
			}
		})
	}
}
