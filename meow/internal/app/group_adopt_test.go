package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/launcher"
	"walkie/internal/phonestart"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

const (
	adoptCommunity = "120363000000000090@g.us"
	adoptGroup     = "120363000000000091@g.us"
)

// adoptRig is a daemon with one workspace whose community the phone can add a group to.
func adoptRig(t *testing.T) (*server, *fakeWA, string, workspaces.Workspace) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	w := workspaces.Workspace{ID: "ws_ab12cd34ef56ab78", Root: t.TempDir(), Name: "proj", Kind: "dir", Dispatcher: "Codex", Backend: "tmux",
		Community: adoptCommunity, Announcement: "120363000000000092@g.us", Stage: wsops.StageAnnouncement}
	s.background = func(f func()) { f() }
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	return s, wa, dir, w
}

func groupEvent(s *server) chatgroups.PhoneGroup {
	user, _ := s.wa.Self()
	return chatgroups.PhoneGroup{ID: adoptGroup, Type: "new", Senders: []string{"999@lid", user}, Parent: adoptCommunity}
}

func pendingOf(t *testing.T, dir string) (chatgroups.PendingGroup, bool) {
	t.Helper()
	p, err := chatgroups.LoadPendingGroup(dir, adoptGroup)
	if os.IsNotExist(err) {
		return chatgroups.PendingGroup{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return p, true
}

func TestPhoneGroupInACommunityIsTaken(t *testing.T) {
	s, _, dir, w := adoptRig(t)
	s.onJoinedGroup(groupEvent(s))
	p, ok := pendingOf(t, dir)
	if !ok || p.Group != adoptGroup || p.Workspace != w.ID {
		t.Fatalf("pending %+v %v", p, ok)
	}
	set, _, _ := clienv.GroupsIn(s.dir)
	if !set[adoptGroup] {
		t.Fatal("the group is not owned")
	}
	saved, _ := workspaces.LoadIn(dir, w.ID)
	if len(saved.Groups) != 1 || saved.Groups[0] != adoptGroup {
		t.Fatalf("workspace groups %v", saved.Groups)
	}
	// A second event for the same group changes nothing.
	again := newServer(dir, s.phone, s.wa, delivery.NewLimiter(60, 10, 60))
	again.onJoinedGroup(groupEvent(s))
	if saved, _ := workspaces.LoadIn(dir, w.ID); len(saved.Groups) != 1 {
		t.Fatalf("workspace groups %v", saved.Groups)
	}
	// The phone made one group inside the community, so it is one create, however many events.
	if got, err := chatgroups.NewCreationStore(dir, s.phone).LoadCreates(); err != nil || len(got) != 1 || got[0].Group != adoptGroup {
		t.Fatalf("creates %+v %v, want the one phone group", got, err)
	}
}

// walkie's own create fires the same join event. Counted when MakeGroup returned it, the event
// adds nothing.
func TestWalkieCreateAndItsJoinEventCountOnce(t *testing.T) {
	s, _, dir, _ := adoptRig(t)
	id := makeGroup(t, s, "Work")
	j := groupEvent(s)
	j.ID = id
	s.onJoinedGroup(j)
	if got, err := chatgroups.NewCreationStore(dir, s.phone).LoadCreates(); err != nil || len(got) != 1 || got[0].Group != id {
		t.Fatalf("creates %+v %v, want only %s", got, err, id)
	}
}

// The phone talks to WhatsApp directly, so its create can never be refused. It still counts,
// and it can put the count over the budget.
func TestPhoneCreateCountsPastTheBudget(t *testing.T) {
	realBudget(t)
	s, _, dir, _ := adoptRig(t)
	for i := 0; i < chatgroups.CreatesPerHour; i++ {
		makeGroup(t, s, "Work")
	}
	s.onJoinedGroup(groupEvent(s))
	if _, ok := pendingOf(t, dir); !ok {
		t.Fatal("a phone group over the budget was not taken")
	}
	if got, err := chatgroups.NewCreationStore(dir, s.phone).LoadCreates(); err != nil || len(got) != chatgroups.CreatesPerHour+1 {
		t.Fatalf("counted %d creates, want %d: %v", len(got), chatgroups.CreatesPerHour+1, err)
	}
}

// A workspace being removed takes no new group. The refusal is logged with the workspace id,
// since the phone user has no reply channel for a group walkie did not take.
func TestPhoneGroupInARemovingWorkspaceIsRefused(t *testing.T) {
	s, _, dir, w := adoptRig(t)
	if _, err := workspaces.Update(dir, w.ID, func(cur *workspaces.Workspace) { cur.Removing = true }); err != nil {
		t.Fatal(err)
	}
	logged := captureStderr(t, func() { s.onJoinedGroup(groupEvent(s)) })
	if !strings.Contains(logged, "workspace "+w.ID+" is being removed") {
		t.Fatalf("no refusal logged: %q", logged)
	}
	if _, ok := pendingOf(t, dir); ok {
		t.Fatal("taken")
	}
	if set, _, _ := clienv.GroupsIn(s.dir); set[adoptGroup] {
		t.Fatal("the group is owned")
	}
	if saved, _ := workspaces.LoadIn(dir, w.ID); len(saved.Groups) != 0 {
		t.Fatalf("workspace groups %v", saved.Groups)
	}
}

// captureStderr runs f and returns what it wrote to os.Stderr.
func captureStderr(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = old }()
	f()
	w.Close()
	data, _ := io.ReadAll(r)
	return string(data)
}

// The user asked to see that walkie took a phone group, so its name changes before anything else
// happens in it. Only a group walkie took is renamed.
func TestATakenPhoneGroupShowsCreatingAtOnce(t *testing.T) {
	allPrograms := func() {
		before := platform.LookProgram
		platform.LookProgram = func(name string) (string, error) { return "/bin/" + name, nil }
		t.Cleanup(func() { platform.LookProgram = before })
	}
	launch := func(t *testing.T) (*server, *fakeWA, chatgroups.PendingGroup, *int) {
		t.Helper()
		s, wa, dir, w := adoptRig(t)
		allPrograms()
		p := chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID}
		if err := chatgroups.SavePendingGroup(dir, p); err != nil {
			t.Fatal(err)
		}
		atLaunch := -1
		s.adoptLaunch = func(chatgroups.PendingGroup, phonestart.GroupChoice) { atLaunch = wa.renameCalls }
		return s, wa, p, &atLaunch
	}

	t.Run("the rename comes before the launch", func(t *testing.T) {
		s, wa, p, atLaunch := launch(t)
		s.startPendingGroup(p, "codex tmux")
		if len(wa.renamed) != 1 || wa.renamed[0] != adoptGroup+" Creating…" {
			t.Fatalf("renames %q", wa.renamed)
		}
		if *atLaunch != 1 {
			t.Fatalf("the launch saw %d renames, want the Creating… one first", *atLaunch)
		}
	})

	t.Run("a failed rename still launches", func(t *testing.T) {
		s, wa, p, atLaunch := launch(t)
		wa.renameErr = true
		s.startPendingGroup(p, "codex tmux")
		if wa.renameCalls != 1 {
			t.Fatalf("%d renames", wa.renameCalls)
		}
		if *atLaunch != 1 {
			t.Fatal("a failed rename stopped the launch")
		}
	})

	t.Run("a group walkie did not take is never renamed", func(t *testing.T) {
		s, wa, _, _ := adoptRig(t)
		j := groupEvent(s)
		j.Type = "old"
		s.onJoinedGroup(j)
		if wa.renameCalls != 0 {
			t.Fatalf("%d renames", wa.renameCalls)
		}
	})
}

