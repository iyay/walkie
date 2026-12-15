package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/lifecycle"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
)

// The name a user picks is typed into a harness pane as keys, so only plain letters, digits,
// spaces and dashes may pass, and never more than 24 of them.
func TestRenameTextRule(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"api-work", "api-work", true},
		{"  API   work  ", "API work", true},
		{"a", "a", true},
		{"Fix 2 bugs", "Fix 2 bugs", true},
		{strings.Repeat("a", 24), strings.Repeat("a", 24), true},
		{strings.Repeat("a", 25), "", false},
		{"", "", false},
		{"     ", "", false},
		{"kopi☕", "", false},
		{"café", "", false},
		{"a;b", "", false},
		{"a/b", "", false},
		{`a"b`, "", false},
		{"a'b", "", false},
		{"a`b", "", false},
		{"a\nb", "", false},
		{"a\tb", "", false},
		{"#3 x", "", false},
		{"api\u00a0work", "", false},
		{"api\u2028work", "", false},
		{"api work\n", "api work", true},
		{"\n api", "api", true},
	}
	for _, c := range cases {
		got, ok := renameText(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("renameText(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

// validGroupName guards what is typed into a pane. It takes a custom name only when the name
// rule takes its text, and still takes every form it took before.
func TestValidGroupNameTakesCustomNames(t *testing.T) {
	good := []string{"Session 4", "#4 lyra", "#4 api-work", "#12 Fix 2 bugs", "#4 " + strings.Repeat("a", 24)}
	for _, name := range good {
		if !validGroupName(name) {
			t.Errorf("validGroupName(%q) = false, want true", name)
		}
	}
	bad := []string{
		"#4 " + strings.Repeat("a", 25), "#4 ", "#4  ", "#4 kopi☕", "#4 café", "#4 a;b", "#4 a/b",
		`#4 a"b`, "#4 a`b", "#4 a\nb", "#4 a\tb", "#4 #3 x", "#4 api  work", "#4 api ", "#123 api",
		"api", "lyra", "Session x",
	}
	for _, name := range bad {
		if validGroupName(name) {
			t.Errorf("validGroupName(%q) = true, want false", name)
		}
	}
}

// renameRig is a live Claude Code session group with a tmux pane. The fake terminal keeps the
// pane titles it is asked to set, so a test sees that the pane took the new name.
type renameRig struct {
	s      *server
	wa     *fakeWA
	dir, g string
	d      string
	titles []string
}

func newRenameRig(t *testing.T, harness string) *renameRig {
	t.Helper()
	s, wa, dir, g := helpRig(t, harness)
	r := &renameRig{s: s, wa: wa, dir: dir, g: g, d: filepath.Join(dir, "sessions", "1")}
	statedir.WriteFile(filepath.Join(r.d, "name"), "ouranos\n")
	statedir.WriteFile(filepath.Join(r.d, "pane"), `{"backend":"tmux","pane":"%5"}`+"\n")
	old := terminals.RealTermRun
	var mu sync.Mutex
	terminals.RealTermRun = func(_ context.Context, argv []string, _ string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if len(argv) > 6 && argv[2] == "select-pane" {
			r.titles = append(r.titles, argv[len(argv)-1])
		}
		return "%5\n", nil
	}
	t.Cleanup(func() { s.wakes.Wait(); terminals.RealTermRun = old })
	return r
}

func (r *renameRig) send(m wire.InMsg) {
	if m.Chat == "" {
		m.Chat = r.g
	}
	if m.ID == "" {
		m.ID = "R1"
	}
	r.s.onMessage(m)
	r.s.wakes.Wait()
}

// reply is the last text the daemon sent to the group, without the fake's prefix.
func (r *renameRig) reply() string {
	return strings.TrimPrefix(lastLine(r.wa), "text "+r.g+" ")
}

func (r *renameRig) name() string {
	return strings.TrimSpace(statedir.SessionFile(r.d, "name"))
}

// otherSession adds session n with a name, as a session that holds its number.
func otherSession(t *testing.T, dir string, n int, name string, paused bool) {
	t.Helper()
	liveSession(t, dir, n, "")
	d := filepath.Join(dir, "sessions", strconv.Itoa(n))
	statedir.WriteFile(filepath.Join(d, "name"), name+"\n")
	if paused {
		statedir.WriteFile(filepath.Join(d, "stop"), "")
	}
}

func TestRenameRenamesTheSessionEverywhere(t *testing.T) {
	for _, text := range []string{"/rename  api   work ", "/RENAME api work", "/Rename api work"} {
		r := newRenameRig(t, "Claude Code")
		r.ownPane(t, idleClaude)
		r.send(wire.InMsg{Text: text})
		if r.name() != "api work" {
			t.Fatalf("%q: name file %q", text, r.name())
		}
		if len(r.wa.renamed) != 1 || r.wa.renamed[0] != r.g+" #1 api work" {
			t.Fatalf("%q: renamed %q", text, r.wa.renamed)
		}
		if len(r.titles) == 0 || r.titles[len(r.titles)-1] != "#1 api work" {
			t.Fatalf("%q: pane titles %q, want #1 api work", text, r.titles)
		}
		if got := r.reply(); got != "Renamed to #1 api work. The harness follows once it is idle." {
			t.Fatalf("%q: reply %q", text, got)
		}
		if q := readQueue(t, r.dir, 1); len(q) != 0 {
			t.Fatalf("%q: queued %+v", text, q)
		}
	}
}

// The group hears when the harness keeps its old name, and why. A pane that takes the name
// gets no extra line.
func TestRenameTellsAHarnessWalkieCannotRenameKeepsItsName(t *testing.T) {
	for _, tc := range []struct {
		name    string
		harness string
		// owned gives the pane a recorded harness process that runs in it, so walkie may type there.
		owned   bool
		screen  string
		replies []string
	}{
		// OpenCode keeps its own conversation name, so the reply must not promise the harness follows.
		{name: "a harness with no rename", harness: "OpenCode",
			replies: []string{"Renamed to #1 api. The harness keeps its own name."}},
		// After a restart the recorded process is gone, so walkie may not type into the pane.
		{name: "a pane walkie does not own", harness: "Claude Code",
			replies: []string{"Renamed to #1 api. The harness did not take the name: walkie cannot type into its pane. Type /walkie in its tab, then send /rename again."}},
		{name: "a pane that stays busy", harness: "Claude Code", owned: true, screen: busyClaude,
			replies: []string{
				"The harness did not take the new name: it stayed busy too long. Send /rename again when it is idle.",
				"Renamed to #1 api. The harness follows once it is idle.",
			}},
		{name: "a pane that takes the name", harness: "Claude Code", owned: true, screen: idleClaude,
			replies: []string{"Renamed to #1 api. The harness follows once it is idle."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRenameRig(t, tc.harness)
			if tc.owned {
				r.ownPane(t, tc.screen)
			}
			r.send(wire.InMsg{Text: "/rename api"})
			var got []string
			for _, line := range r.wa.sentLines() {
				got = append(got, strings.TrimPrefix(line, "text "+r.g+" "))
			}
			if !slices.Equal(got, tc.replies) {
				t.Fatalf("replies %q, want %q", got, tc.replies)
			}
		})
	}
}

// ownPane records a live harness process that runs in the rig's pane, and shows screen there.
func (r *renameRig) ownPane(t *testing.T, screen string) {
	t.Helper()
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		9800002: {ppid: 9800003, command: "claude", start: lstart(at)},
		9800003: {ppid: 1, command: "-zsh", start: lstart(at)},
	})
	statedir.WriteFile(filepath.Join(r.d, "harness-pid"), `{"pid":9800002,"start":`+strconv.FormatInt(at.Unix(), 10)+"}\n")
	inner := terminals.RealTermRun
	terminals.RealTermRun = func(ctx context.Context, argv []string, dir string) (string, error) {
		switch {
		case len(argv) > 2 && argv[2] == "display-message":
			return "9800003\n", nil
		case len(argv) > 2 && argv[2] == "capture-pane":
			return screen, nil
		}
		return inner(ctx, argv, dir)
	}
}

// Only a whole /rename that ends at a space or the end is the word. Anything else is an order.
func TestRenameLeavesEveryOtherMessageToTheAgent(t *testing.T) {
	for _, m := range []wire.InMsg{
		{Text: "rename api"},
		{Text: "/renamed the plan"},
		{Text: "/rename:api"},
		{Text: "/rename api", Forwarded: true},
		{Text: "/rename api", Quoted: "SENT1"},
		{Text: "/rename api", Attachment: &wire.Attachment{Kind: "document", Name: "a.txt"}},
	} {
		r := newRenameRig(t, "Claude Code")
		r.send(m)
		if r.name() != "ouranos" || r.wa.renameCalls != 0 {
			t.Fatalf("%+v renamed: name %q, calls %d", m, r.name(), r.wa.renameCalls)
		}
		if len(readQueue(t, r.dir, 1)) != 1 {
			t.Fatalf("%+v did not reach the agent", m)
		}
	}
}

func TestRenameWorksWhilePausedAndDuringAHold(t *testing.T) {
	r := newRenameRig(t, "Claude Code")
	statedir.WriteFile(filepath.Join(r.d, "stop"), "")
	r.send(wire.InMsg{Text: "/rename paused one"})
	if r.name() != "paused one" {
		t.Fatalf("paused: name %q", r.name())
	}
	r = newRenameRig(t, "Claude Code")
	r.send(wire.InMsg{ID: "H", Text: "hold"})
	r.send(wire.InMsg{ID: "R2", Text: "/rename held one"})
	h, err := r.s.q.ReadHold(r.s.dir, r.g)
	if r.name() != "held one" || err != nil || len(h.Pending) != 0 {
		t.Fatalf("hold: name %q, hold %+v %v", r.name(), h, err)
	}
}

// Every refusal says why and changes neither the name file nor the group.
func TestRenameRefusals(t *testing.T) {
	const rule = "Not renamed: a name has 1 to 24 letters, digits, spaces or dashes."
	cases := []struct {
		text, want string
		setup      func(t *testing.T, dir string)
	}{
		{"/rename kopi☕", rule, nil},
		{"/rename " + strings.Repeat("a", 25), rule, nil},
		{"/rename API", "Not renamed: session #2 already uses that name.", func(t *testing.T, dir string) { otherSession(t, dir, 2, "api", false) }},
		{"/rename api", "Not renamed: session #3 already uses that name.", func(t *testing.T, dir string) { otherSession(t, dir, 3, "Api", true) }},
	}
	for _, c := range cases {
		r := newRenameRig(t, "Claude Code")
		if c.setup != nil {
			c.setup(t, r.dir)
		}
		r.send(wire.InMsg{Text: c.text})
		if got := r.reply(); got != c.want {
			t.Fatalf("%q: reply %q, want %q", c.text, got, c.want)
		}
		if r.name() != "ouranos" || r.wa.renameCalls != 0 || len(r.titles) != 0 {
			t.Fatalf("%q changed things: name %q, calls %d, titles %q", c.text, r.name(), r.wa.renameCalls, r.titles)
		}
		if len(readQueue(t, r.dir, 1)) != 0 {
			t.Fatalf("%q reached the agent", c.text)
		}
	}
}

// A session that lifecycle.Dead reports gave its name back, so another session may take it.
func TestRenameTakesTheNameOfADeadSession(t *testing.T) {
	r := newRenameRig(t, "Claude Code")
	d := filepath.Join(r.dir, "sessions", "2")
	os.MkdirAll(d, 0o700)
	// An owner whose process is gone, quiet for seven hours: the same dead session lifecycle.PickName skips.
	quiet := strconv.FormatInt(time.Now().Add(-7*time.Hour).Unix(), 10) + "\n"
	for name, body := range map[string]string{
		"name": "api\n", "harness": "OMP\n", "harness-id": "own-id\n",
		"owner": `{"pid":9800802,"start":1000}` + "\n", "seen": quiet,
	} {
		statedir.WriteFile(filepath.Join(d, name), body)
	}
	useFakeProcs(t, map[int]fakeProc{})
	if !lifecycle.Dead(&clienv.Env{Dir: r.dir}, 2) {
		t.Fatal("the fixture session is not dead")
	}
	r.send(wire.InMsg{Text: "/rename api"})
	if r.name() != "api" {
		t.Fatalf("name %q, reply %q", r.name(), r.reply())
	}
}

// When WhatsApp will not take the group name, the old name stays everywhere.
func TestRenameKeepsTheOldNameWhenTheGroupRenameFails(t *testing.T) {
	r := newRenameRig(t, "Claude Code")
	r.wa.renameErr = true
	r.send(wire.InMsg{Text: "/rename api"})
	if r.name() != "ouranos" || len(r.titles) != 0 {
		t.Fatalf("name %q, titles %q", r.name(), r.titles)
	}
	if got := r.reply(); !strings.HasPrefix(got, "Not renamed: the group name could not change: ") {
		t.Fatalf("reply %q", got)
	}
}

func TestRenameOutsideASessionGroupIsRefused(t *testing.T) {
	s, wa, _, ws := announcementRig(t)
	s.background = func(f func()) { f() }
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "R1", Text: "/rename api"})
	s.wakes.Wait()
	if got := lastLine(wa); got != "text "+ws.Announcement+" "+renameOutside || wa.renameCalls != 0 {
		t.Fatalf("reply %q, calls %d", got, wa.renameCalls)
	}
}

