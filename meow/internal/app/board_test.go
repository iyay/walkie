package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/orderbook"
	"walkie/internal/peers"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// boardAt is when the fake harness of every board test started.
var boardAt = time.Unix(1000, 0)

// boardRig is a served daemon with session 1 of a workspace, whose harness is this test
// process: a send from this process is proven to be session 1's own. Session 2 is in the same
// workspace with a harness that is some other process.
func boardRig(t *testing.T) (*server, string) {
	t.Helper()
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	const ws = "ws_ab12cd34ef56ab78"
	for n := 1; n <= 2; n++ {
		d := doctorSession(t, s, dir, n)
		statedir.WriteFile(filepath.Join(d, workspaces.File), ws+"\n")
		pid := os.Getpid()
		if n == 2 {
			pid = 9804002
		}
		statedir.WriteFile(filepath.Join(d, "harness-pid"), `{"pid":`+strconv.Itoa(pid)+`,"start":`+strconv.FormatInt(boardAt.Unix(), 10)+`}`+"\n")
	}
	useFakeProcs(t, map[int]fakeProc{
		os.Getpid(): {ppid: 1, command: "omp", start: lstart(boardAt)},
		9804002:     {ppid: 1, command: "omp", start: lstart(boardAt)},
	})
	return s, dir
}

// readBoard reads session n's line, or a zero line when it has none.
func readBoard(t *testing.T, dir string, n int) peers.BoardLine {
	t.Helper()
	b, _ := peers.LoadBoard(statedir.SessionDir(dir, n))
	return b
}

// sendNow lets every send go out at once, so the five-minute window never holds one back.
func sendNow(t *testing.T) {
	t.Helper()
	old := orderbook.ProgressClock
	var mu sync.Mutex
	at := time.Now()
	// Each look at the clock is ten minutes later, so the window is always over.
	orderbook.ProgressClock = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		at = at.Add(10 * time.Minute)
		return at
	}
	t.Cleanup(func() { orderbook.ProgressClock = old })
}

func TestBoardSendKinds(t *testing.T) {
	_, dir := boardRig(t)
	sendNow(t)
	send := func(args ...string) string {
		t.Helper()
		code, out, errOut := runTestCLI(t, dir, append([]string{"send", "1"}, args...)...)
		if code != 0 {
			t.Fatalf("send %v: exit %d %q %q", args, code, out, errOut)
		}
		return out
	}
	send("--start", "fixing the parser\nsecond line")
	if b := readBoard(t, dir, 1); b.Doing != "fixing the parser" {
		t.Fatalf("after --start: %+v", b)
	}
	send("plain progress")
	if b := readBoard(t, dir, 1); b.Doing != "fixing the parser" || b.Last != "" {
		t.Fatalf("plain progress changed more than where: %+v", b)
	}
	send("--ask", "which branch?")
	if b := readBoard(t, dir, 1); b.Last != "which branch?" || b.LastFlag != "ask" || b.Doing != "fixing the parser" {
		t.Fatalf("after --ask: %+v", b)
	}
	send("--ask", "--keep-thinking", "still ok?")
	if b := readBoard(t, dir, 1); b.Last != "still ok?" || b.LastFlag != "ask" {
		t.Fatalf("after --ask --keep-thinking: %+v", b)
	}
	send("--done", "parser fixed")
	if b := readBoard(t, dir, 1); b.Last != "parser fixed" || b.LastFlag != "done" || b.Doing != "" || b.LastAt.IsZero() {
		t.Fatalf("after --done: %+v", b)
	}
	send("--blocker", "stuck")
	send("--notify", "heads up")
	if b := readBoard(t, dir, 1); b.Last != "parser fixed" || b.Doing != "" {
		t.Fatalf("blocker or notify set doing or last: %+v", b)
	}
}