func TestSenderMatchesByLIDToo(t *testing.T) {
	s, wa, dir, _ := adoptRig(t)
	wa.lid = "999@lid"
	j := groupEvent(s)
	j.Senders = []string{"999@lid"}
	s.onJoinedGroup(j)
	if _, ok := pendingOf(t, dir); !ok {
		t.Fatal("the account's own LID was refused")
	}
}

// None of these groups is taken. The ones the account itself made on the phone still spent a
// create, so they count, even outside any community; the rest count nothing.
func TestGroupsThatAreNotTheUsersNewGroupAreIgnored(t *testing.T) {
	for name, row := range map[string]struct {
		change func(*chatgroups.PhoneGroup)
		counts int
	}{
		"not new":        {func(j *chatgroups.PhoneGroup) { j.Type = "" }, 0},
		"another sender": {func(j *chatgroups.PhoneGroup) { j.Senders = []string{"5@lid", "628111@s.whatsapp.net"} }, 0},
		"no sender":      {func(j *chatgroups.PhoneGroup) { j.Senders = nil }, 0},
		"no parent":      {func(j *chatgroups.PhoneGroup) { j.Parent = "" }, 1},
		"unknown parent": {func(j *chatgroups.PhoneGroup) { j.Parent = "120363000000000099@g.us" }, 1},
		// The default subgroup comes with a community, which is one create already.
		"default subgroup": {func(j *chatgroups.PhoneGroup) { j.Default = true }, 0},
		"a bad id":         {func(j *chatgroups.PhoneGroup) { j.ID = "../x@g.us" }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, dir, w := adoptRig(t)
			j := groupEvent(s)
			row.change(&j)
			s.onJoinedGroup(j)
			if got, err := chatgroups.NewCreationStore(dir, s.phone).LoadCreates(); err != nil || len(got) != row.counts {
				t.Fatalf("counted %d creates, want %d: %v", len(got), row.counts, err)
			}
			if _, ok := pendingOf(t, dir); ok {
				t.Fatal("taken")
			}
			if entries, _ := os.ReadDir(filepath.Join(dir, "pending-groups")); len(entries) != 0 {
				t.Fatalf("pending %v", entries)
			}
			if saved, _ := workspaces.LoadIn(dir, w.ID); len(saved.Groups) != 0 {
				t.Fatalf("groups %v", saved.Groups)
			}
		})
	}
}

func TestAGroupWalkieOwnsOrIsMakingIsIgnored(t *testing.T) {
	t.Run("already owned", func(t *testing.T) {
		s, _, dir, _ := adoptRig(t)
		if err := clienv.SaveGroups(s.dir, map[string]bool{adoptGroup: true}, ""); err != nil {
			t.Fatal(err)
		}
		s.onJoinedGroup(groupEvent(s))
		if _, ok := pendingOf(t, dir); ok {
			t.Fatal("taken")
		}
	})
	t.Run("a create in flight", func(t *testing.T) {
		s, _, dir, _ := adoptRig(t)
		guard := chatgroups.NewCreationStore(dir, s.phone)
		if _, err := guard.Begin("group", "Session 1"); err != nil {
			t.Fatal(err)
		}
		s.onJoinedGroup(groupEvent(s))
		if _, ok := pendingOf(t, dir); ok {
			t.Fatal("walkie's own create was taken")
		}
	})
}

func TestSimpleLayoutHasNoCommunityToMatch(t *testing.T) {
	s, _, dir := newTestServer(t)
	if err := clienv.SaveGroups(s.dir, map[string]bool{}, adoptCommunity); err != nil {
		t.Fatal(err)
	}
	s.onJoinedGroup(chatgroups.PhoneGroup{ID: adoptGroup, Type: "new", Senders: []string{"62800000001@s.whatsapp.net"}, Parent: adoptCommunity})
	time.Sleep(time.Millisecond)
	if _, ok := pendingOf(t, dir); ok {
		t.Fatal("taken with no workspace")
	}
}

// launchRig has a tmux workspace with a fake terminal and a pending group claimed for launch.
func launchRig(t *testing.T) (*server, *fakeWA, string, *launchRecorder, chatgroups.PendingGroup) {
	t.Helper()
	s, wa, dir, w := adoptRig(t)
	s.adoptLaunch = func(chatgroups.PendingGroup, phonestart.GroupChoice) {}
	rec := &launchRecorder{}
	old := terminals.Factories["tmux"]
	terminals.Factories["tmux"] = func(terminals.TermRun) terminals.Backend { return rec }
	t.Cleanup(func() { terminals.Factories["tmux"] = old })
	if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID}); err != nil {
		t.Fatal(err)
	}
	if err := clienv.SaveGroups(s.dir, map[string]bool{adoptGroup: true}, ""); err != nil {
		t.Fatal(err)
	}
	p, ok := s.claimPendingGroup(adoptGroup, harnesskit.LaunchTuning{})
	if !ok {
		t.Fatal("no claim")
	}
	return s, wa, dir, rec, p
}

func TestPendingLaunchCarriesTheGroupAndItsToken(t *testing.T) {
	s, wa, dir, rec, p := launchRig(t)
	s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "Codex", Terminal: "tmux"})
	if len(rec.launched) != 1 {
		t.Fatalf("launched %+v, sent %q", rec.launched, wa.sent)
	}
	env := rec.launched[0].Env
	if env["WALKIE_GROUP"] != adoptGroup || env["WALKIE_LAUNCH"] != p.Launch || env["WALKIE_ROLE"] != "worker" {
		t.Fatalf("env %v", env)
	}
	saved, _ := workspaces.LoadIn(dir, p.Workspace)
	if len(saved.Workers) != 1 || saved.Workers[0].Launch != p.Launch {
		t.Fatalf("workers %+v", saved.Workers)
	}
}

