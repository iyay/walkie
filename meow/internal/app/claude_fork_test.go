package app

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/lifecycle"
	"walkie/internal/platform"
	"walkie/internal/queue"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// forkID is a made-up Claude session id. Each one holds a single digit, so no long run of digits.
func forkID(i int) string { return fmt.Sprintf("aaaaaaa%d-bbbb-4ccc-8ddd-eeeeeeeeeee%d", i, i) }

// continuedInLine is the record Claude Code writes in the transcript of conversation from when
// that conversation goes on under the id to.
func continuedInLine(from, to string) string {
	// A map of strings always turns into JSON, so there is no error to check.
	data, _ := json.Marshal(map[string]string{"type": "continued-in", "timestamp": "2026-12-11T09:00:00.000Z", "sessionId": from, "continuedInSessionId": to})
	return string(data)
}

// writeTranscript writes a transcript the way Claude Code keeps one: a message first, then the
// given records, then the records /background adds after a move.
func writeTranscript(t *testing.T, path string, records ...string) {
	t.Helper()
	lines := append([]string{`{"type":"user","message":{"content":"hello"}}`}, records...)
	lines = append(lines, `{"type":"last-prompt"}`, `{"type":"api-request-route"}`, `{"type":"cost-state"}`)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

// forkWorld is what one row of TestContinuesConversation may change: the caller, session 1, the
// throwaway Claude config folder and the caller's entry in Claude's own list.
type forkWorld struct {
	c      *cli
	config string
	entry  string
}

// transcript writes the transcript of id into one project folder of the config folder.
func (w forkWorld) transcript(t *testing.T, folder, id string, records ...string) {
	t.Helper()
	writeTranscript(t, filepath.Join(w.config, "projects", folder, id+".jsonl"), records...)
}

// decoy writes a transcript where a careless join of a bad id under project folder p would point,
// holding a record that would prove the fork. Folder p is made too, so that join can reach it. A
// NUL cannot be part of any file name, so that id gets no decoy.
func (w forkWorld) decoy(t *testing.T, id string, record string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(w.config, "projects", "p"), 0700); err != nil {
		t.Fatal(err)
	}
	if !strings.ContainsRune(id, 0) {
		w.transcript(t, "p", id, record)
	}
}