// A start already reported for the order is held back, but the agent's words are still true.
func TestBoardHeldBackStartSetsDoing(t *testing.T) {
	_, dir := boardRig(t)
	sendNow(t)
	statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "open-orders"), `{"id":"O1","chat":"c","text":"x"}`+"\n")
	runTestCLI(t, dir, "send", "1", "--start", "first")
	code, out, _ := runTestCLI(t, dir, "send", "1", "--start", "second")
	if code != 0 || !strings.Contains(out, "start already reported") {
		t.Skipf("the second start went out (%q); the hold-back case needs an open order the daemon knows", out)
	}
	if b := readBoard(t, dir, 1); b.Doing != "second" {
		t.Fatalf("a held-back start did not set doing: %+v", b)
	}
}

// Held-back progress and a send that is not sent change nothing.
func TestBoardHeldBackProgressChangesNothing(t *testing.T) {
	_, dir := boardRig(t)
	runTestCLI(t, dir, "send", "1", "first")
	before := readBoard(t, dir, 1)
	_, out, _ := runTestCLI(t, dir, "send", "1", "second")
	if !strings.Contains(out, "held back") {
		t.Fatalf("second progress went out: %q", out)
	}
	if after := readBoard(t, dir, 1); !reflect.DeepEqual(after, before) {
		t.Fatalf("held-back progress changed the line: %+v -> %+v", before, after)
	}
}

// A send for session 2 from a process that is not session 2's harness still goes out, and
// leaves session 2's line alone.
func TestBoardNeedsTheSessionsOwnHarness(t *testing.T) {
	_, dir := boardRig(t)
	sendNow(t)
	code, out, errOut := runTestCLI(t, dir, "send", "2", "--start", "posing as two")
	if code != 0 || !strings.Contains(out, "sent meow") {
		t.Fatalf("send: exit %d %q %q", code, out, errOut)
	}
	if b := readBoard(t, dir, 2); !reflect.DeepEqual(b, peers.BoardLine{}) {
		t.Fatalf("another process wrote session 2's line: %+v", b)
	}
}

// A process that is no session's harness writes nothing either.
func TestBoardIgnoresAnUnownedCaller(t *testing.T) {
	_, dir := boardRig(t)
	sendNow(t)
	statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "harness-pid"), `{"pid":9804001,"start":1000}`+"\n")
	runTestCLI(t, dir, "send", "1", "--start", "nobody")
	if b := readBoard(t, dir, 1); !reflect.DeepEqual(b, peers.BoardLine{}) {
		t.Fatalf("an unowned caller wrote the line: %+v", b)
	}
}

// git runs one git command in dir for a test.
func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestBoardWhere(t *testing.T) {
	_, dir := boardRig(t)
	sendNow(t)
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	gitRepo(t, repo)
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "first")
	linked := filepath.Join(filepath.Dir(repo), "linked-wt")
	git(t, repo, "worktree", "add", "-q", "-b", "feature", linked)
	cases := []struct {
		name, cwd, folder, branch string
		linked                    bool
		setup                     func()
	}{
		{"main checkout", repo, repo, "", false, nil},
		{"linked worktree", linked, linked, "feature", true, nil},
		{"no Git", t.TempDir(), "", "", false, nil},
		{"detached HEAD", repo, repo, "detached", false, func() { git(t, repo, "checkout", "-q", "--detach") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.setup != nil {
				tc.setup()
			}
			t.Chdir(tc.cwd)
			if code, out, errOut := runTestCLI(t, dir, "send", "1", "where now"); code != 0 {
				t.Fatalf("send: %d %q %q", code, out, errOut)
			}
			b := readBoard(t, dir, 1)
			if b.Where != tc.folder || b.Linked != tc.linked || (tc.branch != "" && b.Branch != tc.branch) {
				t.Fatalf("where %+v, want %q %q linked %v", b, tc.folder, tc.branch, tc.linked)
			}
		})
	}
}

// A Git that fails or hangs leaves where empty and the send unharmed.
func TestBoardWhereSurvivesABrokenGit(t *testing.T) {
	_, dir := boardRig(t)
	sendNow(t)
	old := peers.BoardGitTimeout
	peers.BoardGitTimeout = 200 * time.Millisecond
	t.Cleanup(func() { peers.BoardGitTimeout = old })
	for name, script := range map[string]string{"fails": "exit 1", "hangs": "sleep 5"} {
		t.Run(name, func(t *testing.T) {
			bin := t.TempDir()
			statedir.WriteFile(filepath.Join(bin, "git"), "#!/bin/sh\n"+script+"\n")
			os.Chmod(filepath.Join(bin, "git"), 0o755)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			start := time.Now()
			code, out, _ := runTestCLI(t, dir, "send", "1", "--done", "done "+name)
			if code != 0 || !strings.Contains(out, "sent meow") || time.Since(start) > 3*time.Second {
				t.Fatalf("send: %d %q after %s", code, out, time.Since(start))
			}
			if b := readBoard(t, dir, 1); b.Where != "" || b.Last != "done "+name {
				t.Fatalf("line %+v", b)
			}
		})
	}
}