func TestFailedLaunchRepliesAndCanBeTriedAgain(t *testing.T) {
	s, wa, dir, rec, p := launchRig(t)
	rec.failAfter = 1
	s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "Codex", Terminal: "tmux"})
	if len(wa.sent) != 1 {
		t.Fatalf("sent %q", wa.sent)
	}
	back, err := chatgroups.LoadPendingGroup(dir, adoptGroup)
	if err != nil || back.Launch != "" {
		t.Fatalf("pending %+v %v", back, err)
	}
}

func TestUncertainLaunchNeverLaunchesAgain(t *testing.T) {
	s, wa, dir, rec, p := launchRig(t)
	rec.uncertain = true
	s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "Codex", Terminal: "tmux"})
	base := len(wa.sent)
	if base != 1 {
		t.Fatalf("sent %q", wa.sent)
	}
	s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: "ok"})
	if len(wa.sent) != base+1 || len(rec.launched) > 1 {
		t.Fatalf("launched %d sent %q", len(rec.launched), wa.sent)
	}
	if ids := queuedIDs(t, dir); len(ids) != 0 {
		t.Fatalf("queued %q", ids)
	}
}

func TestLaunchRefusesAMissingFolderAndAFullList(t *testing.T) {
	t.Run("missing folder", func(t *testing.T) {
		s, wa, dir, rec, p := launchRig(t)
		workspaces.Update(dir, p.Workspace, func(cur *workspaces.Workspace) { cur.Root = filepath.Join(cur.Root, "gone") })
		s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "Codex", Terminal: "tmux"})
		if len(rec.launched) != 0 || len(wa.sent) != 1 {
			t.Fatalf("launched %d sent %q", len(rec.launched), wa.sent)
		}
	})
	t.Run("full list", func(t *testing.T) {
		s, wa, dir, rec, p := launchRig(t)
		for n := 1; n <= statedir.MaxSession; n++ {
			os.MkdirAll(filepath.Join(dir, "sessions", strconv.Itoa(n)), 0o700)
		}
		s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "Codex", Terminal: "tmux"})
		if len(rec.launched) != 0 || len(wa.sent) != 1 {
			t.Fatalf("launched %d sent %q", len(rec.launched), wa.sent)
		}
	})
}

// bindStart runs a worker start the way a pending launch does.
func bindStart(t *testing.T, dir string, w workspaces.Workspace, group, token string) (int, string, string) {
	t.Helper()
	clearHarnessEnv(t)
	t.Chdir(w.Root)
	t.Setenv("WALKIE_WORKSPACE", w.ID)
	t.Setenv("WALKIE_ROLE", "worker")
	t.Setenv("WALKIE_LAUNCH", token)
	t.Setenv("WALKIE_GROUP", group)
	return runTestCLI(t, dir, "start", "--harness", "Codex", "--harness-id", "codex-1")
}

func TestAStartBindsOnlyWithTheRightToken(t *testing.T) {
	for _, tc := range []struct {
		name, token string
		bound       bool
	}{{"right token", "tok", true}, {"wrong token", "bad", false}, {"no token", "", false}} {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir, w := adoptRig(t)
			serveTest(t, s, dir)
			s.adoptLaunch = func(chatgroups.PendingGroup, phonestart.GroupChoice) {}
			if err := clienv.SaveGroups(s.dir, map[string]bool{adoptGroup: true}, ""); err != nil {
				t.Fatal(err)
			}
			if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID, Launch: "tok"}); err != nil {
				t.Fatal(err)
			}
			wa.facts = map[string]wsops.GroupFacts{}
			code, out, errOut := bindStart(t, dir, w, adoptGroup, tc.token)
			got := ""
			if code == 0 {
				got = strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
			}
			if tc.bound && (got != adoptGroup || wa.makeCount != 0) {
				t.Fatalf("exit %d %q %q: group %q made %d", code, out, errOut, got, wa.makeCount)
			}
			if !tc.bound && got == adoptGroup {
				t.Fatalf("group taken over: %q", got)
			}
		})
	}
}

func TestInvalidPhoneClaimCreatesNoGroup(t *testing.T) {
	for _, name := range []string{"missing record", "unreadable record", "dead", "wrong workspace", "wrong token", "missing token"} {
		t.Run(name, func(t *testing.T) {
			s, wa, dir, w := adoptRig(t)
			w.Workers = []workspaces.WorkerEntry{{Launch: "caller", Harness: "Codex", Stage: "started"}}
			if err := workspaces.SaveIn(dir, w); err != nil {
				t.Fatal(err)
			}
			serveTest(t, s, dir)
			p := chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID, Launch: "caller"}
			token := "caller"
			switch name {
			case "dead":
				p.Dead = true
			case "wrong workspace":
				p.Workspace = "ws_1111111111111111"
			case "wrong token":
				p.Launch = "another"
			case "missing token":
				token = ""
			}
			if name != "missing record" {
				if err := chatgroups.SavePendingGroup(dir, p); err != nil {
					t.Fatal(err)
				}
			}
			if name == "unreadable record" {
				path, err := chatgroups.PendingGroupPath(dir, adoptGroup)
				if err != nil {
					t.Fatal(err)
				}
				if err := statedir.WriteFile(path, "{broken"); err != nil {
					t.Fatal(err)
				}
			}
			code, out, errOut := bindStart(t, dir, w, adoptGroup, token)
			if code != 1 || !strings.Contains(errOut, "phone-group claim") || wa.makeCount != 0 {
				t.Fatalf("exit %d out %q error %q groups made %d", code, out, errOut, wa.makeCount)
			}
			if _, err := os.Stat(statedir.SessionDir(dir, 1)); !os.IsNotExist(err) {
				t.Fatalf("failed start kept a session: %v", err)
			}
		})
	}
}

func TestPhoneClaimInvalidatedDuringStartCreatesNoGroup(t *testing.T) {
	d := &plainDaemon{}
	dir := servePlain(t, d)
	w := workspaces.Workspace{ID: "ws_ab12cd34ef56ab78", Root: t.TempDir(), Name: "proj", Kind: "dir", Dispatcher: "Codex", Backend: "tmux",
		Community: adoptCommunity, Announcement: "120363000000000092@g.us", Stage: wsops.StageAnnouncement,
		Workers: []workspaces.WorkerEntry{{Launch: "caller", Harness: "Codex", Stage: "started"}}}
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID, Launch: "caller"}); err != nil {
		t.Fatal(err)
	}
	made := 0
	d.answer = func(r wire.Request) daemonapi.Response {
		if r.Cmd == "status" {
			// Invalidate the claim after the early check, before the group decision.
			if _, err := os.Stat(statedir.SessionDir(dir, 1)); err == nil {
				if err := chatgroups.DropPendingGroup(dir, adoptGroup); err != nil {
					t.Error(err)
				}
			}
			return daemonapi.Response{OK: true, Status: "linked", Parts: map[string]string{"group_create": "1"}}
		}
		if r.Cmd == "workspacegroup" {
			made++
			return daemonapi.Response{OK: true, ID: "120363000000000099@g.us"}
		}
		return daemonapi.Response{OK: true, ID: "sent"}
	}
	code, out, errOut := bindStart(t, dir, w, adoptGroup, "caller")
	if code != 1 || made != 0 || !strings.Contains(errOut, "phone-group claim") {
		t.Fatalf("invalidated claim created replacement: exit %d out %q error %q made %d", code, out, errOut, made)
	}
	if _, err := os.Stat(statedir.SessionDir(dir, 1)); !os.IsNotExist(err) {
		t.Fatalf("failed start kept a session: %v", err)
	}
}

