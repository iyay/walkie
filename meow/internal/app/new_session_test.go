package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/launcher"
	"walkie/internal/permission"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/wiring"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// newCatch is one session ready for a /new: a Claude Code session with a group, its harness
// process alive at 9800002 in tmux pane %5, and a fake terminal that records what is typed.
type newCatch struct {
	s     *server
	wa    *fakeWA
	dir   string
	group string
	typed [][]string
	// renames are the calls that name the pane and the harness after a /new, kept apart so the
	// typed /new stays easy to count.
	renames  [][]string
	renaming bool
	fail     error
	screen   string // the pane's styled screen; empty means an idle Claude Code prompt
}

func newCatchFixture(t *testing.T) *newCatch {
	t.Helper()
	s, wa, dir := newTestServer(t)
	nc := &newCatch{s: s, wa: wa, dir: dir}
	nc.group = makeGroup(t, s, "#1 • work")
	liveSession(t, dir, 1, nc.group)
	d := filepath.Join(dir, "sessions", "1")
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		9800002: {ppid: 9800003, command: "claude", start: lstart(at)},
		9800003: {ppid: 1, command: "-zsh", start: lstart(at)},
	})
	for name, data := range map[string]string{
		"harness":     "Claude Code\n",
		"harness-id":  "old\n",
		"harness-pid": `{"pid":9800002,"start":` + strconv.FormatInt(at.Unix(), 10) + "}\n",
		"pane":        `{"backend":"tmux","pane":"%5"}` + "\n",
	} {
		statedir.WriteFile(filepath.Join(d, name), data)
	}
	claudeSettings(t, "resume|clear")
	old := terminals.RealTermRun
	terminals.RealTermRun = func(_ context.Context, argv []string, _ string) (string, error) {
		if len(argv) > 2 && argv[1] == "-u" && argv[2] == "display-message" {
			return "9800003\n", nil
		}
		if len(argv) > 2 && argv[1] == "-u" && argv[2] == "capture-pane" {
			if nc.screen == "" {
				return claudeScreen(claudeDone, "❯\u00a0"+reset+faint+"lanjut"+reset), nil
			}
			return nc.screen, nil
		}
		isRename := slices.Contains(argv, "select-pane") || slices.Contains(argv, "list-panes") || slices.Contains(argv, "rename-window") ||
			(nc.renaming && argv[len(argv)-1] == "Enter") || strings.HasPrefix(argv[len(argv)-1], "/rename ")
		nc.renaming = strings.HasPrefix(argv[len(argv)-1], "/rename ")
		if isRename {
			nc.renames = append(nc.renames, argv)
			return "", nil
		}
		nc.typed = append(nc.typed, argv)
		return "", nc.fail
	}
	oldWait, oldPoll := clienv.NewSessionWait, clienv.NewSessionPoll
	clienv.NewSessionWait, clienv.NewSessionPoll = 50*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { terminals.RealTermRun, clienv.NewSessionWait, clienv.NewSessionPoll = old, oldWait, oldPoll })
	// The wait for the rebind runs in the test, so each case sees its reply.
	s.background = func(f func()) { f() }
	// A rename still waiting for an idle pane ends before the fakes above are put back.
	t.Cleanup(s.wakes.Wait)
	return nc
}

func (nc *newCatch) send(text string) {
	nc.s.onMessage(wire.InMsg{Chat: nc.group, ID: "IN" + strconv.Itoa(len(nc.wa.sent)+len(nc.typed)), Text: text})
}

// replies is every walkie reply sent to the group so far.
func (nc *newCatch) replies() []string {
	var out []string
	for _, line := range nc.wa.sent {
		if strings.Contains(line, "*walkie:*") && (strings.Contains(line, "/new") || strings.Contains(line, "Fresh session")) {
			out = append(out, line)
		}
	}
	return out
}

func (nc *newCatch) rebindAfterTyping() {
	old := terminals.RealTermRun
	terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
		out, err := old(ctx, argv, dir)
		if len(argv) > 3 && argv[1] == "-u" && argv[3] == "-t" && argv[len(argv)-1] == "Enter" {
			statedir.WriteFile(filepath.Join(nc.dir, "sessions", "1", "harness-id"), "new\n")
		}
		return out, err
	}
}

// new is the command with or without its slash, in any case, with outer spaces trimmed. It
// never reaches the agent's queue. Any other text is an order as before.
func TestNewIsCaughtBareOrWithASlash(t *testing.T) {
	for text, caught := range map[string]bool{"/new": true, " /new \n": true, "/NEW": true, "new": true, "New": true,
		"/new please": false, "new please": false, "//new": false, "news": false} {
		t.Run(text, func(t *testing.T) {
			nc := newCatchFixture(t)
			nc.rebindAfterTyping()
			nc.send(text)
			queued := readQueue(t, nc.dir, 1)
			if caught && len(queued) != 0 {
				t.Fatalf("/new reached the queue: %+v", queued)
			}
			if !caught && (len(queued) != 1 || len(nc.typed) != 0) {
				t.Fatalf("%q: queued %+v, typed %q; want one order and nothing typed", text, queued, nc.typed)
			}
		})
	}
}

// The success reply has no /new: prefix; every other /new reply keeps it.
const freshReply = "Fresh session, empty context."

// An idle session gets /new and Enter typed once into its proven pane, and a rebind replies
// with the Fresh session line.
func TestNewTypesOnceAndRepliesOnTheRebind(t *testing.T) {
	nc := newCatchFixture(t)
	nc.rebindAfterTyping()
	nc.send("/new")
	if len(nc.typed) != 2 || nc.typed[0][len(nc.typed[0])-1] != "/new" || nc.typed[1][len(nc.typed[1])-1] != "Enter" {
		t.Fatalf("typed %q, want /new then Enter", nc.typed)
	}
	if r := nc.replies(); len(r) != 1 || !strings.Contains(r[0], freshReply) || strings.Contains(r[0], "/new") {
		t.Fatalf("replies %q, want one Fresh session reply with no /new: prefix", r)
	}
}