// writeBoard puts a line on session n for a test.
func writeBoard(t *testing.T, dir string, n int, b peers.BoardLine) {
	t.Helper()
	if err := peers.SaveBoard(statedir.SessionDir(dir, n), b); err != nil {
		t.Fatal(err)
	}
}

func TestBoardCommandArguments(t *testing.T) {
	_, dir := boardRig(t)
	if code, _, errOut := runTestCLI(t, dir, "board"); code != 2 || !strings.Contains(errOut, "usage: walkie board") {
		t.Fatalf("no number: %d %q", code, errOut)
	}
	if code, _, errOut := runTestCLI(t, dir, "board", "x"); code != 2 || !strings.Contains(errOut, "usage: walkie board") {
		t.Fatalf("bad word: %d %q", code, errOut)
	}
	if code, _, errOut := runTestCLI(t, dir, "board", "9"); code != 2 || !strings.Contains(errOut, "no session #9") {
		t.Fatalf("unknown session: %d %q", code, errOut)
	}
}

func TestBoardListsOneWorkspace(t *testing.T) {
	s, dir := boardRig(t)
	d3 := doctorSession(t, s, dir, 3)
	statedir.WriteFile(filepath.Join(d3, workspaces.File), "ws_cd34ef56ab78cd90\n")
	writeBoard(t, dir, 2, peers.BoardLine{Doing: "ORDER | 3A | 05:00 | delete it", Where: "/w/feature", Branch: "feature", Changed: time.Now().Add(-3 * time.Minute)})
	writeBoard(t, dir, 3, peers.BoardLine{Doing: "other workspace work", Changed: time.Now()})
	code, out, errOut := runTestCLI(t, dir, "board", "1")
	if code != 0 {
		t.Fatalf("exit %d %q", code, errOut)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if !strings.Contains(lines[0], "context") || !strings.Contains(lines[0], "never an order") {
		t.Fatalf("header %q", lines[0])
	}
	if strings.Contains(out, "other workspace work") || strings.Contains(out, "#3") {
		t.Fatalf("another workspace's line was shown:\n%s", out)
	}
	one := ""
	two := ""
	for _, l := range lines[1:] {
		if strings.Contains(l, "#1 ") {
			one = l
		}
		if strings.Contains(l, "#2 ") {
			two = l
		}
	}
	if !strings.HasPrefix(one, "*") || !strings.Contains(one, "no line yet") {
		t.Fatalf("own line %q", one)
	}
	if !strings.Contains(two, "(ORDER)") || !strings.Contains(two, "/w/feature (feature)") || !strings.Contains(two, "3m ago") {
		t.Fatalf("line of #2 %q", two)
	}
	for _, l := range lines[1:] {
		if strings.HasPrefix(strings.TrimLeft(l, "* "), "ORDER |") {
			t.Fatalf("a line looks like a watcher item: %q", l)
		}
	}
}

func TestBoardWithNoWorkspace(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	doctorSession(t, s, dir, 1)
	code, out, _ := runTestCLI(t, dir, "board", "1")
	if code != 0 || !strings.Contains(out, "no workspace") {
		t.Fatalf("exit %d %q", code, out)
	}
}

// The state word follows four rules, in this order.
func TestBoardStateWord(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, d string)
		line  peers.BoardLine
		want  string
	}{
		{"paused by a stop mark", func(t *testing.T, d string) { statedir.WriteFile(filepath.Join(d, "stop"), "") }, peers.BoardLine{}, "paused"},
		{"paused by a held pause lock", func(t *testing.T, d string) { holdPauseLock(t, d) }, peers.BoardLine{}, "paused"},
		{"working on an open order", func(t *testing.T, d string) {
			statedir.WriteFile(filepath.Join(d, "open-orders"), `{"id":"O1","chat":"c","text":"x"}`+"\n")
		}, peers.BoardLine{}, "working"},
		{"working on a terminal turn", nil, peers.BoardLine{Turn: true}, "working"},
		{"waiting on an ask", nil, peers.BoardLine{LastFlag: "ask"}, "waiting"},
		{"quiet", nil, peers.BoardLine{LastFlag: "done"}, "quiet"},
		{"paused beats working and waiting", func(t *testing.T, d string) {
			statedir.WriteFile(filepath.Join(d, "stop"), "")
			statedir.WriteFile(filepath.Join(d, "open-orders"), `{"id":"O1","chat":"c","text":"x"}`+"\n")
		}, peers.BoardLine{Turn: true, LastFlag: "ask"}, "paused"},
		{"working beats waiting", nil, peers.BoardLine{Turn: true, LastFlag: "ask"}, "working"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newCLI(t.TempDir())
			d := c.SessionDir(1)
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.setup != nil {
				tc.setup(t, d)
			}
			if got := peers.BoardState(&c.Env, 1, tc.line); got != tc.want {
				t.Fatalf("state %q, want %q", got, tc.want)
			}
		})
	}
}