func TestStartInsideRexNotesTheServer(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REX_SERVER", "unix:///x")
	old := platform.LookProgram
	platform.LookProgram = func(string) (string, error) { return "/opt/rex", nil }
	t.Cleanup(func() { platform.LookProgram = old })
	chatgroups.NoteRexIfInside(&clienv.Env{Dir: dir})
	if server, err := terminals.LoadRexServer(dir); err != nil || server.Socket != "unix:///x" {
		t.Fatalf("server %+v %v", server, err)
	}
}

func adoptRequest(token string) wire.Request {
	return wire.Request{Cmd: "adoptgroup", To: adoptGroup, Name: "Session 4", Parts: map[string]string{"launch": token}}
}

func TestAdoptRenamesOnce(t *testing.T) {
	s, wa, dir, _, p := launchRig(t)
	if r := s.handle(adoptRequest(p.Launch)); !r.OK {
		t.Fatalf("adopt %+v", r)
	}
	if len(wa.renamed) != 1 || wa.renamed[0] != adoptGroup+" Session 4" {
		t.Fatalf("renamed %q", wa.renamed)
	}
	if _, err := chatgroups.LoadPendingGroup(dir, adoptGroup); !os.IsNotExist(err) {
		t.Fatalf("pending stayed: %v", err)
	}
	if r := s.handle(adoptRequest(p.Launch)); r.OK || len(wa.renamed) != 1 {
		t.Fatalf("replay %+v renamed %q", r, wa.renamed)
	}
}

// A named session gives a phone group its word, so the daemon must take a word from the list.
func TestAdoptTakesASessionWord(t *testing.T) {
	s, wa, _, _, p := launchRig(t)
	r := adoptRequest(p.Launch)
	r.Name = "lyra"
	if got := s.handle(r); !got.OK {
		t.Fatalf("adopt %+v", got)
	}
	if len(wa.renamed) != 1 || wa.renamed[0] != adoptGroup+" lyra" {
		t.Fatalf("renamed %q", wa.renamed)
	}
}

// A new group name is the number and the word, like #9 lyra, so the daemon takes that form.
// A CLI from before still sends the word and the number, so that form passes too.
func TestAdoptTakesANumberAndWord(t *testing.T) {
	for _, name := range []string{"#9 lyra", "#99 lyra", "#1 lyra", "lyra • 9"} {
		t.Run(name, func(t *testing.T) {
			s, wa, _, _, p := launchRig(t)
			r := adoptRequest(p.Launch)
			r.Name = name
			if got := s.handle(r); !got.OK {
				t.Fatalf("adopt %+v", got)
			}
			if len(wa.renamed) != 1 || wa.renamed[0] != adoptGroup+" "+name {
				t.Fatalf("renamed %q", wa.renamed)
			}
		})
	}
}

func TestAdoptRefusals(t *testing.T) {
	t.Run("a plain owned group", func(t *testing.T) {
		s, wa, _ := newTestServer(t)
		group := ownGroup(t, s)
		r := s.handle(wire.Request{Cmd: "adoptgroup", To: group, Name: "Session 4", Parts: map[string]string{"launch": "x"}})
		if r.OK || wa.renameCalls != 0 {
			t.Fatalf("adopt %+v renames %d", r, wa.renameCalls)
		}
	})
	t.Run("a wrong token", func(t *testing.T) {
		s, wa, _, _, _ := launchRig(t)
		if r := s.handle(adoptRequest("bad")); r.OK || wa.renameCalls != 0 {
			t.Fatalf("adopt %+v renames %d", r, wa.renameCalls)
		}
	})
	// Only a listed word with a one or two digit number passes, so the request still renames
	// nothing else.
	for _, name := range []string{"anything", "anything • 9", "lyra • 123", "lyra • ", "lyra • 9 x", "lyra 9", " lyra • 9", "lyra • ９",
		"#100 lyra", "#9 anything", "#9", "#9 ", "# 9 lyra", "#9 lyra • x", "#9  lyra", " #9 lyra", "#9 lyra ", "9 lyra", "#９ lyra", ""} {
		t.Run("the name "+name, func(t *testing.T) {
			s, wa, _, _, p := launchRig(t)
			r := adoptRequest(p.Launch)
			r.Name = name
			if got := s.handle(r); got.OK || wa.renameCalls != 0 {
				t.Fatalf("adopt %+v renames %d", got, wa.renameCalls)
			}
		})
	}
}

func TestAFailedRenameStopsNothing(t *testing.T) {
	s, wa, dir, _, p := launchRig(t)
	wa.renameErr = true
	if r := s.handle(adoptRequest(p.Launch)); r.OK {
		t.Fatalf("adopt %+v", r)
	}
	if _, err := chatgroups.LoadPendingGroup(dir, adoptGroup); !os.IsNotExist(err) {
		t.Fatalf("a failed rename kept the group pending: %v", err)
	}
}

func TestBoundStartAdoptsTheGroup(t *testing.T) {
	s, wa, dir, w := adoptRig(t)
	serveTest(t, s, dir)
	s.adoptLaunch = func(chatgroups.PendingGroup, phonestart.GroupChoice) {}
	if err := clienv.SaveGroups(s.dir, map[string]bool{adoptGroup: true}, ""); err != nil {
		t.Fatal(err)
	}
	if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID, Launch: "tok"}); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := bindStart(t, dir, w, adoptGroup, "tok"); code != 0 {
		t.Fatalf("exit %d %q %q", code, out, errOut)
	}
	// The start gave session 1 its word, and the phone group takes the number and that word.
	name := strings.TrimSpace(readSessionFile(t, dir, 1, "name"))
	if name == "" || len(wa.renamed) != 1 || wa.renamed[0] != adoptGroup+" #1 "+name {
		t.Fatalf("renamed %q, want the name %q", wa.renamed, name)
	}
	if strings.TrimSpace(readSessionFile(t, dir, 1, "status-id")) == "" {
		t.Fatal("no pin")
	}
	if code, out, errOut := bindStart(t, dir, w, adoptGroup, "tok"); code != 0 || strings.TrimSpace(out) != "1" || wa.makeCount != 0 || len(wa.renamed) != 1 {
		t.Fatalf("repeated start: exit %d out %q error %q groups made %d renamed %q", code, out, errOut, wa.makeCount, wa.renamed)
	}
}