// Each case that must not type replies once and types nothing.
func TestNewRepliesWithoutTyping(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(nc *newCatch)
		want  string
	}{
		"an open order": {func(nc *newCatch) {
			statedir.WriteFile(filepath.Join(nc.dir, "sessions", "1", "open-orders"), `{"id":"IN0"}`+"\n")
		}, "still working"},
		"a queued item": {func(nc *newCatch) { nc.send("do this first") }, "still working"},
		"no pane": {func(nc *newCatch) {
			os.Remove(filepath.Join(nc.dir, "sessions", "1", "pane"))
		}, "cannot do it here"},
		"a pane that runs something else": {func(nc *newCatch) {
			statedir.WriteFile(filepath.Join(nc.dir, "sessions", "1", "harness-pid"), `{"pid":9800002,"start":5}`+"\n")
		}, "cannot do it here"},
		"another harness": {func(nc *newCatch) {
			statedir.WriteFile(filepath.Join(nc.dir, "sessions", "1", "harness"), "pi\n")
		}, "not supported"},
	} {
		t.Run(name, func(t *testing.T) {
			nc := newCatchFixture(t)
			tc.setup(nc)
			nc.send("/new")
			if len(nc.typed) != 0 {
				t.Fatalf("typed %q", nc.typed)
			}
			if r := nc.replies(); len(r) != 1 || !strings.Contains(r[0], tc.want) {
				t.Fatalf("replies %q, want one with %q", r, tc.want)
			}
		})
	}
}

// A typing error is passed on, and the session can try again.
func TestNewRepliesWithTheTypingError(t *testing.T) {
	nc := newCatchFixture(t)
	nc.fail = errors.New("no such pane")
	nc.send("/new")
	if r := nc.replies(); len(r) != 1 || !strings.Contains(r[0], "no such pane") {
		t.Fatalf("replies %q, want the typing error", r)
	}
	if nc.s.newWaits.Running(1) {
		t.Fatal("a failed type left the session waiting")
	}
}

// No rebind within the wait replies once that /new was not confirmed, and never types again.
func TestNewWithoutARebindRepliesNotConfirmedOnce(t *testing.T) {
	nc := newCatchFixture(t)
	nc.send("/new")
	if len(nc.typed) != 2 {
		t.Fatalf("typed %q, want one /new and one Enter", nc.typed)
	}
	if r := nc.replies(); len(r) != 1 || !strings.Contains(r[0], "not confirmed") {
		t.Fatalf("replies %q, want one not confirmed", r)
	}
}

// A second /new while the first one still waits types nothing.
func TestNewWhileAnotherWaitsTypesNothing(t *testing.T) {
	nc := newCatchFixture(t)
	nc.s.newWaits.Begin(1)
	nc.send("/new")
	if len(nc.typed) != 0 {
		t.Fatalf("typed %q", nc.typed)
	}
	if r := nc.replies(); len(r) != 1 || !strings.Contains(r[0], "already waiting") {
		t.Fatalf("replies %q, want already waiting", r)
	}
}

// A /new in a workspace's Announcement goes to its bound dispatcher the same way, and is not
// queued for it.
func TestNewInTheAnnouncementGoesToTheDispatcher(t *testing.T) {
	s, _, _ := newTestServer(t)
	st := delivery.SessionState{Owner: map[string]int{}, Group: map[string]int{}, WorkspaceOf: map[int]string{}, Dispatchers: map[int]bool{}, Channel: map[string]int{"ann@g.us": 3}, Refused: map[string]bool{}, Announcement: map[string]int{"ann@g.us": 3}}
	wakes, news := s.enqueue(st, wire.InMsg{Chat: "ann@g.us", ID: "IN1", Text: "/new", Kind: "message"})
	if len(wakes) != 0 || len(news) != 1 || news[0] != 3 {
		t.Fatalf("wakes %v, news %v; want news [3]", wakes, news)
	}
}

// claudeSettings gives Claude Code a settings file whose SessionStart entry runs the walkie
// resume hint with this matcher, in a home folder of the test's own.
func claudeSettings(t *testing.T, matcher string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	os.MkdirAll(filepath.Join(home, ".claude"), 0o700)
	statedir.WriteFile(filepath.Join(home, ".claude", "settings.json"), `{"hooks":{"SessionStart":[{"matcher":"`+matcher+`","hooks":[{"type":"command","command":"~/.claude/hooks/walkie-resume-hint.sh"}]}]}}`)
}

// /new is typed only when Claude Code will report the new conversation: its SessionStart hook
// must run the walkie resume hint for source clear. Otherwise the agent would lose its context
// and the group would stay on the old conversation.
func TestNewNeedsTheClearHook(t *testing.T) {
	// Claude Code reads a matcher of letters, digits, _ and | as an exact list, and anything else
	// as a regexp it does not anchor; one it cannot compile never fires.
	for matcher, wired := range map[string]bool{
		"resume|clear|fork": true, "resume|clear": true, "": true, "*": true, "clear": true, "lear$": true, "c.e": true,
		"resume": false, "startup": false, "clea": false, "resume|clea": false, "x)|.*|(?:": false,
	} {
		t.Run(matcher, func(t *testing.T) {
			nc := newCatchFixture(t)
			claudeSettings(t, matcher)
			nc.rebindAfterTyping()
			nc.send("/new")
			if wired != (len(nc.typed) == 2) {
				t.Fatalf("matcher %q: typed %q", matcher, nc.typed)
			}
			if !wired {
				assertNotWiredReply(t, nc)
			}
		})
	}
	t.Run("no settings file", func(t *testing.T) {
		nc := newCatchFixture(t)
		t.Setenv("HOME", t.TempDir())
		nc.send("/new")
		if len(nc.typed) != 0 {
			t.Fatalf("typed %q", nc.typed)
		}
		assertNotWiredReply(t, nc)
	})
}

// assertNotWiredReply checks the one reply names the file and the matcher, whole and not cut.
func assertNotWiredReply(t *testing.T, nc *newCatch) {
	t.Helper()
	r := nc.replies()
	if len(r) != 1 || !strings.Contains(r[0], "~/.claude/settings.json") || !strings.HasSuffix(r[0], "matcher resume|clear|fork.") {
		t.Fatalf("replies %q, want one naming the settings file and the matcher", r)
	}
}

// onMessage hands a /new to the background, so a slow terminal never holds up the next message.
func TestNewRunsOffTheInboundWorker(t *testing.T) {
	nc := newCatchFixture(t)
	var handed []func()
	nc.s.background = func(f func()) { handed = append(handed, f) }
	nc.send("/new")
	if len(handed) != 1 || len(nc.typed) != 0 || len(nc.replies()) != 0 {
		t.Fatalf("handed %d jobs, typed %q, replies %q; want one job and nothing done yet", len(handed), nc.typed, nc.replies())
	}
}