// The refusal must not start with the word, so an echo of the daemon's own note is never read
// as a /rename.
func TestRenameOutsideReplyIsNotTheWord(t *testing.T) {
	if _, ok := renameWord(wire.InMsg{Text: renameOutside}); ok {
		t.Fatalf("%q reads as /rename", renameOutside)
	}
}

// A group made on the phone waits for its launch answer. A /rename there launches nothing and
// gets the refusal line.
func TestRenameInAPendingPhoneGroupIsRefused(t *testing.T) {
	s, wa, _, launched := choiceRig(t)
	s.background = func(f func()) { f() }
	s.onJoinedGroup(groupEvent(s))
	// Taking the group renames it to Creating… once; /rename must add none.
	before := wa.renameCalls
	s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "R1", Text: "/rename api"})
	s.wakes.Wait()
	if got := lastLine(wa); got != "text "+adoptGroup+" "+renameOutside || len(*launched) != 0 || wa.renameCalls != before {
		t.Fatalf("reply %q, launched %v, renames %d", got, *launched, wa.renameCalls)
	}
}

// A session with no name file keeps Session <n> when the group rename fails: the file is gone
// again, not left holding the name WhatsApp refused.
func TestRenameFailureLeavesNoNameFileWhenThereWasNone(t *testing.T) {
	r := newRenameRig(t, "Claude Code")
	os.Remove(filepath.Join(r.d, "name"))
	r.wa.renameErr = true
	r.send(wire.InMsg{Text: "/rename api"})
	if statedir.FileExists(filepath.Join(r.d, "name")) {
		t.Fatalf("name file holds %q", r.name())
	}
}