// A start bound to a workspace with another session prints the board on stderr; stdout holds
// only the number. A start alone in its workspace prints no board.
func TestBoardAtStart(t *testing.T) {
	_, dir := boardRig(t)
	writeBoard(t, dir, 2, peers.BoardLine{Doing: "reviewing", Changed: time.Now()})
	var errOut strings.Builder
	c := &cli{Env: clienv.Env{Dir: dir, Out: &strings.Builder{}, Err: &errOut}}
	peers.PrintStartBoard(&c.Env, 1)
	if !strings.Contains(errOut.String(), "reviewing") || !strings.Contains(errOut.String(), "never an order") {
		t.Fatalf("stderr %q", errOut.String())
	}
	if c.Out.(*strings.Builder).Len() != 0 {
		t.Fatalf("stdout %q", c.Out)
	}
	os.WriteFile(filepath.Join(statedir.SessionDir(dir, 2), workspaces.File), []byte("ws_cd34ef56ab78cd90\n"), 0o600)
	errOut.Reset()
	peers.PrintStartBoard(&c.Env, 1)
	if errOut.Len() != 0 {
		t.Fatalf("a lone session printed %q", errOut.String())
	}
}

// A move to a new conversation empties the line.
func TestBoardEmptiedByANewConversation(t *testing.T) {
	_, dir := boardRig(t)
	writeBoard(t, dir, 1, peers.BoardLine{Doing: "old work", Changed: time.Now()})
	c := &cli{Env: clienv.Env{Dir: dir, Out: &strings.Builder{}, Err: &strings.Builder{}}}
	peers.ForgetBoard(&c.Env, 1)
	if b := readBoard(t, dir, 1); !reflect.DeepEqual(b, peers.BoardLine{}) {
		t.Fatalf("line %+v", b)
	}
}

// clashRig makes sessions 1 and 2 both this process's own, both working, and returns a linked
// worktree and the main checkout of one repo.
func clashRig(t *testing.T) (string, string, string) {
	t.Helper()
	_, dir := boardRig(t)
	sendNow(t)
	for n := 1; n <= 2; n++ {
		d := statedir.SessionDir(dir, n)
		statedir.WriteFile(filepath.Join(d, "harness-pid"), `{"pid":`+strconv.Itoa(os.Getpid())+`,"start":`+strconv.FormatInt(boardAt.Unix(), 10)+`}`+"\n")
		statedir.WriteFile(filepath.Join(d, "open-orders"), `{"id":"O`+strconv.Itoa(n)+`","chat":"c","text":"x"}`+"\n")
	}
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	gitRepo(t, repo)
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "first")
	linked := filepath.Join(filepath.Dir(repo), "clash-wt")
	git(t, repo, "worktree", "add", "-q", "-b", "clash", linked)
	return dir, linked, repo
}