// fromClear is what the group got from the first clear on: the clear, the texts, the pins.
func (nc *newCatch) fromClear() []string {
	for i, line := range nc.wa.sent {
		if strings.HasPrefix(line, "clear ") {
			return nc.wa.sent[i:]
		}
	}
	return nil
}

// pinIntro pins the intro the way walkie start does and gives the session its project, so a
// /new has something to pin again.
func (nc *newCatch) pinIntro(t *testing.T) {
	t.Helper()
	statedir.WriteFile(filepath.Join(nc.dir, "sessions", "1", "project"), "work\n")
	if r := nc.s.handle(wire.Request{Cmd: "status", To: "1", Parts: map[string]string{"repo": "Claude Code • work"}, Pin: "Claude Code • work\n- Walkie ID: #1"}); !r.OK {
		t.Fatalf("status pin: %+v", r)
	}
	// The status pin saves its own words. Tests built on this helper stand for a session pinned
	// before walkie saved them, so the saved words are dropped and /new has to rebuild the intro.
	os.Remove(filepath.Join(nc.dir, "sessions", "1", "pin-text"))
}

// introAfterNew runs a WhatsApp /new that binds, and returns what went up after the clear:
// the clear, the intro text, the pin and the reply.
func (nc *newCatch) introAfterNew() []string {
	nc.rebindAfterTyping()
	nc.send("/new")
	return nc.fromClear()
}

// startedIn gives session 1 the folder and model walkie start saves, in a git repo on branch.
func (nc *newCatch) startedIn(t *testing.T, branch string) string {
	t.Helper()
	repo := t.TempDir()
	gitRepo(t, repo)
	if out, err := exec.Command("git", "-C", repo, "checkout", "-q", "-b", branch).CombinedOutput(); err != nil {
		t.Fatalf("git checkout: %v\n%s", err, out)
	}
	d := filepath.Join(nc.dir, "sessions", "1")
	statedir.WriteFile(filepath.Join(d, "start-dir"), repo+"\n")
	statedir.WriteFile(filepath.Join(d, "model"), "opus · max\n")
	return repo
}

// After a WhatsApp /new is bound, the group is cleared, the intro start would pin goes up and is
// pinned once, and only then the reply. The branch is read now, not when the session started.
func TestNewFromWhatsAppPinsTheFullIntroAgain(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	repo := nc.startedIn(t, "live-branch")
	home, _ := os.UserHomeDir()
	got := nc.introAfterNew()
	want := launcher.PinText(1, "", "Claude Code", "work", "tmux", launcher.PinDir(repo, home), "live-branch", "opus · max")
	if len(got) != 4 || got[0] != "clear "+nc.group || got[1] != "text "+nc.group+" "+want ||
		!strings.HasPrefix(got[2], "pin "+nc.group+" ") || !strings.Contains(got[3], freshReply) {
		t.Fatalf("after the clear %q; want clear, the full intro, pin, reply", got)
	}
}

// A worker session gets the worker intro, picked the way start picks it: by its workspace file.
func TestNewFromWhatsAppPinsTheWorkerIntro(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	repo := nc.startedIn(t, "feat")
	const wsID = "ws_ab12cd34ef56ab78"
	if err := workspaces.SaveIn(nc.dir, workspaces.Workspace{ID: wsID, Root: repo, Name: "work", Kind: "dir", Dispatcher: "Claude Code", Backend: "tmux", Stage: wsops.StageAnnouncement, Groups: []string{nc.group}}); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(nc.dir, "sessions", "1", workspaces.File), wsID+"\n")
	home, _ := os.UserHomeDir()
	got := nc.introAfterNew()
	if len(got) != 4 || got[1] != "text "+nc.group+" "+launcher.WorkerPinText(1, "", "work", "tmux", launcher.PinDir(repo, home), "feat", "opus · max") {
		t.Fatalf("after the clear %q; want the worker intro", got)
	}
}

// A session started before walkie kept its folder and model keeps the full layout, with
// unknown where it has no value.
func TestNewFromWhatsAppPinsUnknownForAnOldSession(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	got := nc.introAfterNew()
	if len(got) != 4 || got[1] != "text "+nc.group+" "+launcher.PinText(1, "", "Claude Code", "work", "tmux", "unknown", "unknown", "unknown") {
		t.Fatalf("after the clear %q; want the full intro with unknown values", got)
	}
}

// A saved pin text is pinned again as it was, with the Branch line read fresh and the Model line
// taken from the model file (startedIn saves opus). Both swaps happen in the same pin.
func TestNewFromWhatsAppPinsTheSavedTextWithTheCurrentBranchAndModel(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	nc.startedIn(t, "live-branch")
	saved := launcher.PinText(1, "", "Claude Code", "work", "unknown", "~/old/place", "old-branch", "unknown")
	statedir.WriteFile(filepath.Join(nc.dir, "sessions", "1", "pin-text"), saved)
	got := nc.introAfterNew()
	want := launcher.PinText(1, "", "Claude Code", "work", "unknown", "~/old/place", "live-branch", "opus · max")
	if len(got) != 4 || got[1] != "text "+nc.group+" "+want {
		t.Fatalf("after the clear %q; want the saved text with branch live-branch and model opus", got)
	}
}

// The Model line follows the model file only when the file holds a real model. An empty, blank,
// unknown or missing file leaves the saved line alone, so a good saved model is never wiped.
func TestNewFromWhatsAppKeepsTheSavedModelUnlessTheFileHoldsOne(t *testing.T) {
	cases := []struct {
		name, file, want string
		noFile           bool
	}{
		{name: "a real model replaces the saved one", file: "sonnet\n", want: "sonnet"},
		{name: "blanks around a real model are trimmed", file: "  sonnet \n", want: "sonnet"},
		{name: "unknown keeps the saved line", file: "unknown\n", want: "saved model"},
		{name: "an empty file keeps the saved line", file: "", want: "saved model"},
		{name: "a blank file keeps the saved line", file: " \n\t\n", want: "saved model"},
		{name: "no file keeps the saved line", noFile: true, want: "saved model"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			nc := newCatchFixture(t)
			nc.pinIntro(t)
			nc.startedIn(t, "live-branch")
			d := filepath.Join(nc.dir, "sessions", "1")
			if c.noFile {
				os.Remove(filepath.Join(d, "model"))
			} else {
				statedir.WriteFile(filepath.Join(d, "model"), c.file)
			}
			statedir.WriteFile(filepath.Join(d, "pin-text"), launcher.PinText(1, "", "Claude Code", "work", "unknown", "~/old/place", "old-branch", "saved model"))
			got := nc.introAfterNew()
			want := launcher.PinText(1, "", "Claude Code", "work", "unknown", "~/old/place", "live-branch", c.want)
			if len(got) != 4 || got[1] != "text "+nc.group+" "+want {
				t.Fatalf("after the clear %q; want the saved text with model %q", got, c.want)
			}
		})
	}
}

