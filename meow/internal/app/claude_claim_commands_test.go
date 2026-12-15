package app

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"walkie/internal/cmdline"
	"walkie/internal/statedir"
	"walkie/internal/watching"
)

// anotherConversation is the line a command prints when Claude's own list turns it away.
func anotherConversation(n string) string {
	return "session #" + n + ": this Claude Code process runs another conversation, so it is not session #" + n + "'s agent; nothing changed"
}

// entry gives one of the rig's fake processes an entry in Claude's own list that names id.
func (r *harnessRig) entry(t *testing.T, pid int, id string) {
	t.Helper()
	at, err := time.ParseInLocation("Mon Jan _2 15:04:05 2006", r.procs[pid].start, time.Local)
	if err != nil {
		t.Fatal(err)
	}
	claudeEntry(t, pid, id, at)
}

// The rig's Claude Code process runs another conversation and resumes session 1 by session 1's
// own id while session 1's recorded process is gone. It is not session 1's agent, so the
// resume refuses with one line and leaves the session and its watcher alone.
func TestResumeFromAnotherConversationChangesNothing(t *testing.T) {
	r := newHarnessRig(t, "Claude Code")
	claimClock(t, nil)
	r.entry(t, newOwnerPid, "other-conv")
	d := statedir.SessionDir(r.dir, 1)
	before := sessionFiles(t, d)
	code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--harness", "Claude Code", "--harness-id", "old-id")
	if code != 1 || strings.TrimSpace(errOut) != anotherConversation("1") || out != "" {
		t.Fatalf("exit %d, out %q, err %q; want 1 and the one line", code, out, errOut)
	}
	if r.execed != nil || r.started != 0 {
		t.Fatalf("a watcher started: exec %q, detached %d", r.execed, r.started)
	}
	if after := sessionFiles(t, d); !maps.Equal(before, after) {
		t.Fatalf("session 1 changed:\nbefore %v\nafter  %v", before, after)
	}
}