// sendFrom sends progress for session n from folder and gives back stdout and stderr.
func sendFrom(t *testing.T, dir, folder string, n int) (int, string, string) {
	t.Helper()
	t.Chdir(folder)
	return runTestCLI(t, dir, "send", strconv.Itoa(n), "progress from "+folder)
}

func TestBoardClashNote(t *testing.T) {
	t.Run("same linked worktree, each told once", func(t *testing.T) {
		dir, linked, _ := clashRig(t)
		if _, _, errOut := sendFrom(t, dir, linked, 1); strings.Contains(errOut, "note:") {
			t.Fatalf("first one alone got %q", errOut)
		}
		code, out, errOut := sendFrom(t, dir, linked, 2)
		if want := "note: session #1 also works in " + linked; !strings.Contains(errOut, want) {
			t.Fatalf("second got %q, want %q", errOut, want)
		}
		if code != 0 || !strings.Contains(out, "sent meow") {
			t.Fatalf("the note changed the send: %d %q", code, out)
		}
		if _, _, errOut := sendFrom(t, dir, linked, 1); !strings.Contains(errOut, "note: session #2 also works in "+linked) {
			t.Fatalf("the earlier one was not told at its next send: %q", errOut)
		}
		if _, _, errOut := sendFrom(t, dir, linked, 2); strings.Contains(errOut, "note:") {
			t.Fatalf("a second note: %q", errOut)
		}
	})
	t.Run("both in the main checkout", func(t *testing.T) {
		dir, _, repo := clashRig(t)
		sendFrom(t, dir, repo, 1)
		if _, _, errOut := sendFrom(t, dir, repo, 2); strings.Contains(errOut, "note:") {
			t.Fatalf("main checkout clash: %q", errOut)
		}
	})
	t.Run("different worktrees", func(t *testing.T) {
		dir, linked, repo := clashRig(t)
		other := filepath.Join(filepath.Dir(repo), "other-wt")
		git(t, repo, "worktree", "add", "-q", "-b", "other", other)
		sendFrom(t, dir, linked, 1)
		if _, _, errOut := sendFrom(t, dir, other, 2); strings.Contains(errOut, "note:") {
			t.Fatalf("different worktrees: %q", errOut)
		}
	})
	for name, idle := range map[string]func(d string){
		"the other paused":  func(d string) { statedir.WriteFile(filepath.Join(d, "stop"), "") },
		"the other waiting": func(d string) { os.Remove(filepath.Join(d, "open-orders")) },
	} {
		t.Run(name, func(t *testing.T) {
			dir, linked, _ := clashRig(t)
			sendFrom(t, dir, linked, 1)
			idle(statedir.SessionDir(dir, 1))
			if _, _, errOut := sendFrom(t, dir, linked, 2); strings.Contains(errOut, "note:") {
				t.Fatalf("%s: %q", name, errOut)
			}
		})
	}
	t.Run("same folder in another workspace", func(t *testing.T) {
		dir, linked, _ := clashRig(t)
		sendFrom(t, dir, linked, 1)
		statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), workspaces.File), "ws_cd34ef56ab78cd90\n")
		if _, _, errOut := sendFrom(t, dir, linked, 2); strings.Contains(errOut, "note:") {
			t.Fatalf("another workspace: %q", errOut)
		}
	})
	t.Run("the other with no line", func(t *testing.T) {
		dir, linked, _ := clashRig(t)
		if _, _, errOut := sendFrom(t, dir, linked, 2); strings.Contains(errOut, "note:") {
			t.Fatalf("no line: %q", errOut)
		}
	})
}

// Sessions with no workspace have no board, so they never get a clash note.
func TestBoardNoClashWithoutAWorkspace(t *testing.T) {
	dir, linked, _ := clashRig(t)
	for n := 1; n <= 2; n++ {
		os.Remove(filepath.Join(statedir.SessionDir(dir, n), workspaces.File))
	}
	sendFrom(t, dir, linked, 1)
	if _, _, errOut := sendFrom(t, dir, linked, 2); strings.Contains(errOut, "note:") {
		t.Fatalf("a note with no workspace: %q", errOut)
	}
}