// oldPinText is a pin saved before pins dropped the effort: it shows one, starts with the old
// first line and ends with the old last line.
func oldPinText(model string) string {
	return "Claude Code • work • Session 1\n\n" +
		"- *Walkie ID:* #1\n" +
		"- *Coding Agent:* Claude Code\n" +
		"- *Repository:* work\n" +
		"- *Dir:* ~/old/place\n" +
		"- *Branch:* old-branch\n" +
		"- *Model:* " + model + "\n\n" +
		"Reply here to give orders.\n" +
		"Send ? for status, or resume to wake a paused session."
}

// The effort a harness reports is not reliable, so the pin /new posts again shows none, even
// when the saved pin showed one, and it ends with the new last line. Its first line stays.
func TestNewFromWhatsAppPinShowsNoEffort(t *testing.T) {
	cases := []struct{ name, saved, file, want string }{
		{name: "a bare model from the hook stays bare", saved: "opus · max", file: "claude-opus-5", want: "claude-opus-5"},
		{name: "a model with its own effort loses it", saved: "opus · max", file: "claude-opus-5 · high", want: "claude-opus-5"},
		{name: "an unknown model keeps the saved model without its effort", saved: "opus · max", file: "unknown", want: "opus"},
		{name: "only the first separator starts the effort", saved: "opus · max · fast", file: "unknown", want: "opus"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			nc := newCatchFixture(t)
			nc.pinIntro(t)
			nc.startedIn(t, "live-branch")
			d := filepath.Join(nc.dir, "sessions", "1")
			statedir.WriteFile(filepath.Join(d, "model"), c.file+"\n")
			statedir.WriteFile(filepath.Join(d, "pin-text"), oldPinText(c.saved))
			got := nc.introAfterNew()
			// A posted pin is never changed, so /new keeps the saved first line and the saved
			// labels too. Only the branch, the model and the last line are fresh.
			want := "Claude Code • work • Session 1\n\n" +
				"- *Walkie ID:* #1\n" +
				"- *Coding Agent:* Claude Code\n" +
				"- *Repository:* work\n" +
				"- *Dir:* ~/old/place\n" +
				"- *Branch:* live-branch\n" +
				"- *Model:* " + c.want + "\n\n" +
				"Reply here to give orders.\n" + launcher.PinLastLine
			if len(got) != 4 || got[1] != "text "+nc.group+" "+want {
				t.Fatalf("after the clear %q; want %q", got, want)
			}
		})
	}
}

// With no start-dir saved there is no branch to read, so the Branch line says unknown.
func TestNewFromWhatsAppPinsTheSavedTextWithAnUnknownBranchWhenThereIsNoStartDir(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	saved := launcher.PinText(1, "", "Claude Code", "work", "unknown", "~/old/place", "old-branch", "saved model")
	statedir.WriteFile(filepath.Join(nc.dir, "sessions", "1", "pin-text"), saved)
	got := nc.introAfterNew()
	want := launcher.PinText(1, "", "Claude Code", "work", "unknown", "~/old/place", "unknown", "saved model")
	if len(got) != 4 || got[1] != "text "+nc.group+" "+want {
		t.Fatalf("after the clear %q; want the saved text with branch unknown", got)
	}
}

// A saved text with no Model line has nothing to swap, so the model file does not add one.
func TestNewFromWhatsAppPinsASavedTextWithNoModelLineUnchanged(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	nc.startedIn(t, "live-branch")
	const saved = "Claude Code • work\n- Walkie ID: #1\n- *Dir:* ~/old/place"
	statedir.WriteFile(filepath.Join(nc.dir, "sessions", "1", "pin-text"), saved)
	got := nc.introAfterNew()
	if len(got) != 4 || got[1] != "text "+nc.group+" "+saved {
		t.Fatalf("after the clear %q; want the saved text unchanged", got)
	}
}

// A saved text with no Branch line has nothing to swap, so it is pinned as it is.
func TestNewFromWhatsAppPinsASavedTextWithNoBranchLineUnchanged(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	nc.startedIn(t, "live-branch")
	const saved = "Claude Code • work\n- Walkie ID: #1"
	statedir.WriteFile(filepath.Join(nc.dir, "sessions", "1", "pin-text"), saved)
	got := nc.introAfterNew()
	if len(got) != 4 || got[1] != "text "+nc.group+" "+saved {
		t.Fatalf("after the clear %q; want the saved text unchanged", got)
	}
}

// A saved text with only blanks in it is the same as none: the intro is rebuilt.
func TestNewFromWhatsAppRebuildsTheIntroWhenTheSavedTextIsEmpty(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	repo := nc.startedIn(t, "live-branch")
	statedir.WriteFile(filepath.Join(nc.dir, "sessions", "1", "pin-text"), " \n\t\n")
	home, _ := os.UserHomeDir()
	got := nc.introAfterNew()
	want := launcher.PinText(1, "", "Claude Code", "work", "tmux", launcher.PinDir(repo, home), "live-branch", "opus · max")
	if len(got) != 4 || got[1] != "text "+nc.group+" "+want {
		t.Fatalf("after the clear %q; want the rebuilt intro", got)
	}
}

// A session with no project is cleared and pinned nothing, as start pins nothing for it.
func TestNewFromWhatsAppWithNoProjectPinsNothing(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	os.Remove(filepath.Join(nc.dir, "sessions", "1", "project"))
	got := nc.introAfterNew()
	if len(got) != 2 || !strings.Contains(got[1], freshReply) {
		t.Fatalf("after the clear %q; want only the reply", got)
	}
}