// useWords swaps the session word list for a short one, so a test can leave exactly the words
// it wants free.
func useWords(t *testing.T, words ...string) {
	t.Helper()
	old := chatgroups.SessionWords
	chatgroups.SessionWords = words
	t.Cleanup(func() { chatgroups.SessionWords = old })
}

// /rename with no name takes a new word the way a new group does: never the session's own word
// and never one a live or paused session holds.
func TestRenameWithNoNamePicksANewWord(t *testing.T) {
	for _, text := range []string{"/rename", "/rename   "} {
		r := newRenameRig(t, "Claude Code")
		r.ownPane(t, idleClaude)
		useWords(t, "ouranos", "lyra", "vega", "deneb")
		otherSession(t, r.dir, 2, "lyra", false)
		otherSession(t, r.dir, 3, "vega", true)
		r.send(wire.InMsg{Text: text})
		if r.name() != "deneb" {
			t.Fatalf("%q: name %q, reply %q", text, r.name(), r.reply())
		}
		if len(r.wa.renamed) != 1 || r.wa.renamed[0] != r.g+" #1 deneb" {
			t.Fatalf("%q: renamed %q", text, r.wa.renamed)
		}
		if len(r.titles) == 0 || r.titles[len(r.titles)-1] != "#1 deneb" {
			t.Fatalf("%q: pane titles %q", text, r.titles)
		}
		if got := r.reply(); got != "Renamed to #1 deneb. The harness follows once it is idle." {
			t.Fatalf("%q: reply %q", text, got)
		}
	}
}

// With no free word the session keeps its name, and the reply says why.
func TestRenameWithNoNameWhenEveryWordIsTaken(t *testing.T) {
	r := newRenameRig(t, "Claude Code")
	useWords(t, "ouranos", "lyra")
	otherSession(t, r.dir, 2, "lyra", true)
	r.send(wire.InMsg{Text: "/rename"})
	if got := r.reply(); got != "Not renamed: every session word is taken." {
		t.Fatalf("reply %q", got)
	}
	if r.name() != "ouranos" || r.wa.renameCalls != 0 || len(r.titles) != 0 {
		t.Fatalf("changed things: name %q, calls %d, titles %q", r.name(), r.wa.renameCalls, r.titles)
	}
}
