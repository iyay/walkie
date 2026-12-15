package app

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// fakeProc is one process in a fake process table: its parent, its command line and when it
// started, as ps prints it. An empty start means ps cannot say.
type fakeProc struct {
	ppid           int
	command, start string
}

// useFakeProcs makes the owner checks read this table instead of the real one. A test kills a
// process by deleting it. The pids are far above any real pid, so a real check finds none.
func useFakeProcs(t *testing.T, procs map[int]fakeProc) {
	t.Helper()
	oldTree, oldStart, oldList := ownership.Tree, ownership.StartTime, harnessrt.OwnerProcesses
	harnessrt.OwnerProcesses = func() ([]harnessrt.Process, error) {
		var list []harnessrt.Process
		for pid, p := range procs {
			list = append(list, harnessrt.Process{PID: pid, PPID: p.ppid, Command: p.command})
		}
		return list, nil
	}
	ownership.Tree = func() platform.ProcessTree {
		return platform.ProcessTree{
			Look: func(pid int) (int, string, bool) {
				p, ok := procs[pid]
				return p.ppid, p.command, ok
			},
			Kill: func(int) error { return errors.New("a test never signals") },
		}
	}
	ownership.StartTime = func(pid int) (string, bool) {
		p, ok := procs[pid]
		if !ok || p.start == "" {
			return "", false
		}
		return p.start, true
	}
	t.Cleanup(func() { ownership.Tree, ownership.StartTime, harnessrt.OwnerProcesses = oldTree, oldStart, oldList })
}

// lstart is how ps prints a start time on this machine.
func lstart(at time.Time) string { return at.In(time.Local).Format("Mon Jan _2 15:04:05 2006") }