// A dispatcher's /new clears the shared Announcement only when nothing of another session waits
// there: no permission prompt and no queued send. A clear that runs takes the old line down and
// pins the dispatcher's line again; anything else leaves the chat and its pin as they are.
func TestNewInTheAnnouncementClearsOnlyWhenNothingWaits(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(*server, *fakeWA, string)
		// cleared says the chat is cleared and a new line pinned; skip is the reason the reply names.
		cleared bool
		skip    string
	}{
		{name: "nothing waits", cleared: true},
		{name: "a prompt waits", skip: "a permission prompt waits there", setup: func(s *server, _ *fakeWA, ann string) {
			key := permission.PermKey{N: 2, ID: "PROMPT1"}
			s.perms.Open[key] = make(chan string, 1)
			s.perms.Meta[key] = permission.PermMeta{Chat: ann, Opened: time.Now().Unix(), Code: "2a"}
		}},
		{name: "a send is queued", skip: "sends are queued for it", setup: func(s *server, _ *fakeWA, ann string) {
			waitIn(t, s, ann, "Q1", "a limit notice", time.Now())
		}},
		{name: "the clear fails", setup: func(_ *server, wa *fakeWA, _ string) { wa.clearErr = errors.New("clear refused") }},
		{name: "the dispatcher's group is another chat", setup: func(s *server, _ *fakeWA, _ string) {
			statedir.WriteFile(filepath.Join(s.dir, "sessions", "1", "group"), "120363000000000009@g.us\n")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, wa, dir, ws := annPinRig(t)
			statedir.WriteFile(filepath.Join(dir, "sessions", "1", "group"), ws.Announcement+"\n")
			bindAs(t, s, ws, "1")
			old, _ := workspaces.LoadIn(dir, ws.ID)
			if c.setup != nil {
				c.setup(s, wa, ws.Announcement)
			}
			before := len(wa.sent)
			note := s.newClearAndPin(1, filepath.Join(dir, "sessions", "1"))
			got, _ := workspaces.LoadIn(dir, ws.ID)
			if !c.cleared {
				if sent := wa.sent[before:]; len(sent) > 1 || (len(sent) == 1 && c.skip != "") {
					t.Fatalf("sent %q, want nothing cleared or pinned", sent)
				}
				if got.AnnouncementPinID != old.AnnouncementPinID {
					t.Fatalf("pin id %q, want %q kept", got.AnnouncementPinID, old.AnnouncementPinID)
				}
				if !strings.Contains(note, c.skip) || (c.skip == "" && note != "") {
					t.Fatalf("note %q, want it to name %q", note, c.skip)
				}
				// What waited is still there: the prompt still takes its code, the send still waits.
				if c.name == "a prompt waits" && !s.perms.HasOpenCode(ws.Announcement, 2) {
					t.Fatal("the waiting prompt was removed")
				}
				if items, _ := s.out.Items(ws.Announcement); c.name == "a send is queued" && len(items) != 1 {
					t.Fatalf("outbox %+v, want the queued send kept", items)
				}
				return
			}
			sent := wa.sent[before:]
			if note != "" || len(sent) != 3 || sent[0] != "clear "+ws.Announcement || sent[1] != annText(dir, ws.Announcement, ws.Name, 1) || sent[2] != "pin "+ws.Announcement+" "+got.AnnouncementPinID {
				t.Fatalf("note %q, sent %q; want the clear, the line and its pin", note, sent)
			}
			if got.AnnouncementPinID == "" || got.AnnouncementPinID == old.AnnouncementPinID || got.AnnouncementPin != 1 {
				t.Fatalf("record %+v, want the new line's id", got)
			}
			if !slices.Contains(wa.calls, "unpin "+ws.Announcement+" "+old.AnnouncementPinID) {
				t.Fatalf("calls %q, want the old line taken down", wa.calls)
			}
			quiet, _ := os.ReadFile(filepath.Join(dir, "sessions", "1", "quiet-ids"))
			if !strings.Contains(string(quiet), got.AnnouncementPinID) {
				t.Fatalf("quiet-ids %q, want the new line's id", quiet)
			}
			// The same dispatcher binding again pins nothing more.
			before = len(wa.sent)
			bindAs(t, s, ws, "1")
			if len(wa.sent) != before {
				t.Fatalf("a bind after the clear sent %q", wa.sent[before:])
			}
			// The next dispatcher takes down the line this /new pinned.
			statedir.WriteFile(filepath.Join(dir, "sessions", "1", "stop"), "")
			bindAs(t, s, ws, "2")
			if !slices.Contains(wa.calls, "unpin "+ws.Announcement+" "+got.AnnouncementPinID) {
				t.Fatalf("calls %q, want the next dispatcher to take down %s", wa.calls, got.AnnouncementPinID)
			}
		})
	}
}

// The one reply of a /new in the Announcement names why the chat was not cleared.
func TestNewInTheAnnouncementSaysWhyItDidNotClear(t *testing.T) {
	nc := newCatchFixture(t)
	ws := savedWorkspace(t, nc.dir, "shop-api")
	if _, err := workspaces.Update(nc.dir, ws.ID, func(w *workspaces.Workspace) {
		w.Announcement, w.DispatcherSession = nc.group, 1
	}); err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(nc.dir, "sessions", "1")
	statedir.WriteFile(filepath.Join(d, workspaces.File), ws.ID+"\n")
	statedir.WriteFile(filepath.Join(d, statedir.RoleFile), "dispatcher\n")
	key := permission.PermKey{N: 2, ID: "PROMPT1"}
	nc.s.perms.Open[key] = make(chan string, 1)
	nc.s.perms.Meta[key] = permission.PermMeta{Chat: nc.group, Opened: time.Now().Unix(), Code: "2a"}
	nc.rebindAfterTyping()
	nc.send("/new")
	r := nc.replies()
	if len(r) != 1 || !strings.Contains(r[0], freshReply) || !strings.Contains(r[0], "not cleared: a permission prompt waits there") {
		t.Fatalf("replies %q, want the fresh reply naming the prompt", r)
	}
	if slices.Contains(nc.wa.sent, "clear "+nc.group) {
		t.Fatalf("sent %q, want no clear", nc.wa.sent)
	}
}

