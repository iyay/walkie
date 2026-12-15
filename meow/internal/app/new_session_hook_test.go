package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/watching"
)

// newSessionAt is the start time every fake process here has.
var newSessionAt = time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)

// newSessionFixture makes session n of Claude Code with id "old", owned by harness process pid.
func newSessionFixture(t *testing.T, dir string, n, pid int, start int64) {
	t.Helper()
	d := filepath.Join(dir, "sessions", strconv.Itoa(n))
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"group":       "120363@g.us\n",
		"harness":     "Claude Code\n",
		"harness-id":  "old\n",
		"owner":       `{"pid":` + strconv.Itoa(pid) + `,"start":` + strconv.FormatInt(start, 10) + `}` + "\n",
		"harness-pid": `{"pid":` + strconv.Itoa(pid) + `,"start":` + strconv.FormatInt(start, 10) + `}` + "\n",
	} {
		statedir.WriteFile(filepath.Join(d, name), data)
	}
}

// runNewSession feeds one hook payload to walkie new-session and returns its output.
func runNewSession(t *testing.T, dir, payload string) (int, string) {
	t.Helper()
	var out strings.Builder
	c := &cli{Env: clienv.Env{Dir: dir, In: strings.NewReader(payload), Out: &out, Err: &out}}
	code := watching.NewSession(&c.Env, c.In)
	return code, out.String()
}

// The hook runs below the harness: this test, a shell, then the harness at 9700002.
func underHarness(t *testing.T, extra map[int]fakeProc) {
	t.Helper()
	procs := map[int]fakeProc{
		os.Getpid(): {ppid: 9700001, command: "/tmp/walkie.test", start: lstart(newSessionAt)},
		9700001:     {ppid: 9700002, command: "/bin/sh -c walkie new-session", start: lstart(newSessionAt)},
		9700002:     {ppid: 1, command: "claude", start: lstart(newSessionAt)},
	}
	for pid, p := range extra {
		procs[pid] = p
	}
	useFakeProcs(t, procs)
}

func idOf(dir string, n int) string {
	return strings.TrimSpace(statedir.SessionFile(filepath.Join(dir, "sessions", strconv.Itoa(n)), "harness-id"))
}

// A new conversation of the process that owns a session moves the session to the new id, and
// the agent is told to start its watcher.
func TestNewSessionRebindsTheOwnersSession(t *testing.T) {
	underHarness(t, nil)
	dir := t.TempDir()
	newSessionFixture(t, dir, 4, 9700002, newSessionAt.Unix())
	code, out := runNewSession(t, dir, `{"session_id":"new-1","source":"clear"}`)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got := idOf(dir, 4); got != "new-1" {
		t.Fatalf("harness-id = %q, want new-1", got)
	}
	if !strings.Contains(out, "walkie watch 4") {
		t.Fatalf("output %q does not tell the agent to start the watcher", out)
	}
}