func TestHarnessRuntimeOwnerEvidence(t *testing.T) {
	self := os.Getpid()
	at := time.Date(2026, 10, 29, 8, 33, 26, 0, time.UTC)
	chain := func(cmds ...string) map[int]fakeProc {
		procs := map[int]fakeProc{}
		pid := self
		for i, cmd := range cmds {
			next := 9000001 + i
			if i == len(cmds)-1 {
				next = 1
			}
			procs[pid] = fakeProc{ppid: next, command: cmd, start: lstart(at.Add(time.Duration(i) * time.Minute))}
			pid = next
		}
		return procs
	}

	t.Run("each harness finds its own process above the shell", func(t *testing.T) {
		for _, tc := range []struct {
			harness string
			cmds    []string
			want    int
		}{
			{"Claude Code", []string{"/tmp/walkie.test", "/bin/zsh -c walkie start", "/Users/u/.local/bin/claude --resume x"}, 9000002},
			{"OMP", []string{"/tmp/walkie.test", "/bin/bash -c walkie start", "bun /opt/omp/bin/omp"}, 9000002},
			{"pi", []string{"/tmp/walkie.test", "/bin/bash -c walkie start", "node /opt/pi/bin/pi"}, 9000002},
			{"Codex", []string{"/tmp/walkie.test", "/bin/zsh -c walkie start", "codex --yolo"}, 9000002},
			// A generic agent is the first process above the shells that is not walkie itself,
			// so neither a shell nor a watcher can pass for it.
			{"Agent", []string{"/tmp/walkie.test", "/bin/sh -c walkie start", "-zsh", "/opt/walkie watch 3 --detach-child", "python3 agent.py"}, 9000004},
			// Only the daemon ends the walk: a watcher, the word daemon in a later argument
			// or in a path are walked past.
			{"Claude Code", []string{"/tmp/walkie.test", "/Users/u/.local/bin/walkie watch 2 --stream", "/bin/zsh -c walkie up", "/Users/u/.local/bin/claude --resume x"}, 9000003},
			{"Claude Code", []string{"/tmp/walkie.test", "/Users/u/.local/bin/walkie send 2 daemon", "/bin/zsh -c walkie send", "/Users/u/.local/bin/claude"}, 9000003},
			{"Agent", []string{"/tmp/walkie.test", "/Users/u/daemon/walkie watch 3", "/bin/sh -c walkie watch", "python3 agent.py"}, 9000003},
			// The same holds for the caller itself: only a caller that is the daemon has no agent.
			{"Claude Code", []string{"/Users/u/.local/bin/walkie watch 2 --stream", "/bin/zsh -c walkie up", "/Users/u/.local/bin/claude --resume x"}, 9000002},
			{"Claude Code", []string{"/Users/u/.local/bin/walkie send 2 daemon", "/bin/zsh -c walkie send", "/Users/u/.local/bin/claude"}, 9000002},
		} {
			procs := chain(tc.cmds...)
			useFakeProcs(t, procs)
			rec, err := ownership.Find(tc.harness)
			if err != nil || rec.Pid != tc.want {
				t.Fatalf("%s: owner %+v (%v), want pid %d", tc.harness, rec, err, tc.want)
			}
			if alive, why := ownership.State(rec); !alive || why != "" {
				t.Fatalf("%s: a running owner reads alive %v (%q)", tc.harness, alive, why)
			}
		}
	})

	t.Run("no owner is recorded without a matching harness process", func(t *testing.T) {
		for _, tc := range []struct {
			harness string
			cmds    []string
		}{
			// The nearest harness is another one: it never owns this session.
			{"Codex", []string{"/tmp/walkie.test", "/bin/zsh -c walkie start", "claude"}},
			{"Claude Code", []string{"/tmp/walkie.test", "/bin/zsh -c walkie start", "-zsh"}},
			{"Agent", []string{"/tmp/walkie.test", "/bin/sh -c walkie start", "/opt/walkie watch 3 --detach-child"}},
		} {
			useFakeProcs(t, chain(tc.cmds...))
			if rec, err := ownership.Find(tc.harness); err == nil {
				t.Fatalf("%s: recorded %+v from %v", tc.harness, rec, tc.cmds)
			}
		}
		// A chain that breaks off records nothing either.
		useFakeProcs(t, map[int]fakeProc{self: {ppid: 9000001, command: "/tmp/walkie.test"}})
		if rec, err := ownership.Find("Claude Code"); err == nil {
			t.Fatalf("a broken chain recorded %+v", rec)
		}
	})

	t.Run("the walk ends at the walkie daemon for every harness", func(t *testing.T) {
		// The daemon keeps the parent of the command that started it, here session 2's watcher.
		// The agent above it belongs to session 2, not to a command the daemon runs.
		for _, harness := range []string{"Claude Code", "Codex", "OMP", "pi", "Agent"} {
			useFakeProcs(t, chain("/tmp/walkie.test", "/Users/u/.local/bin/walkie daemon /state", "/Users/u/.local/bin/walkie watch 2 --stream", "/bin/zsh -c walkie", harnessCommand(harness)))
			rec, err := ownership.Find(harness)
			if !errors.Is(err, ownership.ErrDaemonRuns) {
				t.Fatalf("%s: owner %+v (%v), want none because the daemon runs this command", harness, rec, err)
			}
			// The daemon asking for its own agent gets none either, even with an agent above it.
			useFakeProcs(t, chain("/Users/u/.local/bin/walkie daemon /state", "/Users/u/.local/bin/walkie watch 2 --stream", "/bin/zsh -c walkie", harnessCommand(harness)))
			if rec, err := ownership.Find(harness); !errors.Is(err, ownership.ErrDaemonRuns) {
				t.Fatalf("%s: the daemon's own owner %+v (%v), want none", harness, rec, err)
			}
		}
		// A daemon under launchd has no agent above it at all, and says so the same way.
		useFakeProcs(t, chain("/Users/u/.local/bin/walkie daemon /state"))
		if rec, err := ownership.Find("Claude Code"); !errors.Is(err, ownership.ErrDaemonRuns) {
			t.Fatalf("a daemon under launchd: owner %+v (%v), want none", rec, err)
		}
	})

	t.Run("a stopped or replaced owner reads stopped, an unreadable one unknown", func(t *testing.T) {
		procs := chain("/tmp/walkie.test", "claude")
		useFakeProcs(t, procs)
		rec, err := ownership.Find("Claude Code")
		if err != nil {
			t.Fatal(err)
		}
		// The pid now names another process that started later: the owner is gone.
		procs[rec.Pid] = fakeProc{ppid: 1, command: "claude", start: lstart(at.Add(time.Hour))}
		if alive, why := ownership.State(rec); alive || why != "" {
			t.Fatalf("a reused pid reads alive %v (%q), want stopped", alive, why)
		}
		delete(procs, rec.Pid)
		if alive, why := ownership.State(rec); alive || why != "" {
			t.Fatalf("a gone owner reads alive %v (%q), want stopped", alive, why)
		}
		// This test process runs, but ps says nothing about it: nobody can tell.
		delete(procs, self)
		live := ownership.Record{Pid: self, Start: rec.Start}
		if alive, why := ownership.State(live); alive || why == "" {
			t.Fatalf("an unreadable running owner reads alive %v (%q), want unknown", alive, why)
		}
		if alive, why := ownership.State(ownership.Record{}); alive || why == "" {
			t.Fatalf("an empty record reads alive %v (%q), want unknown", alive, why)
		}
	})

	t.Run("an old Claude session is checked in Claude's own registry", func(t *testing.T) {
		config := t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", config)
		registry := filepath.Join(config, "sessions")
		os.MkdirAll(registry, 0700)
		procs := map[int]fakeProc{9000050: {ppid: 1, command: "claude", start: lstart(at)}}
		useFakeProcs(t, procs)
		entry := func(name string, body any) {
			data, _ := json.Marshal(body)
			if err := os.WriteFile(filepath.Join(registry, name), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		// Claude writes its start time in UTC; ps prints it in local time.
		entry("9000050.json", map[string]any{"pid": 9000050, "sessionId": "claude-1", "procStart": at.UTC().Format("Mon Jan _2 15:04:05 2006")})
		entry("9000050.abcd.key", "not a session")
		if alive, why := harnessrt.ClaudeRegistryState("claude-1"); !alive || why != "" {
			t.Fatalf("a live registered owner reads alive %v (%q)", alive, why)
		}
		// Another session's entry says nothing about this one, which no live entry names.
		if alive, why := harnessrt.ClaudeRegistryState("claude-2"); alive || why != "" {
			t.Fatalf("an unlisted session reads alive %v (%q), want stopped", alive, why)
		}
		procs[9000050] = fakeProc{ppid: 1, command: "claude", start: lstart(at.Add(time.Hour))}
		if alive, why := harnessrt.ClaudeRegistryState("claude-1"); alive || why != "" {
			t.Fatalf("a reused pid reads alive %v (%q), want stopped", alive, why)
		}
		delete(procs, 9000050)
		if alive, why := harnessrt.ClaudeRegistryState("claude-1"); alive || why != "" {
			t.Fatalf("a gone owner reads alive %v (%q), want stopped", alive, why)
		}
		// A running entry whose start cannot be compared might be the owner.
		entry("self.json", map[string]any{"pid": self, "sessionId": "claude-3", "procStart": "sometime"})
		if alive, why := harnessrt.ClaudeRegistryState("claude-3"); alive || !strings.Contains(why, "cannot tell") {
			t.Fatalf("an unreadable start reads alive %v (%q), want unknown", alive, why)
		}
		os.Remove(filepath.Join(registry, "self.json"))
		// A broken entry might be the owner too.
		os.WriteFile(filepath.Join(registry, "9000060.json"), []byte("{not json"), 0600)
		if alive, why := harnessrt.ClaudeRegistryState("claude-1"); alive || !strings.Contains(why, "cannot tell") {
			t.Fatalf("a broken entry reads alive %v (%q), want unknown", alive, why)
		}
		// No registry at all proves nothing.
		t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
		if alive, why := harnessrt.ClaudeRegistryState("claude-1"); alive || !strings.Contains(why, "cannot tell") {
			t.Fatalf("a missing registry reads alive %v (%q), want unknown", alive, why)
		}
	})
}

// The chains a probe of Claude Code showed: a terminal conversation, a background one, and a
// forked one that runs as the versioned file under the process that hosts its terminal.
func TestFindTakesTheClaudeCodeProcessUnderEveryName(t *testing.T) {
	started := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	at := lstart(started)
	// chain puts this test below a shell, and the shell below the given processes, first to last.
	chain := func(cmds ...string) map[int]fakeProc {
		procs := map[int]fakeProc{os.Getpid(): {ppid: 9800001, command: "/tmp/walkie.test", start: at}, 9800001: {ppid: 9800002, command: "/bin/zsh -c walkie say", start: at}}
		for i, cmd := range cmds {
			next := 9800003 + i
			if i == len(cmds)-1 {
				next = 1
			}
			procs[9800002+i] = fakeProc{ppid: next, command: cmd, start: at}
		}
		return procs
	}
	const versioned = "/home/someone/.local/share/claude/versions/2.1.345 --session-id new-id --fork-session --resume old-id"
	for _, tc := range []struct {
		name string
		cmds []string
	}{
		{"terminal", []string{"/home/someone/.local/bin/claude"}},
		{"background", []string{"claude bg-spare", "claude --bg-pty-host", "claude daemon run"}},
		{"versioned", []string{versioned, "claude --bg-pty-host", "claude daemon run"}},
	} {
		useFakeProcs(t, chain(tc.cmds...))
		// The conversation's own process sits right above the shell in every chain.
		if rec, err := ownership.Find("Claude Code"); err != nil || rec.Pid != 9800002 {
			t.Errorf("%s: Find gave %+v (%v), want the conversation's process 9800002", tc.name, rec, err)
		}
	}

	d := t.TempDir()
	record := func(pid int) {
		data, _ := json.Marshal(ownership.Record{Pid: pid, Start: started.Unix()})
		if err := os.WriteFile(filepath.Join(d, "harness-pid"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	procs := chain(versioned, "claude --bg-pty-host", "claude daemon run")
	procs[9800010] = fakeProc{ppid: 1, command: "/home/someone/.local/bin/claude --resume other-id", start: at}
	useFakeProcs(t, procs)
	// An older walkie passed the versioned file by and recorded the host above it. That
	// session is still this conversation's own.
	record(9800003)
	if ownership.HeldByOther(d, "Claude Code") {
		t.Error("a session recorded with the host of this conversation reads as held by another process")
	}
	// A live Claude Code process of another conversation still holds its session.
	record(9800010)
	if !ownership.HeldByOther(d, "Claude Code") {
		t.Error("a session of another live Claude Code process reads as this conversation's")
	}
	// So does the claude above a caller that runs as plain claude, not under the versioned name.
	useFakeProcs(t, chain("/home/someone/.local/bin/claude", "/home/someone/.local/bin/claude --resume other-id"))
	record(9800003)
	if !ownership.HeldByOther(d, "Claude Code") {
		t.Error("a session of the claude above a plain claude caller reads as the caller's")
	}
}

func TestHarnessRuntimeRebindPutsBackNoOwner(t *testing.T) {
	// An old session had no owner record. When its new id cannot be written, it goes back to
	// having none, so it is never tied to the new process under the old id.
	dir := t.TempDir()
	d := filepath.Join(dir, "sessions", "1")
	os.MkdirAll(d, 0700)
	os.WriteFile(filepath.Join(d, "harness"), []byte("Claude Code\n"), 0600)
	os.WriteFile(filepath.Join(d, "harness-id"), []byte("old-id\n"), 0600)
	old := ownership.WriteBinding
	t.Cleanup(func() { ownership.WriteBinding = old })
	ownership.WriteBinding = func(path, data string) error {
		if filepath.Base(path) == "harness-id" {
			return errors.New("disk full")
		}
		return old(path, data)
	}
	c := &cli{Env: clienv.Env{Dir: dir}}
	err := harnessrt.RebindSession(&c.Env, 1, harnessrt.SessionOwner{ID: "old-id"}, harnessrt.SessionOwner{ID: "new-id", Evidence: `{"pid":9000201,"start":1}`})
	if err == nil || !strings.Contains(err.Error(), "still names old-id") {
		t.Fatalf("rebind: %v, want an error naming old-id", err)
	}
	if _, err := os.Stat(filepath.Join(d, "owner")); !os.IsNotExist(err) {
		t.Fatalf("the owner record stayed after a failed move: %v", err)
	}
	if got := readSessionFile(t, dir, 1, "harness-id"); got != "old-id\n" {
		t.Fatalf("harness-id became %q", got)
	}
}

// A conversation relaunched in a new process keeps its id, so its first start gets its own
// session back. The owner record has to follow it there, or the daemon would call the live
// session stopped.
func TestStartForAnOwnedSessionRecordsTheCurrentProcess(t *testing.T) {
	const dead = `{"pid":9100001,"start":1}`
	for _, tc := range []struct {
		name, id string
		refresh  bool
	}{
		{name: "the same conversation takes the owner record", id: "conv-1", refresh: true},
		{name: "another conversation leaves it alone", id: "conv-2", refresh: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			serveTest(t, s, dir)
			clearHarnessEnv(t)
			if code, out, errOut := runTestCLI(t, dir, "start", "--harness", "Claude Code", "--harness-id", "conv-1"); code != 0 || strings.TrimSpace(out) != "1" {
				t.Fatalf("first start: exit %d (%q %q)", code, out, errOut)
			}
			d := filepath.Join(dir, "sessions", "1")
			statedir.WriteFile(filepath.Join(d, "owner"), dead+"\n")
			// A new conversation in the same folder now takes back a session whose owner is
			// gone. This row is about the owner record, so the session sits in another folder,
			// where no other conversation may take it.
			if !tc.refresh {
				statedir.WriteFile(filepath.Join(d, "start-dir"), t.TempDir()+"\n")
			}
			at := time.Date(2026, 11, 3, 16, 0, 0, 0, time.UTC)
			useFakeProcs(t, map[int]fakeProc{
				os.Getpid(): {ppid: 9000001, command: "/tmp/walkie.test", start: lstart(at)},
				9000001:     {ppid: 9000002, command: "/bin/zsh -c walkie start", start: lstart(at)},
				9000002:     {ppid: 1, command: "/Users/u/.local/bin/claude --resume " + tc.id, start: lstart(at)},
			})
			code, out, errOut := runTestCLI(t, dir, "start", "--harness", "Claude Code", "--harness-id", tc.id)
			if !tc.refresh {
				if got := strings.TrimSpace(statedir.SessionFile(d, "owner")); got != dead {
					t.Fatalf("owner = %q after a start from another conversation, want %q", got, dead)
				}
				return
			}
			if code != 0 || strings.TrimSpace(out) != "1" {
				t.Fatalf("start: exit %d (out %q err %q), want session 1", code, out, errOut)
			}
			var rec ownership.Record
			if err := json.Unmarshal([]byte(statedir.SessionFile(d, "owner")), &rec); err != nil {
				t.Fatalf("owner record unreadable: %v", err)
			}
			if rec.Pid != 9000002 {
				t.Fatalf("owner pid = %d, want the relaunched claude 9000002", rec.Pid)
			}
		})
	}
}

// The daemon keeps the parent of the command that started it, so session 2's agent sits above
// it. The daemon's resume for session 1, whose owner is gone, finds no agent: session 1's owner
// record stays as it was, and the resume still starts session 1's watcher.
func TestADaemonResumeNeverRecordsTheAgentAboveTheDaemon(t *testing.T) {
	r := newHarnessRig(t, "Claude Code")
	at := r.procs[newOwnerPid].start
	r.procs[os.Getpid()] = fakeProc{ppid: 9700001, command: "/tmp/walkie.test", start: at}
	r.procs[9700001] = fakeProc{ppid: 9700002, command: "/Users/u/.local/bin/walkie daemon /state", start: at}
	r.procs[9700002] = fakeProc{ppid: 9700003, command: "/Users/u/.local/bin/walkie watch 2 --stream", start: at}
	r.procs[9700003] = fakeProc{ppid: newOwnerPid, command: "/bin/zsh -c walkie", start: at}
	before := ownerFiles(t, r.dir, 1)
	if before["harness-pid"] == "" || before["owner"] == "" {
		t.Fatalf("the rig recorded no owner for session 1: %v", before)
	}
	code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--harness", "Claude Code", "--harness-id", "old-id")
	if after := ownerFiles(t, r.dir, 1); !maps.Equal(before, after) {
		t.Fatalf("session 1's owner moved (exit %d, %q %q):\nbefore %v\nafter  %v", code, out, errOut, before, after)
	}
	if code != 0 || r.execed == nil {
		t.Fatalf("exit %d (%q %q), exec %q; want session 1's watcher started", code, out, errOut, r.execed)
	}
}

// The daemon can run under a session's own agent, when that agent's watcher started it. Inside
// the daemon no agent is the caller, so that agent still counts as the session's live owner,
// even when its record names the process it ran in before.
func TestTheDaemonNeverReadsALiveOwnerAsGone(t *testing.T) {
	r := newHarnessRig(t, "Claude Code")
	at := r.procs[newOwnerPid].start
	r.procs[newOwnerPid] = fakeProc{ppid: 1, command: "/Users/u/.local/bin/claude --resume old-id", start: at}
	r.procs[os.Getpid()] = fakeProc{ppid: 9700002, command: "/Users/u/.local/bin/walkie daemon /state", start: at}
	r.procs[9700002] = fakeProc{ppid: 9700003, command: "/Users/u/.local/bin/walkie watch 1 --stream", start: at}
	r.procs[9700003] = fakeProc{ppid: newOwnerPid, command: "/bin/zsh -c walkie", start: at}
	c := &clienv.Env{Dir: r.dir}
	if rec, ok := ownership.SessionHarnessPID(c.SessionDir(1)); !ok || rec.Pid != oldOwnerPid {
		t.Fatalf("the rig's record %+v (%v), want the gone process %d", rec, ok, oldOwnerPid)
	}
	if got := harnessrt.TakeoverOwnerLive(c, 1); got != harnessrt.OwnerAlive {
		t.Fatalf("the takeover check says %v, want alive", got)
	}
	if got := harnessrt.RecoveryOwner(c)(1); got != harnessrt.OwnerAlive {
		t.Fatalf("the recovery check says %v, want alive", got)
	}
}

// The recorded harness process can come back under a new id. A resume from that process is its
// own: it takes the session back in place instead of being refused as still alive.
func TestADriftedOwnerResumesItsOwnSessionInPlace(t *testing.T) {
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	claudeUnderShell(t, at)
	rec, err := ownership.Of(9600002)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(rec)
	c := newCLI(t.TempDir())
	d := c.SessionDir(1)
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, "harness"), "Claude Code\n")
	statedir.WriteFile(filepath.Join(d, "harness-id"), "old\n")
	statedir.WriteFile(filepath.Join(d, "harness-pid"), string(data)+"\n")
	ident := harnessrt.Identity{Name: "Claude Code", ID: "new"}
	harnessrt.RefreshOwner(&c.Env, 1, ident)
	if got := strings.TrimSpace(statedir.SessionFile(d, "harness-id")); got != "new" {
		t.Fatalf("harness id %q, want the id this process reports", got)
	}
	if _, moves, why := harnessrt.TakeoverTarget(&c.Env, 1, ident); moves || why != "" {
		t.Fatalf("a resume from the owner still moves the session: moves %v, why %q", moves, why)
	}
}

// The owner's process reports a new id that session 2 already holds. The refresh runs from hooks
// on every turn, so it says nothing and writes nothing: session 1 keeps its old id.
func TestADriftedOwnerNeverTakesAnIDAnotherSessionHolds(t *testing.T) {
	claudeUnderShell(t, time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC))
	rec, err := ownership.Of(9600002)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(rec)
	c := newCLI(t.TempDir())
	one, two := c.SessionDir(1), c.SessionDir(2)
	for _, d := range []string{one, two} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	statedir.WriteFile(filepath.Join(one, "harness"), "Claude Code\n")
	statedir.WriteFile(filepath.Join(one, "harness-id"), "old\n")
	statedir.WriteFile(filepath.Join(one, "harness-pid"), string(data)+"\n")
	statedir.WriteFile(filepath.Join(two, "harness-id"), "new\n")
	wasOne, wasTwo := sessionFiles(t, one), sessionFiles(t, two)
	harnessrt.RefreshOwner(&c.Env, 1, harnessrt.Identity{Name: "Claude Code", ID: "new"})
	if !maps.Equal(sessionFiles(t, one), wasOne) || !maps.Equal(sessionFiles(t, two), wasTwo) {
		t.Fatalf("the refresh changed a session's files: session 1 names %q", strings.TrimSpace(statedir.SessionFile(one, "harness-id")))
	}
}

// Every caller of the move passes through RebindSession, so the id that session 2 holds is
// refused there too, even when the caller asked nothing first.
func TestRebindNeverTakesAnIDAnotherSessionHolds(t *testing.T) {
	c := newCLI(t.TempDir())
	one, two := c.SessionDir(1), c.SessionDir(2)
	for _, d := range []string{one, two} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	statedir.WriteFile(filepath.Join(one, "harness"), "Claude Code\n")
	statedir.WriteFile(filepath.Join(one, "harness-id"), "old\n")
	statedir.WriteFile(filepath.Join(one, "owner"), "old owner\n")
	statedir.WriteFile(filepath.Join(two, "harness-id"), "held\n")
	wasOne, wasTwo := sessionFiles(t, one), sessionFiles(t, two)
	from := harnessrt.SessionOwner{ID: "old", Evidence: "old owner"}
	err := harnessrt.RebindSession(&c.Env, 1, from, harnessrt.SessionOwner{ID: "held", Evidence: "new owner"})
	if err == nil || !strings.Contains(err.Error(), "session #2 already holds") {
		t.Fatalf("rebind error %v, want a refusal that names session 2", err)
	}
	if !maps.Equal(sessionFiles(t, one), wasOne) || !maps.Equal(sessionFiles(t, two), wasTwo) {
		t.Fatal("a refused rebind changed a session's files")
	}
}

// OpenCode serves every session from one process, so a shared pid proves nothing and the record
// stays as it was.
func TestADriftedOwnerOfAHarnessWalkieCannotCheckKeepsItsID(t *testing.T) {
	c := newCLI(t.TempDir())
	d := c.SessionDir(1)
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, "harness"), "OpenCode\n")
	statedir.WriteFile(filepath.Join(d, "harness-id"), "old\n")
	statedir.WriteFile(filepath.Join(d, "harness-pid"), `{"pid":9600002,"start":1}`+"\n")
	harnessrt.RefreshOwner(&c.Env, 1, harnessrt.Identity{Name: "OpenCode", ID: "new"})
	if got := strings.TrimSpace(statedir.SessionFile(d, "harness-id")); got != "old" {
		t.Fatalf("harness id %q, want the record untouched", got)
	}
}