func TestTextWhileTheAgentStartsGetsAReply(t *testing.T) {
	s, wa, dir, _, _ := launchRig(t)
	s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: "fix the login bug"})
	if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "starting") {
		t.Fatalf("sent %q", wa.sent)
	}
	if ids := queuedIDs(t, dir); len(ids) != 0 {
		t.Fatalf("queued %q", ids)
	}
}

func TestAClaimThatNeverBindsCanBeAnsweredAgain(t *testing.T) {
	s, wa, dir, _, p := launchRig(t)
	var launched []phonestart.GroupChoice
	s.adoptLaunch = func(_ chatgroups.PendingGroup, c phonestart.GroupChoice) { launched = append(launched, c) }
	if err := terminals.SaveRexServer(dir, terminals.RexServer{Socket: "unix:///x", Program: "/opt/rex"}); err != nil {
		t.Fatal(err)
	}
	p.ClaimedAt = time.Now().Add(-chatgroups.PendingGrace - time.Minute)
	if err := chatgroups.SavePendingGroup(dir, p); err != nil {
		t.Fatal(err)
	}
	s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: "hello"})
	if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "did not show up") {
		t.Fatalf("sent %q", wa.sent)
	}
	s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A2", Text: "codex rex"})
	if len(launched) != 1 {
		t.Fatalf("launched %v sent %q", launched, wa.sent)
	}
	again, err := chatgroups.LoadPendingGroup(dir, adoptGroup)
	if err != nil || again.Launch == p.Launch || again.Launch == "" {
		t.Fatalf("the old token still works: %+v %v", again, err)
	}
}

func TestAnEndedLaunchNeverBringsARecordBack(t *testing.T) {
	for name, set := range map[string]func(*launchRecorder){
		"uncertain": func(r *launchRecorder) { r.uncertain = true },
		"failed":    func(r *launchRecorder) { r.failAfter = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			s, wa, dir, rec, p := launchRig(t)
			set(rec)
			rec.onLaunch = func(terminals.LaunchSpec) {
				if r := s.handle(adoptRequest(p.Launch)); !r.OK {
					t.Errorf("adopt %+v", r)
				}
			}
			s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "Codex", Terminal: "tmux"})
			if _, err := chatgroups.LoadPendingGroup(dir, adoptGroup); !os.IsNotExist(err) {
				t.Fatalf("the record came back: %v", err)
			}
			if len(wa.sent) != 0 {
				t.Fatalf("sent %q", wa.sent)
			}
		})
	}
}

func TestLaterDescriptionOnAClaimedGroupDoesNothing(t *testing.T) {
	s, _, _, _, _ := launchRig(t)
	called := false
	s.adoptLaunch = func(chatgroups.PendingGroup, phonestart.GroupChoice) { called = true }
	s.onGroupTopic(adoptGroup, "codex tmux", []string{"62800000001@s.whatsapp.net"})
	if called {
		t.Fatal("a claimed group launched again")
	}
}

// A phone group's OpenCode launch carries its group into the launch text, and a failed command is
// told to the group instead of failing the launch.
func TestAPhoneGroupOpencodeLaunchCarriesTheGroupAndNotesAFailure(t *testing.T) {
	s, wa, _, rec, p := launchRig(t)
	fake := &fakeOpencode{create: `{"data":{"id":"ses_group1"}}`, commandErr: errors.New("command not found")}
	before := launcher.OpencodeAPI
	launcher.OpencodeAPI = fake.run
	t.Cleanup(func() { launcher.OpencodeAPI = before })
	s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "OpenCode", Terminal: "tmux"})
	if len(rec.launched) != 1 || !slices.Equal(rec.launched[0].Argv, []string{"opencode", "--yolo", "--session", "ses_group1"}) {
		t.Fatalf("launched %+v, sent %q", rec.launched, wa.sentLines())
	}
	calls := waitForCalls(t, fake, 2)
	var body struct{ Name, Text string }
	if err := json.Unmarshal([]byte(calls[1][3]), &body); err != nil {
		t.Fatal(err)
	}
	var text map[string]string
	if err := json.Unmarshal([]byte(body.Text), &text); err != nil {
		t.Fatal(err)
	}
	if text["WALKIE_GROUP"] != adoptGroup || text["WALKIE_ROLE"] != "worker" {
		t.Fatalf("launch text %v", text)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		var notes []string
		for _, line := range wa.sentLines() {
			if strings.Contains(line, "opencode service restart") {
				notes = append(notes, line)
			}
		}
		if len(notes) > 0 {
			note := notes[0]
			// The reason itself has to survive, or the group cannot tell why nothing started.
			if len(notes) != 1 || !strings.Contains(note, "command not found") {
				t.Fatalf("the notes: %q", notes)
			}
			// A typed /walkie carries no launch, so it would make a stray group. Only a fresh
			// launch can bind this one, and a timeout may still have started walkie.
			if strings.Contains(note, "/walkie") || !strings.Contains(note, "may not") ||
				!strings.Contains(note, "close that tab") || !strings.Contains(note, "wait 3 minutes") || !strings.Contains(note, "reply here") {
				t.Fatalf("the note gives a recovery that does not bind: %q", note)
			}
			got, err := chatgroups.LoadPendingGroup(s.dir, adoptGroup)
			if err != nil || got.Launch == "" {
				t.Fatalf("the claim did not survive: %+v, %v", got, err)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the group heard no note: %q", wa.sentLines())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// sentLines reads what the fake sent, under its lock, since a background goroutine may be adding.
func (f *fakeWA) sentLines() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent...)
}

func TestAFailedWorkspaceRecordUndoesTheTake(t *testing.T) {
	s, _, dir, w := adoptRig(t)
	path := filepath.Join(dir, workspaces.DirName, w.ID+".json.lock")
	os.Remove(path)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	s.onJoinedGroup(groupEvent(s))
	if _, ok := pendingOf(t, dir); ok {
		t.Fatal("the group stayed pending")
	}
	if set, _, _ := clienv.GroupsIn(s.dir); set[adoptGroup] {
		t.Fatal("the group stayed owned")
	}
}

func TestAMessageInABoundGroupReachesTheSession(t *testing.T) {
	s, _, dir, w := adoptRig(t)
	serveTest(t, s, dir)
	s.adoptLaunch = func(chatgroups.PendingGroup, phonestart.GroupChoice) {}
	if err := clienv.SaveGroups(s.dir, map[string]bool{adoptGroup: true}, ""); err != nil {
		t.Fatal(err)
	}
	workspaces.Update(dir, w.ID, func(cur *workspaces.Workspace) { cur.Groups = []string{adoptGroup} })
	if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID, Launch: "tok"}); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := bindStart(t, dir, w, adoptGroup, "tok"); code != 0 {
		t.Fatalf("exit %d %q %q", code, out, errOut)
	}
	s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "O1", Text: "fix the login bug"})
	if ids := queuedIDs(t, dir); len(ids) != 1 || ids[0] != "O1" {
		t.Fatalf("queued %q", ids)
	}
}