// Every case that cannot name exactly one session of this very process changes nothing.
func TestNewSessionChangesNothingWithoutOneProvenMatch(t *testing.T) {
	for name, tc := range map[string]struct {
		payload string
		setup   func(t *testing.T, dir string)
	}{
		"no session of this process": {`{"session_id":"new-1"}`, func(t *testing.T, dir string) {
			underHarness(t, map[int]fakeProc{9700050: {ppid: 1, command: "claude", start: lstart(newSessionAt)}})
			newSessionFixture(t, dir, 4, 9700050, newSessionAt.Unix())
		}},
		"two sessions of this process": {`{"session_id":"new-1"}`, func(t *testing.T, dir string) {
			underHarness(t, nil)
			newSessionFixture(t, dir, 4, 9700002, newSessionAt.Unix())
			newSessionFixture(t, dir, 5, 9700002, newSessionAt.Unix())
		}},
		"the same id": {`{"session_id":"old"}`, func(t *testing.T, dir string) {
			underHarness(t, nil)
			newSessionFixture(t, dir, 4, 9700002, newSessionAt.Unix())
		}},
		"a recycled pid": {`{"session_id":"new-1"}`, func(t *testing.T, dir string) {
			underHarness(t, nil)
			newSessionFixture(t, dir, 4, 9700002, 5)
		}},
		"a caller of another harness": {`{"session_id":"new-1"}`, func(t *testing.T, dir string) {
			// Codex runs inside the Claude Code that owns the session; its new thread is not
			// the Claude Code conversation.
			underHarness(t, map[int]fakeProc{
				9700001: {ppid: 9700003, command: "/bin/sh -c walkie new-session", start: lstart(newSessionAt)},
				9700003: {ppid: 9700002, command: "codex", start: lstart(newSessionAt)},
			})
			newSessionFixture(t, dir, 4, 9700002, newSessionAt.Unix())
		}},
		"an id another session holds": {`{"session_id":"new-1"}`, func(t *testing.T, dir string) {
			// Two sessions bound to one id make every lookup by that id find nobody.
			underHarness(t, nil)
			newSessionFixture(t, dir, 4, 9700002, newSessionAt.Unix())
			newSessionFixture(t, dir, 5, 9700099, newSessionAt.Unix())
			statedir.WriteFile(filepath.Join(dir, "sessions", "5", "harness-id"), "new-1\n")
		}},
		"a garbled payload":  {`{"session_id":`, nil},
		"an empty id":        {`{"session_id":""}`, nil},
		"a path-like id":     {`{"session_id":"../../etc"}`, nil},
		"an id with a slash": {`{"session_id":"a/b"}`, nil},
		"an id with a space": {`{"session_id":"a b"}`, nil},
		"an id that is long": {`{"session_id":"` + strings.Repeat("a", 300) + `"}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.setup != nil {
				tc.setup(t, dir)
			} else {
				underHarness(t, nil)
				newSessionFixture(t, dir, 4, 9700002, newSessionAt.Unix())
			}
			before := map[int]string{4: idOf(dir, 4), 5: idOf(dir, 5)}
			code, out := runNewSession(t, dir, tc.payload)
			if code != 0 || out != "" {
				t.Fatalf("exit %d, output %q; want exit 0 and no output", code, out)
			}
			for n, was := range before {
				if got := idOf(dir, n); got != was {
					t.Fatalf("session #%d moved from %q to %q", n, was, got)
				}
			}
		})
	}
}

// Claude Code reports /new and /clear through its SessionStart hook with source "clear", so the
// resume hint hands that source on and prints the hint as hook output.
func TestResumeHintHandsAClearToNewSession(t *testing.T) {
	underHarness(t, nil)
	dir := t.TempDir()
	newSessionFixture(t, dir, 4, 9700002, newSessionAt.Unix())
	code, out := runResumeHint(t, dir, `{"session_id":"new-1","source":"clear"}`)
	if code != 0 || idOf(dir, 4) != "new-1" {
		t.Fatalf("exit %d, harness-id %q", code, idOf(dir, 4))
	}
	if !strings.Contains(out, `"hookEventName":"SessionStart"`) || !strings.Contains(out, "walkie watch 4") {
		t.Fatalf("output %q is not the SessionStart hint", out)
	}
}

// forkHookPolls is claimWait over claimPoll: the most times the fork hook's wait may ask the
// clock to move on, so its wait is one second at most.
const forkHookPolls = 10

// forkHookRow is one case of the SessionStart hook with source fork, run on the fork rig.
type forkHookRow struct {
	name string
	// watched takes the pause away first, so the session should be watched and a wrong move
	// would print a hint too.
	watched bool
	setup   func(t *testing.T, r *forkRig)
	// input is the hook input; empty means a fork input with the caller's id.
	input string
	// appears is the poll after which Claude writes the caller's list entry: 0 means it is
	// there from the start, -1 means it never comes.
	appears int
	// moved, hint and polls are what the hook must leave: the session on the caller, the
	// watcher hint on its output, and how often its wait asked the clock to move on.
	moved, hint bool
	polls       int
}

// Claude Code starts a forked conversation with source fork. Only when Claude's own files prove
// that it carries on exactly one session's conversation does the hook move that session, and it
// prints the usual hint when the session should be watched. Every other case prints nothing and
// changes nothing. The exit is always 0, so the hook never stops a session start, and the wait
// for Claude's list entry is the one second of the claim check at most.
func TestResumeHintMovesASessionToItsForkedConversation(t *testing.T) {
	noRecord := func(t *testing.T, r *forkRig) {
		if err := os.Remove(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p", r.owner+".jsonl")); err != nil {
			t.Fatal(err)
		}
	}
	twoSessions := func(t *testing.T, r *forkRig) {
		two := filepath.Join(r.dir, "sessions", "2")
		if err := os.MkdirAll(two, 0700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(two, "harness"), "Claude Code\n")
		statedir.WriteFile(filepath.Join(two, "harness-id"), forkID(2)+"\n")
		writeTranscript(t, filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p", forkID(2)+".jsonl"), continuedInLine(forkID(2), r.caller))
	}
	for _, tc := range []forkHookRow{
		{name: "one session continued that should be watched", watched: true, moved: true, hint: true},
		{name: "one session continued that is paused", moved: true},
		{name: "no session continued", watched: true, setup: noRecord},
		{name: "two sessions continued", watched: true, setup: twoSessions},
		{name: "a list entry that appears inside the wait", watched: true, appears: 3, moved: true, hint: true, polls: 3},
		{name: "a list entry that never appears", watched: true, appears: -1, polls: forkHookPolls},
		{name: "an input with no id", watched: true, input: `{"source":"fork"}`},
		{name: "a broken input", watched: true, input: `{"session_id":`},
		{name: "an id not shaped like Claude's", watched: true, input: `{"session_id":"../x","source":"fork"}`},
	} {
		t.Run(tc.name, func(t *testing.T) { runForkHook(t, tc) })
	}
}

// runForkHook runs one forkHookRow and checks the exit, the wait, the output, the pane, the
// pause and who owns session 1 after the hook.
func runForkHook(t *testing.T, tc forkHookRow) {
	r := newForkRig(t)
	if tc.watched {
		if err := os.Remove(filepath.Join(r.d, "stop")); err != nil {
			t.Fatal(err)
		}
	}
	if tc.setup != nil {
		tc.setup(t, r)
	}
	if tc.appears != 0 {
		if err := os.Remove(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions", strconv.Itoa(forkNewClaude)+".json")); err != nil {
			t.Fatal(err)
		}
	}
	polls := claimClock(t, func(n int) {
		if n == tc.appears {
			claudeEntry(t, forkNewClaude, r.caller, newSessionAt)
		}
	})
	input := tc.input
	if input == "" {
		input = `{"session_id":"` + r.caller + `","source":"fork"}`
	}
	before := forkOwner(r)
	code, out := runResumeHint(t, r.dir, input)
	if code != 0 || *polls != tc.polls {
		t.Fatalf("exit %d after %d polls (printed %q); want exit 0 after %d", code, *polls, out, tc.polls)
	}
	checkForkHint(t, r, out, tc.hint)
	r.s.wakes.Wait()
	if len(r.typed) != 0 {
		t.Fatalf("typed %q into the old pane", r.typed)
	}
	if _, err := os.Stat(filepath.Join(r.d, "stop")); (err == nil) == tc.watched {
		t.Fatalf("paused %v after the hook, want %v as before", err == nil, !tc.watched)
	}
	r.checkForkMove(t, tc.moved, before)
}

// checkForkHint checks that the hook printed nothing, or, when hint is set, exactly one JSON
// object: the SessionStart hint the hook gives any session the agent should watch.
func checkForkHint(t *testing.T, r *forkRig, out string, hint bool) {
	t.Helper()
	if !hint {
		if out != "" {
			t.Fatalf("printed %q, want nothing", out)
		}
		return
	}
	var got struct {
		Hook struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	want := watching.WatcherHint(&clienv.Env{Dir: r.dir}, 1)
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.Hook.Event != "SessionStart" || got.Hook.Context != want || !strings.Contains(want, "walkie watch 1") {
		t.Fatalf("printed %q (%v), want one SessionStart object with the hint %q", out, err, want)
	}
}

// forkOwner is who session 1 names as its owner: its harness-id, harness-pid and owner files.
func forkOwner(r *forkRig) string {
	return statedir.SessionFile(r.d, "harness-id") + statedir.SessionFile(r.d, "harness-pid") + statedir.SessionFile(r.d, "owner")
}

// checkForkMove checks who owns session 1 after the hook. A move puts the caller's id and process
// on record after one stop, which went to the old watcher while the old conversation still owned
// the session. No move leaves the owner as it was and stops nothing. The old Claude Code gets no
// signal either way.
func (r *forkRig) checkForkMove(t *testing.T, moved bool, before string) {
	t.Helper()
	if !moved {
		if after := forkOwner(r); after != before || len(r.stopped) != 0 {
			t.Fatalf("the owner became %q and %v was stopped; want %q and no stop", after, r.stopped, before)
		}
		return
	}
	process := `{"pid":` + strconv.Itoa(forkNewClaude) + `,"start":` + strconv.FormatInt(newSessionAt.Unix(), 10) + "}\n"
	if after, want := forkOwner(r), r.caller+"\n"+process+process; after != want {
		t.Fatalf("the owner became %q, want %q", after, want)
	}
	if len(r.stopped) != 1 || r.stopped[0] != forkOldWatcher || r.idAtStop[0] != r.owner {
		t.Fatalf("stopped %v while the session named %v; want only the old watcher, while it named %s", r.stopped, r.idAtStop, r.owner)
	}
}

// fileOf reads one file of session n, trimmed.
func fileOf(dir string, n int, name string) string {
	return strings.TrimSpace(statedir.SessionFile(filepath.Join(dir, "sessions", strconv.Itoa(n)), name))
}

// A /new fills in the start folder and the model an older session never saved, before it moves
// the session, so the intro the daemon builds next shows them. A start folder already there stays;
// a model the hook reports replaces the saved one.
func TestNewConversationFillsMissingIntroValues(t *testing.T) {
	wd, _ := os.Getwd()
	long := "/" + strings.Repeat("a", 512)
	for name, tc := range map[string]struct {
		before  map[string]string
		payload string
		dir     string
		model   string
	}{
		"cwd and model":               {nil, `{"session_id":"new-1","source":"clear","cwd":"/work/app","model":"claude-opus-5"}`, "/work/app", "claude-opus-5"},
		"no cwd":                      {nil, `{"session_id":"new-1","source":"clear"}`, wd, ""},
		"relative cwd":                {nil, `{"session_id":"new-1","source":"clear","cwd":"work/app"}`, wd, ""},
		"blank start-dir":             {map[string]string{"start-dir": " \n"}, `{"session_id":"new-1","source":"clear","cwd":"/work/app"}`, "/work/app", ""},
		"folder kept, model replaced": {map[string]string{"start-dir": "/first\n", "model": "opus · max\n"}, `{"session_id":"new-1","source":"clear","cwd":"/work/app","model":"claude-opus-5"}`, "/first", "claude-opus-5"},
		"known model replaced":        {map[string]string{"model": "opus\n"}, `{"session_id":"new-1","source":"clear","cwd":"/w","model":"sonnet"}`, "/w", "sonnet"},
		"same model rewritten":        {map[string]string{"model": "sonnet\n"}, `{"session_id":"new-1","source":"clear","cwd":"/w","model":"sonnet"}`, "/w", "sonnet"},
		"no model keeps saved":        {map[string]string{"model": "opus\n"}, `{"session_id":"new-1","source":"clear","cwd":"/w"}`, "/w", "opus"},
		"null model keeps saved":      {map[string]string{"model": "opus\n"}, `{"session_id":"new-1","source":"clear","cwd":"/w","model":null}`, "/w", "opus"},
		"object model keeps saved":    {map[string]string{"model": "opus\n"}, `{"session_id":"new-1","source":"clear","cwd":"/w","model":{"id":"sonnet"}}`, "/w", "opus"},
		"number model keeps saved":    {map[string]string{"model": "opus\n"}, `{"session_id":"new-1","source":"clear","cwd":"/w","model":5}`, "/w", "opus"},
		"empty model keeps saved":     {map[string]string{"model": "opus\n"}, `{"session_id":"new-1","source":"clear","cwd":"/w","model":""}`, "/w", "opus"},
		"blank model keeps saved":     {map[string]string{"model": "opus\n"}, `{"session_id":"new-1","source":"clear","cwd":"/w","model":"  "}`, "/w", "opus"},
		"line break keeps saved":      {map[string]string{"model": "opus\n"}, `{"session_id":"new-1","source":"clear","cwd":"/w","model":"a\nb"}`, "/w", "opus"},
		"control char keeps saved":    {map[string]string{"model": "opus\n"}, `{"session_id":"new-1","source":"clear","cwd":"/w","model":"a\u0007b"}`, "/w", "opus"},
		"line sep keeps saved":        {map[string]string{"model": "opus\n"}, `{"session_id":"new-1","source":"clear","cwd":"/w","model":"a\u2029b"}`, "/w", "opus"},
		"long model keeps saved":      {map[string]string{"model": "opus\n"}, `{"session_id":"new-1","source":"clear","cwd":"/w","model":"` + strings.Repeat("m", 513) + `"}`, "/w", "opus"},
		"unknown model":               {map[string]string{"model": "unknown\n"}, `{"session_id":"new-1","source":"clear","cwd":"/w","model":"claude-opus-5"}`, "/w", "claude-opus-5"},
		"object model":                {nil, `{"session_id":"new-1","source":"clear","cwd":"/w","model":{"id":"claude-opus-5"}}`, "/w", ""},
		"number model":                {nil, `{"session_id":"new-1","source":"clear","cwd":"/w","model":5}`, "/w", ""},
		"line break in model":         {nil, `{"session_id":"new-1","source":"clear","cwd":"/w","model":"a\nb"}`, "/w", ""},
		"line sep in cwd":             {nil, `{"session_id":"new-1","source":"clear","cwd":"/w` + "\u2028" + `x"}`, "", ""},
		"cwd over 512 bytes":          {nil, `{"session_id":"new-1","source":"clear","cwd":"` + long + `"}`, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			underHarness(t, nil)
			dir := t.TempDir()
			newSessionFixture(t, dir, 4, 9700002, newSessionAt.Unix())
			for f, v := range tc.before {
				statedir.WriteFile(filepath.Join(dir, "sessions", "4", f), v)
			}
			if code, _ := runResumeHint(t, dir, tc.payload); code != 0 || idOf(dir, 4) != "new-1" {
				t.Fatalf("exit %d, harness-id %q; want the move", code, idOf(dir, 4))
			}
			if got := fileOf(dir, 4, "start-dir"); got != tc.dir {
				t.Fatalf("start-dir %q, want %q", got, tc.dir)
			}
			if got := fileOf(dir, 4, "model"); got != tc.model {
				t.Fatalf("model %q, want %q", got, tc.model)
			}
		})
	}
}

// omp's extension runs walkie new-session with only the id: the folder is the command's own.
func TestNewSessionFillsTheFolderForOmp(t *testing.T) {
	underHarness(t, nil)
	dir := t.TempDir()
	newSessionFixture(t, dir, 4, 9700002, newSessionAt.Unix())
	runNewSession(t, dir, `{"session_id":"new-1"}`)
	wd, _ := os.Getwd()
	if idOf(dir, 4) != "new-1" || fileOf(dir, 4, "start-dir") != wd || fileOf(dir, 4, "model") != "" {
		t.Fatalf("id %q, start-dir %q, model %q", idOf(dir, 4), fileOf(dir, 4, "start-dir"), fileOf(dir, 4, "model"))
	}
}

// The values land before the id moves, since the daemon builds the intro once it sees the move.
func TestNewConversationFillsBeforeTheMove(t *testing.T) {
	underHarness(t, nil)
	dir := t.TempDir()
	newSessionFixture(t, dir, 4, 9700002, newSessionAt.Unix())
	old := ownership.WriteBinding
	t.Cleanup(func() { ownership.WriteBinding = old })
	var seen string
	ownership.WriteBinding = func(path, data string) error {
		if filepath.Base(path) == "harness-id" {
			seen = fileOf(dir, 4, "start-dir")
		}
		return old(path, data)
	}
	runResumeHint(t, dir, `{"session_id":"new-1","source":"clear","cwd":"/work/app"}`)
	if seen != "/work/app" {
		t.Fatalf("start-dir when the id moved: %q", seen)
	}
}

// No match, or the same id, writes nothing.
func TestNewConversationFillsNothingWithoutAMove(t *testing.T) {
	underHarness(t, nil)
	dir := t.TempDir()
	newSessionFixture(t, dir, 4, 9700002, newSessionAt.Unix())
	runResumeHint(t, dir, `{"session_id":"old","source":"clear","cwd":"/work/app"}`)
	if fileOf(dir, 4, "start-dir") != "" {
		t.Fatal("same id filled start-dir")
	}
	other := t.TempDir()
	newSessionFixture(t, other, 4, 9700099, newSessionAt.Unix())
	runResumeHint(t, other, `{"session_id":"new-1","source":"clear","cwd":"/work/app"}`)
	if fileOf(other, 4, "start-dir") != "" {
		t.Fatal("a session of another process got start-dir")
	}
	held := t.TempDir()
	newSessionFixture(t, held, 4, 9700002, newSessionAt.Unix())
	newSessionFixture(t, held, 5, 9700099, newSessionAt.Unix())
	statedir.WriteFile(filepath.Join(held, "sessions", "5", "harness-id"), "new-1\n")
	runResumeHint(t, held, `{"session_id":"new-1","source":"clear","cwd":"/work/app"}`)
	if fileOf(held, 4, "start-dir") != "" {
		t.Fatal("an id another session holds filled start-dir")
	}
}

// A start-dir that cannot be written is skipped, and the session still moves.
func TestNewConversationMovesWhenTheFillFails(t *testing.T) {
	underHarness(t, nil)
	dir := t.TempDir()
	newSessionFixture(t, dir, 4, 9700002, newSessionAt.Unix())
	// A folder named start-dir is empty to read and cannot be written as a file.
	os.MkdirAll(filepath.Join(dir, "sessions", "4", "start-dir"), 0o700)
	if code, _ := runResumeHint(t, dir, `{"session_id":"new-1","source":"clear","cwd":"/work/app"}`); code != 0 || idOf(dir, 4) != "new-1" {
		t.Fatalf("exit %d, harness-id %q; want the move", code, idOf(dir, 4))
	}
}

// The /clear move tells the old watcher why it stops. A watcher that never lets go keeps the
// session with the old conversation, as before. No mark is left either way.
func TestNewSessionTellsTheOldWatcherWhy(t *testing.T) {
	const watcherPid = 9700060
	mark := strconv.Itoa(watcherPid) + "\nWATCHER STOPPED: a new conversation took session #4\n"
	for name, tc := range map[string]struct {
		holdLock bool
		wantID   string
	}{
		"the watcher stops":         {wantID: "new-1"},
		"the watcher never lets go": {holdLock: true, wantID: "old"},
	} {
		t.Run(name, func(t *testing.T) {
			underHarness(t, nil)
			dir := t.TempDir()
			newSessionFixture(t, dir, 4, 9700002, newSessionAt.Unix())
			d := filepath.Join(dir, "sessions", "4")
			statedir.WriteFile(filepath.Join(d, "watch.pid"), strconv.Itoa(watcherPid)+"\n")
			if tc.holdLock {
				oldWait := clienv.ResumeLockWait
				clienv.ResumeLockWait = 50 * time.Millisecond
				t.Cleanup(func() { clienv.ResumeLockWait = oldWait })
				holdLock(t, filepath.Join(d, "watch.lock"))
			}
			markAtKill := ""
			old := platform.PIDKillerFor
			platform.PIDKillerFor = func() platform.PIDKiller {
				return platform.PIDKiller{
					Command: func(pid int) string {
						if pid == watcherPid {
							return "walkie watch 4"
						}
						return ""
					},
					Kill: func(int) error { markAtKill = statedir.SessionFile(d, clienv.MoveMarkName); return nil },
				}
			}
			t.Cleanup(func() { platform.PIDKillerFor = old })
			runNewSession(t, dir, `{"session_id":"new-1","source":"clear"}`)
			if got := idOf(dir, 4); got != tc.wantID || markAtKill != mark {
				t.Fatalf("harness-id %q, mark at the stop %q; want %q and %q", got, markAtKill, tc.wantID, mark)
			}
			if _, err := os.Stat(filepath.Join(d, clienv.MoveMarkName)); !os.IsNotExist(err) {
				t.Fatalf("the mark outlived the move: %v", err)
			}
		})
	}
}

// The resume move tells the old watcher why it stops, and leaves no mark behind.
func TestResumeTellsTheOldWatcherWhy(t *testing.T) {
	r := newTakeoverRig(t)
	d := filepath.Join(r.dir, "sessions", "1")
	markAtKill := ""
	r.kill = func() error {
		markAtKill = statedir.SessionFile(d, clienv.MoveMarkName)
		return r.endWatcher()
	}
	if code, out, errOut := runTestCLI(t, r.dir, "resume", "1"); code != 0 {
		t.Fatalf("resume: exit %d (out %q err %q)", code, out, errOut)
	}
	if want := strconv.Itoa(os.Getppid()) + "\nWATCHER STOPPED: walkie resume moved session #1\n"; markAtKill != want {
		t.Fatalf("mark at the stop %q, want %q", markAtKill, want)
	}
	if _, err := os.Stat(filepath.Join(d, clienv.MoveMarkName)); !os.IsNotExist(err) {
		t.Fatalf("the mark outlived the move: %v", err)
	}
}