// A pin that fails after the clear leaves no saved id, so no later dispatcher takes down a
// message that is not the pin.
func TestNewInTheAnnouncementWithAFailedPinSavesNoID(t *testing.T) {
	s, wa, dir, ws := annPinRig(t)
	statedir.WriteFile(filepath.Join(dir, "sessions", "1", "group"), ws.Announcement+"\n")
	bindAs(t, s, ws, "1")
	wa.pinErr = true
	s.newClearAndPin(1, filepath.Join(dir, "sessions", "1"))
	if got, _ := workspaces.LoadIn(dir, ws.ID); got.AnnouncementPinID != "" {
		t.Fatalf("pin id %q, want none after a failed pin", got.AnnouncementPinID)
	}
}

// A send that comes while the Announcement clears waits in the outbox and goes after the clear,
// so the clear never takes it; a prompt that opens then is still open afterwards.
func TestNewInTheAnnouncementHoldsWhatComesDuringTheClear(t *testing.T) {
	s, wa, dir, ws := annPinRig(t)
	statedir.WriteFile(filepath.Join(dir, "sessions", "1", "group"), ws.Announcement+"\n")
	bindAs(t, s, ws, "1")
	key := permission.PermKey{N: 2, ID: "LATE"}
	var held bool
	wa.onClear = func(string) {
		s.mu.Lock()
		held = s.othersWait(time.Now(), ws.Announcement)
		s.mu.Unlock()
		waitIn(t, s, ws.Announcement, "LATE1", "came during the clear", time.Now())
		s.perms.Mu.Lock()
		s.perms.Open[key] = make(chan string, 1)
		s.perms.Meta[key] = permission.PermMeta{Chat: ws.Announcement, Opened: time.Now().Unix(), Code: "2b"}
		s.perms.Mu.Unlock()
	}
	s.newClearAndPin(1, filepath.Join(dir, "sessions", "1"))
	if !held {
		t.Fatal("a direct send could go to the Announcement while it cleared")
	}
	items, _ := s.out.Items(ws.Announcement)
	if len(items) == 0 || items[0].ID != "LATE1" {
		t.Fatalf("outbox %+v, want the late send kept first", items)
	}
	if !s.perms.HasOpenCode(ws.Announcement, 2) {
		t.Fatal("the late prompt was removed")
	}
}

// The intro is rebuilt from the session files, so a status pin keeps no copy of it.
func TestStatusPinKeepsNoIntroCopy(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	if _, err := os.Stat(filepath.Join(nc.dir, "sessions", "1", "intro-pin")); !os.IsNotExist(err) {
		t.Fatalf("intro-pin is there: %v", err)
	}
}

// A clear that fails leaves the group as it is: no intro, no pin, no error in the chat.
func TestNewFromWhatsAppWithAFailedClearChangesNothing(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	nc.wa.clearErr = errors.New("clear refused")
	nc.rebindAfterTyping()
	nc.send("/new")
	got := nc.fromClear()
	if len(got) != 2 || !strings.Contains(got[1], freshReply) {
		t.Fatalf("after the clear %q; want only the reply", got)
	}
}

// A pin that fails says nothing in the chat; the reply still comes once.
func TestNewFromWhatsAppWithAFailedPinSaysNothing(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	nc.wa.pinErr = true
	nc.rebindAfterTyping()
	nc.send("/new")
	got := nc.fromClear()
	if len(got) != 4 || !strings.HasPrefix(got[2], "pin ") || !strings.Contains(got[3], freshReply) {
		t.Fatalf("after the clear %q; want clear, intro, pin try, reply", got)
	}
	if r := nc.replies(); len(r) != 1 {
		t.Fatalf("replies %q, want one", r)
	}
}

// With no rebind there is nothing to clear: the group keeps its chat.
func TestNewWithoutARebindNeverClears(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	nc.send("/new")
	if got := nc.fromClear(); got != nil {
		t.Fatalf("cleared with no rebind: %q", got)
	}
}

// The clear chat change names the group in WhatsApp Web's index shape, in the collection the
// phone reads it from.
func TestClearPatchHasWhatsAppWebShape(t *testing.T) {
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	p, err := clearPatch("123@g.us", at)
	if err != nil {
		t.Fatal(err)
	}
	m := p.Mutations[0]
	if p.Type != "regular_high" || strings.Join(m.Index, " ") != "clearChat 123@g.us 1 0" || m.Version != 6 ||
		m.Value.GetClearChatAction().GetMessageRange().GetLastMessageTimestamp() != at.Unix() {
		t.Fatalf("patch %+v", p)
	}
}

// The phone keeps a message from the same second as the clear. So the clear waits for the
// next whole second, and every message sent before the wait is older than the clear.
func TestClearWaitEndsOnTheNextWholeSecond(t *testing.T) {
	sec := time.Date(2026, 11, 27, 4, 42, 7, 0, time.UTC)
	next := sec.Add(time.Second)
	for _, c := range []struct {
		name string
		now  time.Time
		wait time.Duration
	}{
		{"mid second", sec.Add(300 * time.Millisecond), 700 * time.Millisecond},
		{"exactly on a second", sec, time.Second},
		{"one nanosecond before the next second", next.Add(-time.Nanosecond), time.Nanosecond},
	} {
		wait, at := clearWait(c.now)
		if wait != c.wait || !at.Equal(next) {
			t.Errorf("%s: wait %v at %v, want %v at %v", c.name, wait, at, c.wait, next)
		}
	}
}

// An empty harness file still gives the full intro, with the agent shown as unknown.
func TestIntroForShowsUnknownForAnEmptyHarness(t *testing.T) {
	d := t.TempDir()
	statedir.WriteFile(filepath.Join(d, "project"), "work\n")
	statedir.WriteFile(filepath.Join(d, "harness"), "\n")
	if got, want := introFor(3, d), launcher.PinText(3, "", "unknown", "work", "unknown", "unknown", "unknown", "unknown"); got != want {
		t.Fatalf("intro %q, want %q", got, want)
	}
}

// The intro a /new pins again names the terminal of the session's pane.
func TestIntroForNamesWhereTheAgentRuns(t *testing.T) {
	d := filepath.Join(t.TempDir(), "sessions", "3")
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, "project"), "work\n")
	statedir.WriteFile(filepath.Join(d, "harness"), "Codex\n")
	statedir.WriteFile(filepath.Join(d, "pane"), `{"backend":"tmux","pane":"%1"}`+"\n")
	if got, want := introFor(3, d), launcher.PinText(3, "", "Codex", "work", "tmux", "unknown", "unknown", "unknown"); got != want {
		t.Fatalf("intro %q, want %q", got, want)
	}
}