// The push title comes from the session number and its project, so nothing reads group-name
// any more. No way of making a session group may write it.
func TestNoSessionGroupWritesAGroupName(t *testing.T) {
	noGroupName := func(t *testing.T, dir string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(dir, "sessions", "1", "group-name")); !os.IsNotExist(err) {
			t.Fatalf("group-name was written (stat error %v)", err)
		}
	}
	t.Run("a new group", func(t *testing.T) {
		_, _, dir, _ := sendTestSession(t)
		noGroupName(t, dir)
	})
	for _, renameFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("an adopted group, rename fails %v", renameFails), func(t *testing.T) {
			s, wa, dir, w := adoptRig(t)
			serveTest(t, s, dir)
			wa.renameErr = renameFails
			clienv.SaveGroups(s.dir, map[string]bool{adoptGroup: true}, "")
			chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID, Launch: "tok"})
			code, out, errOut := bindStart(t, dir, w, adoptGroup, "tok")
			if code != 0 {
				t.Fatalf("exit %d %q %q", code, out, errOut)
			}
			// A refused rename still tells the user why the group kept its old name.
			if warned := strings.Contains(errOut, "group name:"); warned != renameFails {
				t.Fatalf("warned %v, want %v (%q)", warned, renameFails, errOut)
			}
			noGroupName(t, dir)
		})
	}
}

func expireClaim(t *testing.T, dir string, p chatgroups.PendingGroup) chatgroups.PendingGroup {
	t.Helper()
	p.ClaimedAt = time.Now().Add(-chatgroups.PendingGrace - time.Minute)
	if err := chatgroups.SavePendingGroup(dir, p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestALiveTerminalKeepsItsClaim(t *testing.T) {
	s, wa, dir, _, p := launchRig(t)
	s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "Codex", Terminal: "tmux"})
	p = expireClaim(t, dir, p)
	s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: "hello"})
	back, err := chatgroups.LoadPendingGroup(dir, adoptGroup)
	if err != nil || back.Launch != p.Launch {
		t.Fatalf("a live launch lost its token: %+v %v", back, err)
	}
	if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "terminal") {
		t.Fatalf("sent %q", wa.sent)
	}
}

func TestAGoneTerminalFreesTheClaim(t *testing.T) {
	s, wa, dir, rec, p := launchRig(t)
	s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "Codex", Terminal: "tmux"})
	rec.notReady = true
	expireClaim(t, dir, p)
	s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: "hello"})
	back, err := chatgroups.LoadPendingGroup(dir, adoptGroup)
	if err != nil || back.Launch != "" {
		t.Fatalf("pending %+v %v", back, err)
	}
	if saved, _ := workspaces.LoadIn(dir, p.Workspace); len(saved.Workers) != 0 {
		t.Fatalf("the gone worker stayed: %+v", saved.Workers)
	}
	if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "did not show up") {
		t.Fatalf("sent %q", wa.sent)
	}
}

func TestALaunchWaitsForTheLockAndChecksItsClaim(t *testing.T) {
	s, _, dir, rec, p := launchRig(t)
	unlock, err := wsops.LockWorkspaceLaunch(context.Background(), dir, p.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "Codex", Terminal: "tmux"}); close(done) }()
	if !s.updateClaim(p, func(cur *chatgroups.PendingGroup) { cur.Launch = "" }) {
		t.Fatal("no claim to end")
	}
	select {
	case <-done:
		t.Fatal("the launch did not wait for the lock")
	case <-time.After(50 * time.Millisecond):
	}
	unlock()
	<-done
	if len(rec.launched) != 0 {
		t.Fatalf("a launch with no claim started: %+v", rec.launched)
	}
}

func TestBackgroundLeavesTheCallerFree(t *testing.T) {
	s, _, _ := newTestServer(t)
	release, finished := make(chan struct{}), make(chan struct{})
	// With the work on the caller this would hang, since release closes after the call.
	s.background(func() { <-release; close(finished) })
	close(release)
	<-finished
}

func TestUnreadableWorkspaceGetsAReply(t *testing.T) {
	s, wa, dir, w := adoptRig(t)
	s.onJoinedGroup(groupEvent(s))
	base := len(wa.sent)
	path, _ := workspaces.PathIn(dir, w.ID)
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: "hello"})
	if len(wa.sent) != base+1 {
		t.Fatalf("sent %q", wa.sent)
	}
}

func TestDaemonLaunchCarriesTheLoginPath(t *testing.T) {
	for _, tc := range []struct{ name, saved, want string }{
		{"recorded", "/home/u/.local/bin:/usr/bin", "/home/u/.local/bin:/usr/bin"},
		{"not recorded", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, dir, rec, p := launchRig(t)
			if tc.saved != "" {
				if err := chatgroups.SaveLoginPath(dir, tc.saved); err != nil {
					t.Fatal(err)
				}
			}
			s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "Codex", Terminal: "tmux"})
			if len(rec.launched) != 1 {
				t.Fatalf("launched %+v", rec.launched)
			}
			if got, ok := rec.launched[0].Env["PATH"]; got != tc.want || ok != (tc.want != "") {
				t.Fatalf("PATH %q %v", got, ok)
			}
		})
	}
}