// The question gives a live owner's session to another conversation, so it says yes only when a
// chain of continued-in records leads from the session's harness-id to the caller's id and
// Claude's entry of the caller's process names that id. Every other row is a no, and no bad id
// ever becomes the name of a file that is read: each decoy below would prove the fork if it were.
func TestContinuesConversation(t *testing.T) {
	at := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	owner, caller := forkID(0), forkID(1)
	outside := t.TempDir()
	abs := filepath.Join(outside, "x")
	writeTranscript(t, abs+".jsonl", continuedInLine(abs, caller))
	chainOf := func(steps int) func(*testing.T, forkWorld) {
		return func(t *testing.T, w forkWorld) {
			ids := []string{owner}
			for i := 2; i <= steps; i++ {
				ids = append(ids, forkID(i))
			}
			ids = append(ids, caller)
			for i := 0; i+1 < len(ids); i++ {
				w.transcript(t, "p", ids[i], continuedInLine(ids[i], ids[i+1]))
			}
		}
	}
	and := func(first, then func(*testing.T, forkWorld)) func(*testing.T, forkWorld) {
		return func(t *testing.T, w forkWorld) { first(t, w); then(t, w) }
	}
	write := func(path func(forkWorld) string, body string) func(*testing.T, forkWorld) {
		return func(t *testing.T, w forkWorld) {
			if err := os.WriteFile(path(w), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	entry := func(w forkWorld) string { return w.entry }
	type row struct {
		name    string
		setup   func(*testing.T, forkWorld)
		harness string // the caller's harness; empty means Claude Code
		caller  string // the caller's id; empty means caller, "-" means none
		owner   string // session 1's harness-id; empty means owner, "-" means none
		want    bool
	}
	rows := []row{
		{name: "a chain of 1 step", setup: chainOf(1), want: true},
		{name: "a chain of 8 steps", setup: chainOf(8), want: true},
		{name: "a chain of 9 steps", setup: chainOf(9)},
		{name: "a record with no list entry", setup: and(chainOf(1), func(t *testing.T, w forkWorld) {
			if err := os.Remove(w.entry); err != nil {
				t.Fatal(err)
			}
		})},
		{name: "a record and an entry that names the session's own id", setup: and(chainOf(1), func(t *testing.T, _ forkWorld) {
			claudeEntry(t, 9600002, owner, at)
		})},
		{name: "a list entry with no record", setup: func(t *testing.T, w forkWorld) { w.transcript(t, "p", owner) }},
		{name: "an entry of another process", setup: and(chainOf(1), write(entry, `{"pid":9600099,"sessionId":"`+caller+`","procStart":"`+at.Format("Mon Jan _2 15:04:05 2006")+`"}`))},
		{name: "an entry of an earlier process with the same pid", setup: and(chainOf(1), func(t *testing.T, _ forkWorld) {
			claudeEntry(t, 9600002, caller, at.Add(-time.Hour))
		})},
		{name: "a broken entry", setup: and(chainOf(1), write(entry, "{not json"))},
		{name: "a chain that ends at another id", setup: func(t *testing.T, w forkWorld) {
			w.transcript(t, "p", owner, continuedInLine(owner, forkID(2)))
		}},
		{name: "a chain that loops back to the session's own id", caller: owner, setup: func(t *testing.T, w forkWorld) {
			w.transcript(t, "p", owner, continuedInLine(owner, forkID(2)))
			w.transcript(t, "p", forkID(2), continuedInLine(forkID(2), owner))
		}},
		{name: "a record whose sessionId is not its transcript's id", setup: func(t *testing.T, w forkWorld) {
			w.transcript(t, "p", owner, continuedInLine(forkID(2), caller))
		}},
		{name: "a record before the last 64 KiB", setup: func(t *testing.T, w forkWorld) {
			later := strings.Split(strings.Repeat(`{"type":"assistant","message":{"content":"working"}}`+"\n", 1500), "\n")
			w.transcript(t, "p", owner, append([]string{continuedInLine(owner, caller)}, later...)...)
		}},
		{name: "a record whose line starts before the last 64 KiB", setup: func(t *testing.T, w forkWorld) {
			// The tail starts exactly at the record, so only the start of its line is cut off.
			record := continuedInLine(owner, caller)
			head, foot := `{"type":"cost-state","pad":"`, `"}`
			pad := head + strings.Repeat("x", 64<<10-len(record)-2-len(head)-len(foot)) + foot
			path := filepath.Join(w.config, "projects", "p", owner+".jsonl")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(`{"type":"user"}`+record+"\n"+pad+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "two transcripts with one id", setup: func(t *testing.T, w forkWorld) {
			w.transcript(t, "p", owner, continuedInLine(owner, caller))
			w.transcript(t, "q", owner, continuedInLine(owner, caller))
		}},
		{name: "two records that name different ids", setup: func(t *testing.T, w forkWorld) {
			w.transcript(t, "p", owner, continuedInLine(owner, forkID(2)), continuedInLine(owner, caller))
		}},
		{name: "a transcript that links out of the config folder", setup: func(t *testing.T, w forkWorld) {
			target := filepath.Join(t.TempDir(), owner+".jsonl")
			writeTranscript(t, target, continuedInLine(owner, caller))
			if err := os.MkdirAll(filepath.Join(w.config, "projects", "p"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(w.config, "projects", "p", owner+".jsonl")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a project folder that links out of the config folder", setup: func(t *testing.T, w forkWorld) {
			target := t.TempDir()
			writeTranscript(t, filepath.Join(target, owner+".jsonl"), continuedInLine(owner, caller))
			if err := os.MkdirAll(filepath.Join(w.config, "projects"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(w.config, "projects", "q")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a session of another harness", setup: and(chainOf(1), write(func(w forkWorld) string { return filepath.Join(w.c.SessionDir(1), "harness") }, "OMP\n"))},
		{name: "a caller of another harness", harness: "OMP", setup: chainOf(1)},
		{name: "a caller acting for another session", setup: and(chainOf(1), func(_ *testing.T, w forkWorld) { w.c.OnBehalf = true })},
		{name: "an empty caller id", caller: "-", setup: chainOf(1)},
		{name: "a session with no harness-id", owner: "-", setup: chainOf(1)},
	}
	for _, bad := range []struct{ name, id string }{
		{"../x", "../x"},
		{"an absolute path", abs},
		{"an id with a slash", "x/y"},
		{"an id with a NUL", forkID(5) + "\x00"},
		{"a uuid in upper case", strings.ToUpper(forkID(5))},
		{"a uuid with a trailing newline", forkID(5) + "\n"},
	} {
		rows = append(rows,
			row{name: "the caller's id is " + bad.name, caller: bad.id, setup: func(t *testing.T, w forkWorld) {
				w.transcript(t, "p", owner, continuedInLine(owner, bad.id))
			}},
			row{name: "the session's harness-id is " + bad.name, owner: bad.id, setup: func(t *testing.T, w forkWorld) {
				w.decoy(t, bad.id, continuedInLine(bad.id, caller))
			}},
			row{name: "the id in a record is " + bad.name, setup: func(t *testing.T, w forkWorld) {
				w.transcript(t, "p", owner, continuedInLine(owner, bad.id))
				w.decoy(t, bad.id, continuedInLine(bad.id, caller))
			}},
		)
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			claudeUnderShell(t, at)
			w := forkWorld{entry: useClaudeList(t), config: os.Getenv("CLAUDE_CONFIG_DIR")}
			c, d := claimedSession(t)
			w.c = c
			harness, id, from := "Claude Code", caller, owner
			if tc.harness != "" {
				harness = tc.harness
			}
			if tc.caller == "-" {
				id = ""
			} else if tc.caller != "" {
				id = tc.caller
			}
			if tc.owner == "-" {
				from = ""
			} else if tc.owner != "" {
				from = tc.owner
			}
			statedir.WriteFile(filepath.Join(d, "harness-id"), from+"\n")
			claudeEntry(t, 9600002, id, at)
			tc.setup(t, w)
			if got := harnessrt.ContinuesConversation(&c.Env, 1, harness, id); got != tc.want {
				t.Fatalf("continues the session's conversation: %v, want %v", got, tc.want)
			}
		})
	}
}

// The read only changes what a refusal says. It says yes only for a Claude Code session whose
// recorded process still runs and whose own entry in Claude's list names the session's id and
// says "kind":"bg". Any doubt is a no, and the doors then answer as they did before.
func TestRunsInBackground(t *testing.T) {
	at, later := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC), time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	entry := func(id string, start time.Time, kind string) func(*testing.T, string) {
		return func(t *testing.T, _ string) { listEntry(t, forkNewClaude, id, start, kind) }
	}
	inSession := func(name string) func(string) string { return func(d string) string { return filepath.Join(d, name) } }
	entryFile := func(string) string {
		return filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions", strconv.Itoa(forkNewClaude)+".json")
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, d string)
		want  bool
	}{
		{"a background process of the session", func(*testing.T, string) {}, true},
		{"a session of another harness", putFile(inSession("harness"), "OMP\n"), false},
		{"no recorded process", putFile(inSession("harness-pid"), ""), false},
		{"no harness-id and an entry with no id", func(t *testing.T, d string) { putFile(inSession("harness-id"), "")(t, d); entry("", at, "bg")(t, d) }, false},
		{"no entry", putFile(entryFile, ""), false},
		{"a broken entry", putFile(entryFile, "{not json"), false},
		{"an entry of another conversation", entry(forkID(2), at, "bg"), false},
		{"an entry with no kind", entry(forkID(1), at, ""), false},
		{"an entry of another kind", entry(forkID(1), at, "interactive"), false},
		{"a recorded process that is gone", func(t *testing.T, _ string) { useFakeProcs(t, map[int]fakeProc{}) }, false},
		{"a pid another process holds now", func(t *testing.T, d string) {
			useFakeProcs(t, map[int]fakeProc{forkNewClaude: {ppid: 1, command: "claude bg-spare", start: lstart(later)}})
			entry(forkID(1), later, "bg")(t, d)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, d := claimedSession(t)
			inBackground(t, d, "bg")
			tc.setup(t, d)
			if got := harnessrt.RunsInBackground(d); got != tc.want {
				t.Fatalf("runs in the background: %v, want %v", got, tc.want)
			}
		})
	}
}

// putFile writes body to the file path names in session folder d, or removes that file when body
// is empty.
func putFile(path func(d string) string, body string) func(t *testing.T, d string) {
	return func(t *testing.T, d string) {
		err := os.Remove(path(d))
		if body != "" {
			err = os.WriteFile(path(d), []byte(body), 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// The pids of the fork rig. Each sits far above any real pid, so only the fake process table
// knows them and no signal can reach a real process.
const forkOldClaude, forkNewClaude, forkOldWatcher = 9800002, 9600002, 9700060

// forkRig is handOverRig's paused session #1, whose old Claude Code process still runs in tmux
// pane %5 and whose old watcher still runs. Claude Code moved that conversation to a new id in a
// new process, and this test runs below that new process as its conversation.
type forkRig struct {
	*handOverRig
	owner, caller string
	// stopped is every pid a stop signalled, and idAtStop is session 1's harness-id at that moment.
	stopped  []int
	idAtStop []string
	execed   []string
}

func newForkRig(t *testing.T) *forkRig {
	t.Helper()
	r := &forkRig{handOverRig: newHandOverRig(t, `{"backend":"tmux","pane":"%5"}`), owner: forkID(0), caller: forkID(1)}
	statedir.WriteFile(filepath.Join(r.d, "harness-id"), r.owner+"\n")
	statedir.WriteFile(filepath.Join(r.d, "watch.pid"), strconv.Itoa(forkOldWatcher)+"\n")
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		forkOldClaude: {ppid: 9800003, command: "claude", start: lstart(at)},
		9800003:       {ppid: 1, command: "-zsh", start: lstart(at)},
		os.Getpid():   {ppid: 9600001, command: "/tmp/walkie.test", start: lstart(at)},
		9600001:       {ppid: forkNewClaude, command: "/bin/zsh -c walkie", start: lstart(at)},
		forkNewClaude: {ppid: 1, command: "claude bg-spare", start: lstart(at)},
	})
	useClaudeList(t)
	claimClock(t, nil)
	claudeEntry(t, forkNewClaude, r.caller, at)
	writeTranscript(t, filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p", r.owner+".jsonl"), continuedInLine(r.owner, r.caller))
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("CLAUDE_CODE_SESSION_ID", r.caller)
	oldKiller, oldExec := platform.PIDKillerFor, lifecycle.ResumeExec
	platform.PIDKillerFor = func() platform.PIDKiller {
		return platform.PIDKiller{
			Command: func(pid int) string {
				if pid == forkOldWatcher {
					return "walkie watch 1"
				}
				return ""
			},
			Kill: func(pid int) error {
				r.stopped = append(r.stopped, pid)
				r.idAtStop = append(r.idAtStop, strings.TrimSpace(statedir.SessionFile(r.d, "harness-id")))
				return nil
			},
		}
	}
	lifecycle.ResumeExec = func(argv []string) error { r.execed = argv[1:]; return nil }
	t.Cleanup(func() { platform.PIDKillerFor, lifecycle.ResumeExec = oldKiller, oldExec })
	return r
}

// moved checks what a door that moved session 1 leaves: the move line, nothing handed to the
// daemon, the caller's id and process on record, and one stop that went to the old watcher while
// the old conversation still owned the session.
func (r *forkRig) moved(t *testing.T, out string) {
	t.Helper()
	if line := "session #1: moved from Claude Code session " + r.owner + " to this session\n"; !strings.Contains(out, line) {
		t.Fatalf("printed %q, want the line %q", out, line)
	}
	r.s.wakes.Wait()
	if strings.Contains(out, "Handed to walkie") || len(r.typed) != 0 {
		t.Fatalf("handed to the daemon: printed %q, typed %q", out, r.typed)
	}
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	process := `{"pid":` + strconv.Itoa(forkNewClaude) + `,"start":` + strconv.FormatInt(at.Unix(), 10) + "}\n"
	for name, want := range map[string]string{"harness-id": r.caller + "\n", "harness-pid": process, "owner": process} {
		if got := statedir.SessionFile(r.d, name); got != want {
			t.Fatalf("%s holds %q, want %q", name, got, want)
		}
	}
	if len(r.stopped) != 1 || r.stopped[0] != forkOldWatcher || r.idAtStop[0] != r.owner {
		t.Fatalf("stopped %v while the session named %v; want only the old watcher, while it named %s", r.stopped, r.idAtStop, r.owner)
	}
}

// Each door the conversation Claude Code moved session 1's conversation to comes back through
// moves the session to it, with nothing typed into the old pane, and then goes on as the
// owner's: a resume wakes the paused watcher here, and a watch says the session is paused.
func TestAForkedConversationTakesItsSessionThroughEachDoor(t *testing.T) {
	for _, door := range []struct {
		args []string
		code int
		// execed is the watcher command the door ran, empty for none.
		execed string
		// errOut is what the door prints on its error output.
		errOut string
	}{
		{[]string{"resume", "1"}, 0, "watch 1 --resumed", ""},
		{[]string{"resume", "1", "--stream"}, 0, "watch 1 --resumed --stream", ""},
		{[]string{"resume"}, 0, "watch 1 --resumed", ""},
		{[]string{"watch", "1"}, 1, "", "session #1 is paused; run walkie resume 1 to wake its watcher\n"},
	} {
		t.Run(strings.Join(door.args, " "), func(t *testing.T) {
			r := newForkRig(t)
			code, out, errOut := runTestCLI(t, r.dir, door.args...)
			if code != door.code || strings.Join(r.execed, " ") != door.execed || errOut != door.errOut {
				t.Fatalf("exit %d, ran %q (out %q err %q); want exit %d, %q and err %q", code, r.execed, out, errOut, door.code, door.execed, door.errOut)
			}
			r.moved(t, out)
			_, err := os.Stat(filepath.Join(r.d, "stop"))
			if paused := err == nil; paused != (door.execed == "") {
				t.Fatalf("paused %v after the door, want paused only when no watcher ran", paused)
			}
		})
	}
}

// A conversation that no continued-in record leads to is treated at each door as before: a
// resume goes to the daemon or lists the sessions, a watch is turned away, and the session
// keeps its owner and its watcher.
func TestAConversationThatContinuesNoSessionIsTreatedAsBefore(t *testing.T) {
	for _, door := range []struct {
		args []string
		code int
		// line is what the door printed before this plan.
		line string
	}{
		{[]string{"resume", "1"}, 0, "Handed to walkie; it types the resume into #1's pane when it is idle.\n"},
		{[]string{"resume", "1", "--stream"}, 0, "Handed to walkie; it types the resume into #1's pane when it is idle.\n"},
		{[]string{"resume"}, 3, "REUSE AVAILABLE\n"},
		{[]string{"watch", "1"}, 1, anotherConversation("1") + "\n"},
	} {
		t.Run(strings.Join(door.args, " "), func(t *testing.T) {
			r := newForkRig(t)
			if err := os.Remove(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p", r.owner+".jsonl")); err != nil {
				t.Fatal(err)
			}
			owner := func() string {
				return statedir.SessionFile(r.d, "harness-id") + statedir.SessionFile(r.d, "harness-pid") + statedir.SessionFile(r.d, "owner")
			}
			before := owner()
			code, out, errOut := runTestCLI(t, r.dir, door.args...)
			r.s.wakes.Wait()
			if code != door.code || !strings.Contains(out+errOut, door.line) || strings.Contains(out, "moved from") {
				t.Fatalf("exit %d (out %q err %q), want exit %d and %q", code, out, errOut, door.code, door.line)
			}
			if after := owner(); after != before || !strings.HasPrefix(before, r.owner+"\n{") {
				t.Fatalf("the owner on record became %q, want %q", after, before)
			}
			if len(r.stopped) != 0 {
				t.Fatalf("stopped %v, want no stop", r.stopped)
			}
		})
	}
}

// A move read the session's owner before it took the takeover lock. When another move changed
// the owner in that time, this one is stale: it changes nothing and stops no watcher, so it
// never undoes the newer move.
func TestAMoveFromAnOwnerThatChangedMeanwhileChangesNothing(t *testing.T) {
	r := newForkRig(t)
	before := statedir.SessionFile(r.d, "harness-id") + statedir.SessionFile(r.d, "owner")
	c := &clienv.Env{Dir: r.dir, Out: io.Discard, Err: io.Discard}
	stale := harnessrt.SessionOwner{ID: forkID(3), Evidence: strings.TrimSpace(statedir.SessionFile(r.d, "owner"))}
	if queue.MoveToNewConversation(c, 1, stale, harnessrt.SessionOwner{ID: r.caller, Evidence: stale.Evidence}) {
		t.Fatal("a stale move went through")
	}
	if after := statedir.SessionFile(r.d, "harness-id") + statedir.SessionFile(r.d, "owner"); after != before || len(r.stopped) != 0 {
		t.Fatalf("the session became %q and %v was stopped; want %q and no stop", after, r.stopped, before)
	}
}

// listEntry writes Claude's list entry of process pid the way claudeEntry does, with the kind
// Claude gives the process. An empty kind leaves it out.
func listEntry(t *testing.T, pid int, id string, at time.Time, kind string) {
	t.Helper()
	path := claudeEntry(t, pid, id, at)
	if kind == "" {
		return
	}
	// A map of plain values always turns into JSON, so there is no error to check.
	data, _ := json.Marshal(map[string]any{"pid": pid, "sessionId": id, "procStart": at.UTC().Format("Mon Jan _2 15:04:05 2006"), "kind": kind})
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

// inBackground leaves session folder d the way a move leaves it: Claude Code runs the session's
// conversation, now forkID(1), in process forkNewClaude outside every terminal, and its entry
// in Claude's list has the given kind. The old process still runs in tmux pane %5. The pane
// record stays as the rig wrote it, so it names that old pane or no pane at all: whatever walkie
// typed there would go to the old conversation or to nobody.
func inBackground(t *testing.T, d, kind string) {
	t.Helper()
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		forkOldClaude: {ppid: 9800003, command: "claude", start: lstart(at)},
		9800003:       {ppid: 1, command: "-zsh", start: lstart(at)},
		forkNewClaude: {ppid: 1, command: "claude bg-spare", start: lstart(at)},
	})
	useClaudeList(t)
	listEntry(t, forkNewClaude, forkID(1), at, kind)
	process := `{"pid":` + strconv.Itoa(forkNewClaude) + `,"start":` + strconv.FormatInt(at.Unix(), 10) + "}\n"
	statedir.WriteFile(filepath.Join(d, "harness-id"), forkID(1)+"\n")
	statedir.WriteFile(filepath.Join(d, "harness-pid"), process)
	statedir.WriteFile(filepath.Join(d, "owner"), process)
}

// groupLines is every text walkie sent to the rig's group, without the fake's own prefix.
func groupLines(nc *newCatch) []string {
	var out []string
	for _, line := range nc.wa.sentLines() {
		if text, ok := strings.CutPrefix(line, "text "+nc.group+" "); ok {
			out = append(out, text)
		}
	}
	return out
}

// backgroundDoor is one of the doors that would type into a session's pane: its rig, the word
// the user sends, and the one line the user should read back.
type backgroundDoor struct {
	name string
	// rig makes session 1. launches counts the agents it started, nil for a rig with no launcher.
	rig func(t *testing.T) (nc *newCatch, launches func() int)
	// send sends the door's word and gives back every line the user read.
	send func(t *testing.T, nc *newCatch) []string
	// background is the line for a conversation in a background process; today is the line, or
	// its start, that the door gave before for a session with no pane record. An empty today
	// means that session never reaches the door.
	background, today string
}

// The doors that would type into a session's pane, each with its own word.
var backgroundDoors = []backgroundDoor{
	{
		name:       "/new",
		rig:        func(t *testing.T) (*newCatch, func() int) { return newCatchFixture(t), nil },
		send:       func(_ *testing.T, nc *newCatch) []string { nc.send("/new"); return groupLines(nc) },
		background: "/new: cannot do it here; the conversation runs in a background process walkie cannot type into.",
		today:      "/new: cannot do it here; walkie does not know the agent's terminal.",
	},
	{
		name: "/new in a By project workspace",
		rig: func(t *testing.T) (*newCatch, func() int) {
			fr := newFallbackRig(t)
			return fr.newCatch, func() int { return len(fr.rec.launched) + len(fr.killed) }
		},
		send:       func(_ *testing.T, nc *newCatch) []string { nc.send("/new"); return groupLines(nc) },
		background: "/new: cannot do it here; the conversation runs in a background process walkie cannot type into.",
		// With no pane record walkie does not know which terminal to start a new agent in.
		today: "/new: could not start a new agent: walkie cannot start a new agent",
	},
	{
		// The steer rig's screen shows a turn at work, so an Esc would go to any pane walkie owns.
		name:       "steer",
		rig:        func(t *testing.T) (*newCatch, func() int) { return newSteerRig(t).newCatch, nil },
		send:       func(_ *testing.T, nc *newCatch) []string { nc.send("steer stop"); return groupLines(nc) },
		background: "steer: the conversation runs in a background process walkie cannot type into; queued as a normal message.",
		today:      steerFallback,
	},
	{
		name:       "/compact",
		rig:        func(t *testing.T) (*newCatch, func() int) { return compactRig(t), nil },
		send:       func(_ *testing.T, nc *newCatch) []string { nc.send("/compact"); return groupLines(nc) },
		background: "/compact: the conversation runs in a background process walkie cannot type into.",
		today:      "/compact: the agent does not seem to run in its pane; type /compact in its terminal.",
	},
	{
		name: "resume from the group",
		rig:  func(t *testing.T) (*newCatch, func() int) { return pausedCatch(t), nil },
		send: func(_ *testing.T, nc *newCatch) []string {
			nc.send("resume")
			nc.s.wakes.Wait()
			return groupLines(nc)
		},
		background: "Session #1 (Claude Code) cannot be reached: it runs in a background process walkie cannot type into.",
		today:      "Session #1 (Claude Code) cannot be reached from WhatsApp. Type /walkie resume 1 in its own terminal.",
	},
	{
		// A plain terminal is not the owner, so walkie resume hands the resume to the daemon,
		// which would type it into the session's pane.
		name: "resume handed over from a terminal",
		rig: func(t *testing.T) (*newCatch, func() int) {
			nc := pausedCatch(t)
			serveTest(t, nc.s, nc.dir)
			return nc, nil
		},
		send: func(t *testing.T, nc *newCatch) []string {
			_, out, errOut := runTestCLI(t, nc.dir, "resume", "1")
			nc.s.wakes.Wait()
			var lines []string
			for _, line := range strings.Split(out+errOut, "\n") {
				if line = strings.TrimSpace(line); line != "" {
					lines = append(lines, line)
				}
			}
			return append(lines, groupLines(nc)...)
		},
		background: "Session #1 (Claude Code) cannot be reached: it runs in a background process walkie cannot type into.",
		// With no pane record a resume is never handed over. TestResumeFromANonOwnerHandsOverToTheOwnersPane
		// keeps the line for a pane walkie cannot use.
	},
}

// pausedCatch is the /new rig's session paused, with its owner on record, as a resume needs.
func pausedCatch(t *testing.T) *newCatch {
	t.Helper()
	nc := newCatchFixture(t)
	d := filepath.Join(nc.dir, "sessions", "1")
	statedir.WriteFile(filepath.Join(d, "stop"), "")
	statedir.WriteFile(filepath.Join(d, "owner"), statedir.SessionFile(d, "harness-pid"))
	return nc
}

// A conversation Claude Code runs in a background process has no pane that feeds it. So each
// door that would type for it answers with one line that says so, types nothing, and starts no
// agent in its place. The line fits one chat line for a session with a two-digit number too.
func TestADoorTypesNothingForAConversationInTheBackground(t *testing.T) {
	for _, door := range backgroundDoors {
		t.Run(door.name, func(t *testing.T) {
			nc, launches := door.rig(t)
			inBackground(t, filepath.Join(nc.dir, "sessions", "1"), "bg")
			answeredWithoutTyping(t, nc, launches, door.send(t, nc), door.background)
			long := strings.ReplaceAll("*walkie:* "+door.background, "#1 ", "#12 ")
			if n := utf8.RuneCountInString(long); n > wire.MaxLine {
				t.Fatalf("%q is %d runes long, more than %d", long, n, wire.MaxLine)
			}
		})
	}
}

// A session with no pane record and no background process gets the line each door gave before.
func TestADoorWithNoPaneAndNoBackgroundProcessAnswersAsBefore(t *testing.T) {
	for _, door := range backgroundDoors {
		if door.today == "" {
			continue
		}
		t.Run(door.name, func(t *testing.T) {
			nc, launches := door.rig(t)
			useClaudeList(t)
			if err := os.Remove(filepath.Join(nc.dir, "sessions", "1", "pane")); err != nil {
				t.Fatal(err)
			}
			answeredWithoutTyping(t, nc, launches, door.send(t, nc), door.today)
		})
	}
}

// An order and a steer for a conversation in a background process still reach its agent: the
// watcher takes both from the daemon as for any session, the steer first, and nothing is typed.
func TestABackgroundConversationStillGetsItsOrdersThroughTheWatcher(t *testing.T) {
	r := newSteerRig(t)
	inBackground(t, filepath.Join(r.dir, "sessions", "1"), "bg")
	sock := serveTest(t, r.s, r.dir)
	// Each message has its own id, so the second is not taken for the first sent again.
	r.s.onMessage(wire.InMsg{Chat: r.group, ID: "M1", Text: "run the tests"})
	r.s.onMessage(wire.InMsg{Chat: r.group, ID: "M2", Text: "steer stop"})
	c, rd := waitConn(t, sock, "wait", 1)
	got := nextLine(t, c, rd)
	var texts []string
	for _, item := range got.Items {
		texts = append(texts, item.Text)
	}
	if !got.OK || strings.Join(texts, "|") != "stop|run the tests" {
		t.Fatalf("the watcher got %+v, want the steer and then the order", got)
	}
	if len(r.typed) != 0 {
		t.Fatalf("typed %q", r.typed)
	}
}

// answeredWithoutTyping checks that a door gave the user the one line want, or a line that
// starts with it after walkie's mark, typed nothing, and started and stopped no process.
func answeredWithoutTyping(t *testing.T, nc *newCatch, launches func() int, lines []string, want string) {
	t.Helper()
	if len(lines) != 1 || !strings.HasPrefix(strings.TrimPrefix(lines[0], "*walkie:* "), want) {
		t.Fatalf("the user read %q, want one line %q", lines, want)
	}
	if len(nc.typed) != 0 {
		t.Fatalf("typed %q", nc.typed)
	}
	if launches != nil && launches() != 0 {
		t.Fatalf("started or stopped %d processes, want none", launches())
	}
}

// A resume with no number from a conversation that carries on two sessions' conversations
// cannot tell which one is its own, so it moves neither and answers as before.
func TestResumeWithNoNumberMovesNeitherOfTwoContinuedSessions(t *testing.T) {
	r := newForkRig(t)
	two := filepath.Join(r.dir, "sessions", "2")
	if err := os.MkdirAll(two, 0700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(two, "harness"), "Claude Code\n")
	statedir.WriteFile(filepath.Join(two, "harness-id"), forkID(2)+"\n")
	writeTranscript(t, filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p", forkID(2)+".jsonl"), continuedInLine(forkID(2), r.caller))
	code, out, errOut := runTestCLI(t, r.dir, "resume")
	if code != 3 || !strings.HasPrefix(out, "REUSE AVAILABLE\n") || strings.Contains(out, "moved from") {
		t.Fatalf("exit %d (out %q err %q), want the list as before", code, out, errOut)
	}
	if one, other := strings.TrimSpace(statedir.SessionFile(r.d, "harness-id")), strings.TrimSpace(statedir.SessionFile(two, "harness-id")); one != r.owner || other != forkID(2) || len(r.stopped) != 0 {
		t.Fatalf("sessions now name %s and %s, stopped %v; want both as they were and no stop", one, other, r.stopped)
	}
}