// ompExtension puts an omp extension with this text where walkie install puts it.
func ompExtension(t *testing.T, text string) {
	t.Helper()
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".omp", "agent", "extensions")
	os.MkdirAll(dir, 0o700)
	statedir.WriteFile(filepath.Join(dir, "walkie.ts"), text)
}

// An omp session types /new only when its installed extension reports the new conversation.
// An old extension, the stub a checkout installs, or none at all gets one reply and no typing.
func TestNewForOmpNeedsTheReportingExtension(t *testing.T) {
	for name, tc := range map[string]struct {
		ext   string
		typed bool
	}{
		"wired":   {`exec(["new-session"], undefined, body)`, true},
		"old":     {`exec(["watch-target", "--harness-id", id])`, false},
		"stub":    {wiring.OmpExtensionStub, false},
		"missing": {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			nc := newCatchFixture(t)
			statedir.WriteFile(filepath.Join(nc.dir, "sessions", "1", "harness"), "OMP\n")
			if tc.ext != "" {
				ompExtension(t, tc.ext)
			}
			nc.rebindAfterTyping()
			nc.send("/new")
			if tc.typed != (len(nc.typed) == 2) {
				t.Fatalf("typed %q", nc.typed)
			}
			r := nc.replies()
			if tc.typed && (len(r) != 1 || !strings.Contains(r[0], freshReply)) {
				t.Fatalf("replies %q, want the new session reply", r)
			}
			if !tc.typed && (len(r) != 1 || !strings.Contains(r[0], "omp extension does not report /new; run walkie install")) {
				t.Fatalf("replies %q, want the not-wired line", r)
			}
		})
	}
}

// /new types only into an idle prompt: a typed draft, a dialog or a running turn gets nothing,
// and a herdr pane, which walkie cannot read, says so.
func TestNewTypesOnlyIntoAnIdlePane(t *testing.T) {
	cases := []struct{ name, screen, pane, reply string }{
		{name: "a typed draft", screen: claudeScreen(claudeDone, "❯\u00a0half a thought"),
			reply: "/new: the agent looks busy; send /new again when it is idle."},
		{name: "a running turn", screen: claudeScreen([]string{"✽ Bootstrapping… (11s · ↓ 589 tokens)"}, reset+grey+"❯\u00a0"+reset),
			reply: "/new: the agent looks busy; send /new again when it is idle."},
		{name: "a herdr pane", pane: `{"backend":"herdr","pane":"p1"}`,
			reply: "/new: walkie cannot read a herdr pane yet; type /new in its own terminal."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nc := newCatchFixture(t)
			nc.screen = tc.screen
			if tc.pane != "" {
				statedir.WriteFile(filepath.Join(nc.dir, "sessions", "1", "pane"), tc.pane+"\n")
				old := terminals.RealTermRun
				terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
					if len(argv) > 2 && argv[0] == "herdr" && argv[2] == "process-info" {
						return `{"result":{"process_info":{"foreground_processes":[{"pid":9800002}]}}}`, nil
					}
					return old(ctx, argv, dir)
				}
				t.Cleanup(func() { terminals.RealTermRun = old })
			}
			nc.send("/new")
			if len(nc.typed) != 0 {
				t.Fatalf("typed %q into a pane walkie may not use", nc.typed)
			}
			got := nc.replies()
			if len(got) != 1 || !strings.Contains(got[0], tc.reply) {
				t.Fatalf("replies %q, want %q", got, tc.reply)
			}
		})
	}
}

// A send that waits while /new clears its chat stays queued: the outbox must not slip it into
// the chat between the clear and the backlog set-aside.
func TestNewClearHoldsAQueuedSend(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	d := filepath.Join(nc.dir, "sessions", "1")
	now := time.Now()
	waitIn(t, nc.s, nc.group, "OLD1", "from the old chat", now.Add(-time.Minute))

	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	nc.wa.onClear = func(string) {
		once.Do(func() { close(entered) })
		<-release
	}
	done := make(chan struct{})
	go func() { nc.s.clearAndPin(1, d); close(done) }()
	<-entered
	// The clear runs now. The outbox loop would fire here; it must take nothing.
	if did, _ := nc.s.sendNext(now); did {
		t.Error("sendNext sent while the clear ran, want the item held")
	}
	close(release)
	<-done
	for _, line := range nc.wa.sent {
		if line == "text "+nc.group+" from the old chat" {
			t.Fatalf("the waiting text went out during the clear: %q", nc.wa.sent)
		}
	}
	items, _ := nc.s.out.Items(nc.group)
	if len(items) != 0 {
		t.Fatalf("outbox %+v, want it empty: the old text set aside, the pin sent at once", items)
	}
}

// An item picked before the mark whose upload ends after it must not go either: sendPicked
// holds it the way pickNext holds a waiting one.
func TestNewClearHoldsAnItemPickedBeforeTheMark(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	now := time.Now()
	waitIn(t, nc.s, nc.group, "OLD2", "picked before the clear", now.Add(-time.Minute))

	nc.s.mu.Lock()
	it, _, _, _ := nc.s.pickNext(now)
	nc.s.mu.Unlock()
	if it == nil {
		t.Fatal("pickNext took nothing, want the waiting item")
	}
	nc.s.mu.Lock()
	nc.s.markClearing(nc.group)
	before := len(nc.wa.sent)
	after := nc.s.sendPicked(*it, nil, "", now)
	nc.s.mu.Unlock()
	if after != nil {
		t.Error("sendPicked answered a held item, want nothing back")
	}
	if len(nc.wa.sent) != before {
		t.Fatalf("a held item went out: %q", nc.wa.sent[before:])
	}
	items, _ := nc.s.out.Items(nc.group)
	if len(items) != 1 || items[0].ID != "OLD2" {
		t.Fatalf("outbox %+v, want the old text still waiting", items)
	}
}