func TestWorkerLaunchCarriesTheLoginPath(t *testing.T) {
	_, _, dir, rec, p := launchRig(t)
	if err := chatgroups.SaveLoginPath(dir, "/home/u/.local/bin:/usr/bin"); err != nil {
		t.Fatal(err)
	}
	w, err := workspaces.LoadIn(dir, p.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	place := workspaces.TerminalPlace{Workspace: w.ID, Root: w.Root, Backend: "tmux", Container: "walkie-1"}
	if _, _, err := wsops.LaunchWorker(context.Background(), dir, w, rec, place, harnesskit.LaunchConfig{Commands: map[string][]string{"Codex": {"codex"}}}, "Codex"); err != nil {
		t.Fatal(err)
	}
	if got := rec.launched[0].Env["PATH"]; got != "/home/u/.local/bin:/usr/bin" {
		t.Fatalf("PATH %q", got)
	}
}

func TestOnlyTheUsersOwnStartRecordsThePath(t *testing.T) {
	stub := func(t *testing.T, err error) {
		old := platform.LookProgram
		platform.LookProgram = func(string) (string, error) { return "/bin/walkie", err }
		t.Cleanup(func() { platform.LookProgram = old })
	}
	t.Run("a launched agent", func(t *testing.T) {
		dir := t.TempDir()
		stub(t, nil)
		t.Setenv("WALKIE_ROLE", "worker")
		chatgroups.NoteLoginPath(&clienv.Env{Dir: dir})
		if got := launcher.LoadLoginPath(dir); got != "" {
			t.Fatalf("path %q", got)
		}
	})
	t.Run("a launched dispatcher", func(t *testing.T) {
		dir := t.TempDir()
		stub(t, nil)
		t.Setenv("WALKIE_LAUNCH", "")
		t.Setenv("WALKIE_ROLE", "dispatcher")
		chatgroups.NoteLoginPath(&clienv.Env{Dir: dir})
		if got := launcher.LoadLoginPath(dir); got != "" {
			t.Fatalf("path %q", got)
		}
	})
	t.Run("a PATH with no walkie on it", func(t *testing.T) {
		dir := t.TempDir()
		stub(t, errors.New("not found"))
		t.Setenv("WALKIE_ROLE", "")
		chatgroups.NoteLoginPath(&clienv.Env{Dir: dir})
		if got := launcher.LoadLoginPath(dir); got != "" {
			t.Fatalf("path %q", got)
		}
	})
}

func TestWalkieStartRecordsThePathInANewStateFolder(t *testing.T) {
	s, _, dir, _ := adoptRig(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	t.Setenv("WALKIE_ROLE", "")
	old := platform.LookProgram
	platform.LookProgram = func(string) (string, error) { return "/bin/walkie", nil }
	t.Cleanup(func() { platform.LookProgram = old })
	startSession(t, dir, "work")
	if got := launcher.LoadLoginPath(dir); got != strings.TrimSpace(os.Getenv("PATH")) {
		t.Fatalf("path %q", got)
	}
}

func TestSaveLoginPathMakesTheFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new")
	if err := chatgroups.SaveLoginPath(dir, "/usr/bin"); err != nil {
		t.Fatal(err)
	}
}

func TestLoginPathRefusesWhatCannotBeOneValue(t *testing.T) {
	dir := t.TempDir()
	for _, bad := range []string{"", "  ", "/bin\n/usr/bin"} {
		if err := chatgroups.SaveLoginPath(dir, bad); err != nil {
			t.Fatal(err)
		}
		if got := launcher.LoadLoginPath(dir); got != "" {
			t.Fatalf("%q was kept as %q", bad, got)
		}
	}
}

func TestStartNotesTheLoginPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", "/home/u/.local/bin:/usr/bin")
	t.Setenv("WALKIE_ROLE", "")
	old := platform.LookProgram
	platform.LookProgram = func(string) (string, error) { return "/bin/walkie", nil }
	t.Cleanup(func() { platform.LookProgram = old })
	chatgroups.NoteLoginPath(&clienv.Env{Dir: dir})
	if got := launcher.LoadLoginPath(dir); got != "/home/u/.local/bin:/usr/bin" {
		t.Fatalf("path %q", got)
	}
}

// A failed create starts no tab and frees the claim, so the group can answer again at once.
func TestAFailedCreateFreesThePhoneGroup(t *testing.T) {
	s, wa, _, rec, p := launchRig(t)
	fake := &fakeOpencode{createErr: errors.New("service is down")}
	before := launcher.OpencodeAPI
	launcher.OpencodeAPI = fake.run
	t.Cleanup(func() { launcher.OpencodeAPI = before })
	s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "OpenCode", Terminal: "tmux"})
	if len(rec.launched) != 0 {
		t.Fatalf("started %+v", rec.launched)
	}
	got, err := chatgroups.LoadPendingGroup(s.dir, adoptGroup)
	if err != nil || got.Launch != "" {
		t.Fatalf("the claim stayed: %+v, %v; sent %q", got, err, wa.sentLines())
	}
}

// deadlineWA keeps the time a rename had left.
type deadlineWA struct {
	*fakeWA
	left time.Duration
}

func (d *deadlineWA) Rename(ctx context.Context, jid, name string) error {
	if deadline, ok := ctx.Deadline(); ok {
		d.left = time.Until(deadline)
	}
	return d.fakeWA.Rename(ctx, jid, name)
}

func TestARenameHasItsDeadline(t *testing.T) {
	s, wa, _, _ := adoptRig(t)
	d := &deadlineWA{fakeWA: wa}
	s.wa = d
	chatgroups.RenameGroup(s.wa, adoptGroup, chatgroups.CreatingName)
	if d.left < time.Second || d.left > chatgroups.RenameTimeout {
		t.Fatalf("%s left of %s", d.left, chatgroups.RenameTimeout)
	}
}

// A terminal that shows a shell may be a closed agent or one still starting, and tmux and herdr
// answer the same for both. So a reply inside the grace frees nothing, or a second agent can start.
func TestAStartingTabKeepsItsClaimInsideTheGrace(t *testing.T) {
	s, wa, dir, rec, p := launchRig(t)
	s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "Codex", Terminal: "tmux"})
	rec.notReady = true
	s.onMessage(wire.InMsg{Chat: adoptGroup, ID: "A1", Text: "hello"})
	back, err := chatgroups.LoadPendingGroup(dir, adoptGroup)
	if err != nil || back.Launch != p.Launch {
		t.Fatalf("pending %+v %v; sent %q", back, err, wa.sent)
	}
	if saved, _ := workspaces.LoadIn(dir, p.Workspace); len(saved.Workers) != 1 {
		t.Fatalf("the worker was dropped: %+v", saved.Workers)
	}
	if len(wa.sent) != 1 || !strings.Contains(wa.sent[0], "still starting") {
		t.Fatalf("sent %q", wa.sent)
	}
}

// A send can fail after the agent already bound. Closing that working tab would be wrong.
func TestABoundGroupHearsNoFailedCommandNote(t *testing.T) {
	s, wa, dir, _, p := launchRig(t)
	fake := &fakeOpencode{create: `{"data":{"id":"ses_group1"}}`, commandErr: errors.New("timed out"), release: make(chan struct{})}
	before := launcher.OpencodeAPI
	launcher.OpencodeAPI = fake.run
	t.Cleanup(func() { launcher.OpencodeAPI = before })
	s.runPendingLaunch(p, phonestart.GroupChoice{Harness: "OpenCode", Terminal: "tmux"})
	waitForCalls(t, fake, 2)
	if err := os.Remove(mustPendingPath(t, dir)); err != nil {
		t.Fatal(err)
	}
	close(fake.release)
	launcher.OpencodeSends.Wait()
	for _, line := range wa.sentLines() {
		if strings.Contains(line, "opencode service restart") {
			t.Fatalf("a bound group heard %q", line)
		}
	}
}