// lockWatch holds session n's watcher lock, so a watcher that gets past every check stops at
// once with "already has a watcher" instead of waiting for replies.
func lockWatch(t *testing.T, dir string, n int) {
	t.Helper()
	lock, err := os.OpenFile(filepath.Join(statedir.SessionDir(dir, n), "watch.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lock.Close() })
}

// Each command door asks Claude's own list once the session and the claim are known. From a
// Claude Code process in another conversation it prints the one line, exits 1, starts no
// watcher and leaves session 1's files as they were: no new session, no last batch taken. With
// the process's own id in the list, or no entry, it does what it did before.
func TestCommandDoorsAskClaudesList(t *testing.T) {
	doors := []struct {
		name string
		args []string
		// locked holds the watcher lock, so a watch that gets past the check stops there.
		locked bool
		// acted says the door went on as before, past the check.
		acted func(r *harnessRig, code int, out, errOut string) bool
	}{
		{"resume with a number", []string{"resume", "1", "--harness", "Claude Code", "--harness-id", "old-id"}, false,
			func(r *harnessRig, code int, _, _ string) bool { return code == 0 && r.execed != nil }},
		{"resume with no number", []string{"resume", "--harness", "Claude Code", "--harness-id", "old-id"}, false,
			func(r *harnessRig, code int, _, _ string) bool { return code == 0 && r.execed != nil }},
		{"start taking the session back", []string{"start", "--harness", "Claude Code", "--harness-id", "old-id"}, false,
			func(_ *harnessRig, code int, out, _ string) bool { return code == 0 && strings.TrimSpace(out) == "1" }},
		{"watch", []string{"watch", "1"}, true,
			func(_ *harnessRig, code int, _, errOut string) bool {
				return code != 0 && strings.Contains(errOut, "already has a watcher")
			}},
	}
	for _, door := range doors {
		for _, entry := range []string{"other-conv", "old-id", ""} {
			t.Run(door.name+"/entry "+entry, func(t *testing.T) {
				r := newHarnessRig(t, "Claude Code")
				claimClock(t, nil)
				if entry != "" {
					r.entry(t, newOwnerPid, entry)
				}
				d := statedir.SessionDir(r.dir, 1)
				os.Remove(filepath.Join(d, "stop"))
				statedir.WriteFile(filepath.Join(d, watching.LastBatchFile), "[]\n")
				if door.locked {
					lockWatch(t, r.dir, 1)
				}
				before := sessionFiles(t, d)
				sessions, _ := os.ReadDir(filepath.Join(r.dir, "sessions"))
				code, out, errOut := runTestCLI(t, r.dir, door.args...)
				if entry != "other-conv" {
					if strings.Contains(errOut, anotherConversation("1")) || !door.acted(r, code, out, errOut) {
						t.Fatalf("exit %d, out %q, err %q; want it to go on as before", code, out, errOut)
					}
					return
				}
				if code != 1 || strings.TrimSpace(errOut) != anotherConversation("1") || out != "" {
					t.Fatalf("exit %d, out %q, err %q; want 1 and the one line", code, out, errOut)
				}
				if r.execed != nil || r.started != 0 {
					t.Fatalf("a watcher started: exec %q, detached %d", r.execed, r.started)
				}
				if after := sessionFiles(t, d); !maps.Equal(before, after) {
					t.Fatalf("session 1 changed:\nbefore %v\nafter  %v", before, after)
				}
				if now, _ := os.ReadDir(filepath.Join(r.dir, "sessions")); len(now) != len(sessions) {
					t.Fatalf("%d sessions before, %d after", len(sessions), len(now))
				}
			})
		}
	}
}

// The check only refuses: these callers go on as before even though their Claude Code process
// has an entry that names another id than the one they bring.
func TestCommandDoorsLetTheseClaimsThrough(t *testing.T) {
	t.Run("a takeover by a caller that brings its own id", func(t *testing.T) {
		r := newHarnessRig(t, "Claude Code")
		claimClock(t, nil)
		r.entry(t, newOwnerPid, "new-id")
		if code, _, errOut := r.as(t, "resume", "1"); code != 0 || r.owner(t) != "new-id" {
			t.Fatalf("exit %d (%q), owner %q; want session 1 taken over by new-id", code, errOut, r.owner(t))
		}
	})
	t.Run("a resume on behalf of the session, like resume all", func(t *testing.T) {
		r := newHarnessRig(t, "Claude Code")
		claimClock(t, nil)
		r.entry(t, newOwnerPid, "other-conv")
		if err := cmdline.ResumeAs(r.dir)(context.Background(), 1, "Claude Code", "old-id"); err != nil || r.execed == nil {
			t.Fatalf("resume on behalf: %v, exec %q; want the watcher started", err, r.execed)
		}
	})
	t.Run("a background task of the recorded process that still has the old id", func(t *testing.T) {
		r := newHarnessRig(t, "Claude Code")
		claimClock(t, nil)
		at, _ := time.ParseInLocation("Mon Jan _2 15:04:05 2006", r.procs[newOwnerPid].start, time.Local)
		statedir.WriteFile(filepath.Join(statedir.SessionDir(r.dir, 1), "harness-pid"), `{"pid":`+strconv.Itoa(newOwnerPid)+`,"start":`+strconv.FormatInt(at.Unix(), 10)+"}\n")
		// /clear moved the process on; the task still carries the id it started with.
		r.entry(t, newOwnerPid, "after-clear")
		if code, _, errOut := runTestCLI(t, r.dir, "resume", "1", "--harness", "Claude Code", "--harness-id", "old-id"); code != 0 || r.execed == nil {
			t.Fatalf("exit %d (%q), exec %q; want the watcher started", code, errOut, r.execed)
		}
	})
	t.Run("a resume the daemon runs to wake a session", func(t *testing.T) {
		r := newHarnessRig(t, "Claude Code")
		claimClock(t, nil)
		r.oldOwnerLive()
		// The daemon keeps the parent of the command that started it: here session 2's
		// walkie up, which turned into its watcher. So session 2's Claude sits above it.
		at := r.procs[newOwnerPid].start
		r.procs[os.Getpid()] = fakeProc{ppid: 9700001, command: "/tmp/walkie.test", start: at}
		r.procs[9700001] = fakeProc{ppid: 9700002, command: "/Users/u/.local/bin/walkie daemon /state", start: at}
		r.procs[9700002] = fakeProc{ppid: 9700003, command: "/Users/u/.local/bin/walkie watch 2 --stream", start: at}
		r.procs[9700003] = fakeProc{ppid: newOwnerPid, command: "/bin/zsh -c walkie", start: at}
		r.entry(t, newOwnerPid, "conv-2")
		if code, _, errOut := runTestCLI(t, r.dir, "resume", "1", "--harness", "Claude Code", "--harness-id", "old-id"); code != 0 || r.execed == nil {
			t.Fatalf("exit %d (%q), exec %q; want the watcher started", code, errOut, r.execed)
		}
	})
	t.Run("a watcher walkie started itself", func(t *testing.T) {
		r := newHarnessRig(t, "Claude Code")
		claimClock(t, nil)
		r.entry(t, newOwnerPid, "other-conv")
		os.Remove(filepath.Join(statedir.SessionDir(r.dir, 1), "stop"))
		lockWatch(t, r.dir, 1)
		if code, _, errOut := runTestCLI(t, r.dir, "watch", "1", "--resumed"); strings.Contains(errOut, anotherConversation("1")) || !strings.Contains(errOut, "already has a watcher") {
			t.Fatalf("exit %d (%q); want the watcher to go on to its lock", code, errOut)
		}
	})
}