// A send queued while the clear runs waits too: pickNext holds it until the set-aside. The
// limiter is shut so the send queues instead of going at once.
func TestNewClearHoldsASendQueuedDuringTheClear(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	d := filepath.Join(nc.dir, "sessions", "1")
	nc.s.limit = delivery.NewLimiter(0, 0, 0)
	now := time.Now()

	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	nc.wa.onClear = func(string) {
		once.Do(func() { close(entered) })
		<-release
	}
	done := make(chan struct{})
	go func() { nc.s.clearAndPin(1, d); close(done) }()
	<-entered
	if r := nc.s.handle(wire.Request{Cmd: "send", To: nc.group, Text: "typed during the clear"}); r.Status != "queued" {
		t.Fatalf("send: %+v, want it queued behind the shut limiter", r)
	}
	nc.s.limit = delivery.NewLimiter(60, 60, 60)
	if did, _ := nc.s.sendNext(now); did {
		t.Error("sendNext sent during the clear, want the item held")
	}
	close(release)
	<-done
	for _, line := range nc.wa.sent {
		if line == "text "+nc.group+" typed during the clear" {
			t.Fatalf("a text queued during the clear went out: %q", nc.wa.sent)
		}
	}
}

// A second clear of the same group lifts its own mark, so the loop sends again afterwards.
// Two overlapping clears are impossible: newWaits lets one /new per session wait at a time.
func TestNewClearTwiceInARowSendsAgain(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	d := filepath.Join(nc.dir, "sessions", "1")

	nc.s.clearAndPin(1, d)
	nc.s.clearAndPin(1, d)
	if r := nc.s.handle(wire.Request{Cmd: "send", To: nc.group, Text: "after two clears"}); !r.OK || r.Status == "queued" {
		t.Fatalf("send after two clears: %+v, want it sent at once", r)
	}
	if got := lastSent(nc.wa); got != "text "+nc.group+" after two clears" {
		t.Fatalf("last sent %q, want the text after two clears", got)
	}
}

// A clear that fails drops the mark, so the held send goes out on the loop's next turn.
func TestNewClearFailureLetsTheLoopSend(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	d := filepath.Join(nc.dir, "sessions", "1")
	waitIn(t, nc.s, nc.group, "OLD1", "from the old chat", time.Now().Add(-time.Minute))
	nc.wa.clearErr = errors.New("clear refused")
	nc.s.clearAndPin(1, d)
	if did, _ := nc.s.sendNext(time.Now()); !did {
		t.Fatal("the loop took nothing after a failed clear")
	}
	if got := lastSent(nc.wa); got != "text "+nc.group+" from the old chat" {
		t.Fatalf("last sent %q, want the held text after the failed clear", got)
	}
}

// A clear that fails drops the mark, so a later send is not stuck behind it.
func TestNewClearFailureDropsTheMark(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	d := filepath.Join(nc.dir, "sessions", "1")
	nc.wa.clearErr = errors.New("clear refused")
	nc.s.clearAndPin(1, d)
	if r := nc.s.handle(wire.Request{Cmd: "send", To: nc.group, Text: "after a failed clear"}); !r.OK || r.Status == "queued" {
		t.Fatalf("send after a failed clear: %+v, want it sent at once", r)
	}
	nc.s.mu.Lock()
	held := nc.s.clearing[nc.group]
	nc.s.mu.Unlock()
	if held {
		t.Fatal("the mark survived a failed clear")
	}
}

// A session with no project pins nothing; the mark still drops and the next send goes.
func TestNewClearWithNoProjectDropsTheMark(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	os.Remove(filepath.Join(nc.dir, "sessions", "1", "project"))
	d := filepath.Join(nc.dir, "sessions", "1")
	nc.s.clearAndPin(1, d)
	if r := nc.s.handle(wire.Request{Cmd: "send", To: nc.group, Text: "after an empty clear"}); !r.OK || r.Status == "queued" {
		t.Fatalf("send after an empty clear: %+v, want it sent at once", r)
	}
	nc.s.mu.Lock()
	held := nc.s.clearing[nc.group]
	nc.s.mu.Unlock()
	if held {
		t.Fatal("the mark survived an empty pin body")
	}
}

// A pin queued during the clear still goes out once the clear ends. The limiter is shut so
// clearAndPin queues its pin instead of pinning at once.
func TestNewClearLetsAQueuedPinGoAfterwards(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	os.Remove(filepath.Join(nc.dir, "sessions", "1", "status-id"))
	d := filepath.Join(nc.dir, "sessions", "1")
	nc.s.limit = delivery.NewLimiter(0, 0, 0)
	nc.s.clearAndPin(1, d)
	items, _ := nc.s.out.Items(nc.group)
	if len(items) != 1 || items[0].Kind != delivery.OutboxPin {
		t.Fatalf("outbox %+v, want only the pin queued during the clear", items)
	}
	nc.s.limit = delivery.NewLimiter(60, 60, 60)
	if did, _ := nc.s.sendNext(time.Now()); !did {
		t.Fatal("the queued pin did not go after the clear")
	}
	if nc.s.out.Count(nc.group) != 0 {
		t.Fatal("the pin stayed queued after the clear")
	}
}

// A WhatsApp /new binds a fresh conversation in the same pane, so the pane and the harness take
// the group name again.
func TestNewFromWhatsAppNamesTheSession(t *testing.T) {
	nc := newCatchFixture(t)
	nc.pinIntro(t)
	nc.introAfterNew()
	nc.s.wakes.Wait()
	var titled bool
	for _, c := range nc.renames {
		if len(c) > 2 && c[2] == "select-pane" && c[len(c)-1] == "Session 1" {
			titled = true
		}
	}
	if !titled {
		t.Fatalf("calls %q, want the pane titled Session 1 after /new", nc.renames)
	}
}

// A hold refuses both forms of new and resume, so a held order is never lost to a session change.
func TestHoldRefusesNewAndResumeInBothForms(t *testing.T) {
	for _, word := range []string{"new", "/new", "resume", "/resume"} {
		t.Run(word, func(t *testing.T) {
			nc := newCatchFixture(t)
			nc.send("hold")
			nc.send(word)
			if len(nc.typed) != 0 {
				t.Fatalf("typed %q during a hold", nc.typed)
			}
			if !slices.ContainsFunc(nc.wa.sentLines(), func(l string) bool {
				return strings.Contains(l, "Send or cancel the held messages before changing the session.")
			}) {
				t.Fatalf("replies %q", nc.wa.sentLines())
			}
		})
	}
}