func mustPendingPath(t *testing.T, dir string) string {
	t.Helper()
	path, err := chatgroups.PendingGroupPath(dir, adoptGroup)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// A phone-group launch with no Rex place must open a tab in the first session's Rex space,
// not a new one. BUG-0052: a first session in Rex A with no Rex launch place produced
// another space instead of one tab in A.
func TestPhoneGroupSpaceReusesFirstSession(t *testing.T) {
	s, _, dir, w := adoptRig(t)
	s.adoptLaunch = func(chatgroups.PendingGroup, phonestart.GroupChoice) {}
	r := newSpaceRig(t, dir, w)
	r.userSession(t, 1, w.ID, spaceA, true)
	if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID}); err != nil {
		t.Fatal(err)
	}
	p, ok := s.claimPendingGroup(adoptGroup, harnesskit.LaunchTuning{})
	if !ok {
		t.Fatal("no claim")
	}
	if err := s.startGroupAgent(p, phonestart.GroupChoice{Harness: "Codex", Terminal: "rex"}); err != nil {
		t.Fatal(err)
	}
	runs, news := r.rex.counts()
	if runs[spaceA] != 1 || len(runs) != 1 || news != 0 {
		t.Fatalf("phone group opened tabs %v and %d new spaces, want one tab in %q", runs, news, spaceA)
	}
	if place, err := terminals.LoadPlaceFor(dir, w, "rex"); err != nil || place.Container != spaceA {
		t.Fatalf("saved Rex place %q, %v; want %q", place.Container, err, spaceA)
	}
}

// A destination walkie cannot use stops the phone launch before any tab opens.
func TestPhoneGroupSpaceRefusalOpensNothing(t *testing.T) {
	s, _, dir, w := adoptRig(t)
	s.adoptLaunch = func(chatgroups.PendingGroup, phonestart.GroupChoice) {}
	r := newSpaceRig(t, dir, w)
	r.userSession(t, 1, w.ID, spaceA, true)
	r.userSession(t, 2, w.ID, spaceB, true)
	if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID}); err != nil {
		t.Fatal(err)
	}
	p, ok := s.claimPendingGroup(adoptGroup, harnesskit.LaunchTuning{})
	if !ok {
		t.Fatal("no claim")
	}
	err := s.startGroupAgent(p, phonestart.GroupChoice{Harness: "Codex", Terminal: "rex"})
	if err == nil || !strings.Contains(err.Error(), "#1, #2") {
		t.Fatalf("got %v, want the conflicting sessions named", err)
	}
	if runs, news := r.rex.counts(); len(runs) != 0 || news != 0 {
		t.Fatalf("a refused phone launch opened tabs %v and %d spaces", runs, news)
	}
	if cur, _ := workspaces.LoadIn(dir, w.ID); len(cur.Workers) != 0 {
		t.Fatalf("a refused phone launch recorded workers %+v", cur.Workers)
	}
}

// After a close, the same agent still has WALKIE_GROUP for a group walkie adopted and then
// left. With no pending record that claim is stale, so the start goes on as a normal one.
func TestAStaleClaimForALeftGroupIsIgnored(t *testing.T) {
	s, wa, dir, w := adoptRig(t)
	w.Workers = []workspaces.WorkerEntry{{Launch: "caller", Harness: "Codex", Stage: "started"}}
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	serveTest(t, s, dir)
	if err := clienv.SaveLeftGroups(s.dir, map[string]bool{adoptGroup: true}); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := bindStart(t, dir, w, adoptGroup, "caller")
	if code != 0 || strings.Contains(errOut, "phone-group claim") {
		t.Fatalf("exit %d out %q error %q", code, out, errOut)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "group")); got == "" || got == adoptGroup || wa.makeCount != 1 {
		t.Fatalf("group %q made %d, want one new group", got, wa.makeCount)
	}
}

// A phone-made group's rename to Creating… and a fresh create show the W on black. A
// parked take sets no picture under any name: the group keeps the dim W until
// groupphoto sets the harness icon. A plain rename sets no picture, and a refused picture
// keeps the name and the take.
func TestCreatingGroupShowsTheTalkingWalkie(t *testing.T) {
	talking := chatgroups.MakingPicture()
	s, wa, _ := newTestServer(t)

	chatgroups.RenameGroup(s.wa, "120363000000000777@g.us", "Session 4")
	if len(wa.photos) != 0 {
		t.Fatalf("plain rename set a picture")
	}
	chatgroups.RenameGroup(s.wa, "120363000000000777@g.us", chatgroups.CreatingName)
	makeGroup(t, s, chatgroups.CreatingName)
	if err := s.recordTaken(context.Background(), chatgroups.CreatingName, "", "120363000000000778@g.us"); err != nil {
		t.Fatal(err)
	}
	// A take from a terminal start uses the session name; it sets no picture either.
	if err := s.recordTaken(context.Background(), "@4 · qa", "", "120363000000000779@g.us"); err != nil {
		t.Fatal(err)
	}
	if len(wa.photos) != 2 {
		t.Fatalf("pictures set: %d, want 2", len(wa.photos))
	}
	for i, p := range wa.photos {
		if !slices.Equal(p, talking) {
			t.Errorf("picture %d is not the W on black", i)
		}
	}

	wa.photoErr = true
	before := wa.renameCalls
	chatgroups.RenameGroup(s.wa, "120363000000000777@g.us", chatgroups.CreatingName)
	if wa.renameCalls != before+1 {
		t.Fatalf("refused picture stopped the rename")
	}
	if err := s.recordTaken(context.Background(), "@5 · qa", "", "120363000000000780@g.us"); err != nil {
		t.Fatalf("refused picture stopped the take: %v", err)
	}
}

// slowRenameWA is a WhatsApp link whose rename uses up all of its time, and whose picture
// call fails when its time is already gone, as the real link does.
type slowRenameWA struct{ *fakeWA }

func (w slowRenameWA) Rename(ctx context.Context, _, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

func (w slowRenameWA) SetGroupPhoto(ctx context.Context, jid string, icon []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// An upload with no end could hang a take for good, so its own time must still be bounded.
	if _, ok := ctx.Deadline(); !ok {
		return "", errors.New("picture upload has no deadline")
	}
	return w.fakeWA.SetGroupPhoto(ctx, jid, icon)
}

// A rename that takes all its time must not leave the W on black unset: the picture
// gets time of its own. A take after an ended context sets no picture at all.
func TestTalkingWalkieHasItsOwnTime(t *testing.T) {
	s, wa, _ := newTestServer(t)
	s.wa = slowRenameWA{wa}
	old := chatgroups.RenameTimeout
	chatgroups.RenameTimeout = 20 * time.Millisecond
	t.Cleanup(func() { chatgroups.RenameTimeout = old })

	chatgroups.RenameGroup(s.wa, "120363000000000781@g.us", chatgroups.CreatingName)

	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.recordTaken(ended, "@6 · qa", "", "120363000000000782@g.us"); err != nil {
		t.Fatal(err)
	}
	if len(wa.photos) != 1 {
		t.Fatalf("pictures set: %d, want 1", len(wa.photos))
	}
}
