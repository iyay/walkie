package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// savedWorkspace puts one workspace record in the state folder, the way a start does.
func savedWorkspace(t *testing.T, dir, name string) workspaces.Workspace {
	t.Helper()
	root := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	canon, err := workspaces.CanonicalDir(root)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := workspaces.New(canon, canon, "dir")
	if err != nil {
		t.Fatal(err)
	}
	if err := workspaces.SaveIn(dir, ws); err != nil {
		t.Fatal(err)
	}
	return ws
}

// provision asks the daemon to advance one workspace, the way the CLI does.
func provision(s *server, ws workspaces.Workspace) daemonapi.Response {
	return s.handle(wire.Request{Cmd: "workspaceprovision", To: ws.ID, Parts: map[string]string{"root": ws.Root}})
}

// announceFake describes one community with exactly one verified default subgroup.
func announceFake(wa *fakeWA, community string) string {
	announcement := strings.Replace(community, "@g.us", "19@g.us", 1)
	wa.subGroups[community] = []string{announcement}
	wa.facts[announcement] = wsops.GroupFacts{Name: "Announcement", Parent: community, Default: true}
	return announcement
}

func TestWorkspaceProvisioning(t *testing.T) {
	newFake := func(wa *fakeWA) {
		wa.subGroups = map[string][]string{}
		wa.facts = map[string]wsops.GroupFacts{}
	}

	t.Run("community and announcement", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		newFake(wa)
		ws := savedWorkspace(t, dir, "skills")
		// The fake names the community before the test can describe its subgroups, so the
		// announcement is described for the id the fake will hand out.
		wa.subGroups["120363000000000001@g.us"] = []string{"120363000000000019@g.us"}
		wa.facts["120363000000000019@g.us"] = wsops.GroupFacts{Name: "Announcement", Parent: "120363000000000001@g.us", Default: true}

		first := provision(s, ws)
		if !first.OK || first.ID != "120363000000000001@g.us" || first.Parts["announcement"] != "120363000000000019@g.us" {
			t.Fatalf("provision: %+v", first)
		}
		if wa.makeCount != 1 || !wa.madeCommunity[0] {
			t.Fatalf("creates = %d, community = %v", wa.makeCount, wa.madeCommunity)
		}
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Community != first.ID || saved.Announcement != first.Parts["announcement"] || saved.Stage != wsops.StageAnnouncement {
			t.Fatalf("record %+v", saved)
		}
		// A second request returns what is already there and creates nothing.
		again := provision(s, ws)
		if !again.OK || again.ID != first.ID || again.Parts["announcement"] != first.Parts["announcement"] {
			t.Fatalf("second provision: %+v", again)
		}
		if wa.makeCount != 1 {
			t.Fatalf("second provision created %d communities", wa.makeCount)
		}
	})

	t.Run("one verified default only", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		newFake(wa)
		ws := savedWorkspace(t, dir, "skills")
		community := "120363000000000001@g.us"
		// Two defaults: the daemon must not guess which one is Announcement.
		wa.subGroups[community] = []string{"120363000000000019@g.us", "120363000000000021@g.us"}
		wa.facts["120363000000000019@g.us"] = wsops.GroupFacts{Name: "Announcement", Parent: community, Default: true}
		wa.facts["120363000000000021@g.us"] = wsops.GroupFacts{Name: "Announcement", Parent: community, Default: true}
		if r := provision(s, ws); r.OK {
			t.Fatalf("two defaults accepted: %+v", r)
		}
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Announcement != "" || saved.Stage != wsops.StageCommunity {
			t.Fatalf("record after refusal %+v", saved)
		}
		// A default that hangs under another community is not this workspace's Announcement.
		wa.subGroups[community] = []string{"120363000000000021@g.us"}
		wa.facts["120363000000000021@g.us"] = wsops.GroupFacts{Name: "Announcement", Parent: "120363000000000099@g.us", Default: true}
		if r := provision(s, ws); r.OK {
			t.Fatalf("foreign default accepted: %+v", r)
		}
		// No default at all is refused too.
		wa.subGroups[community] = nil
		if r := provision(s, ws); r.OK {
			t.Fatalf("missing default accepted: %+v", r)
		}
		if wa.makeCount != 1 {
			t.Fatalf("retries created %d communities", wa.makeCount)
		}
		// The right answer is taken without creating anything again.
		want := announceFake(wa, community)
		if r := provision(s, ws); !r.OK || r.Parts["announcement"] != want {
			t.Fatalf("provision after fixing: %+v", r)
		}
		if wa.makeCount != 1 {
			t.Fatalf("fixing created %d communities", wa.makeCount)
		}
	})

	t.Run("foreign account", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		newFake(wa)
		ws := savedWorkspace(t, dir, "skills")
		wa.user = "628111111111@s.whatsapp.net"
		if r := provision(s, ws); r.OK || !strings.Contains(r.Error, "another account") {
			t.Fatalf("foreign account: %+v", r)
		}
		if wa.makeCount != 0 {
			t.Fatalf("foreign account created %d groups", wa.makeCount)
		}
	})

	t.Run("unknown or forged workspace", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		newFake(wa)
		ws := savedWorkspace(t, dir, "skills")
		if r := provision(s, workspaces.Workspace{ID: "ws_ab12cd34ef56ab78"}); r.OK || !strings.Contains(r.Error, "no such workspace") {
			t.Fatalf("unknown workspace: %+v", r)
		}
		forged := wire.Request{Cmd: "workspaceprovision", To: ws.ID, Parts: map[string]string{"root": "/"}}
		if r := s.handle(forged); r.OK || !strings.Contains(r.Error, "workspace") {
			t.Fatalf("forged root: %+v", r)
		}
		if wa.makeCount != 0 {
			t.Fatalf("forged claim created %d groups", wa.makeCount)
		}
	})

	t.Run("uncertain outcome stays unresolved", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		newFake(wa)
		ws := savedWorkspace(t, dir, "skills")
		wa.makeGroup = func() (string, error) { return "", errors.New("timed out") }
		first := provision(s, ws)
		if first.OK || !strings.Contains(first.Error, "the outcome is unknown") || !strings.Contains(first.Error, "group-create resolve") {
			t.Fatalf("uncertain: %+v", first)
		}
		// A second request must not create again while the attempt is open.
		wa.makeGroup = nil
		second := provision(s, ws)
		if second.OK || !strings.Contains(second.Error, "unresolved") {
			t.Fatalf("second attempt: %+v", second)
		}
		if wa.makeCount != 0 {
			t.Fatalf("creates = %d, want the refused ones only", wa.makeCount)
		}
	})

	t.Run("recovery records the community", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		newFake(wa)
		ws := savedWorkspace(t, dir, "skills")
		made := "120363000000000031@g.us"
		wa.makeGroup = func() (string, error) { return made, nil }
		// The community is made but recording it fails, which leaves the attempt open.
		recordDir := filepath.Join(dir, "workspaces")
		if err := os.Chmod(recordDir, 0500); err != nil {
			t.Fatal(err)
		}
		failed := provision(s, ws)
		if err := os.Chmod(recordDir, 0700); err != nil {
			t.Fatal(err)
		}
		if failed.OK || !strings.Contains(failed.Error, "not recorded") {
			t.Fatalf("failed write: %+v", failed)
		}
		// The legacy groups file still names no community: another workspace's ownership stays.
		if _, community, err := clienv.GroupsIn(s.dir); err != nil || community != "" {
			t.Fatalf("legacy community %q, %v", community, err)
		}
		// Nothing creates a second community while the attempt is unresolved.
		if r := provision(s, ws); r.OK || wa.makeCount != 1 {
			t.Fatalf("provision while unresolved: %+v, creates %d", r, wa.makeCount)
		}
		// The user resolves the attempt with the group the account really has.
		joinedGroup(wa, made, "skills")
		status := s.handle(wire.Request{Cmd: "groupcreate", Text: "status"})
		if status.ID == "" {
			t.Fatalf("no open attempt: %+v", status)
		}
		if r := s.handle(wire.Request{Cmd: "groupcreate", Text: "resolve", To: status.ID, Name: made}); !r.OK {
			t.Fatalf("resolve: %+v", r)
		}
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Community != made || saved.Stage != wsops.StageCommunity {
			t.Fatalf("record after recovery %+v", saved)
		}
		if _, community, _ := clienv.GroupsIn(s.dir); community != "" {
			t.Fatalf("recovery wrote the legacy community %q", community)
		}
		announced := announceFake(wa, made)
		if r := provision(s, ws); !r.OK || r.Parts["announcement"] != announced {
			t.Fatalf("provision after recovery: %+v", r)
		}
	})

	t.Run("restart continues from the recorded stage", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		newFake(wa)
		ws := savedWorkspace(t, dir, "skills")
		wa.subErr = errors.New("timed out")
		if r := provision(s, ws); r.OK {
			t.Fatalf("discovery failure accepted: %+v", r)
		}
		// A new daemon over the same state finds the community and only discovers again.
		again := newServer(dir, "62800000001", wa, delivery.NewLimiter(60, 10, 60))
		again.exit = func(int) {}
		announceFake(wa, "120363000000000001@g.us")
		wa.subErr = nil
		if r := provision(again, ws); !r.OK {
			t.Fatalf("provision after restart: %+v", r)
		}
		if wa.makeCount != 1 {
			t.Fatalf("restart created %d communities", wa.makeCount)
		}
	})

	t.Run("concurrent starts create one community", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		newFake(wa)
		ws := savedWorkspace(t, dir, "skills")
		announceFake(wa, "120363000000000001@g.us")
		var wg sync.WaitGroup
		results := make([]daemonapi.Response, 2)
		for i := range results {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				results[i] = provision(s, ws)
			}(i)
		}
		wg.Wait()
		for _, r := range results {
			if !r.OK || r.ID != "120363000000000001@g.us" {
				t.Fatalf("concurrent provision: %+v", r)
			}
		}
		if wa.makeCount != 1 {
			t.Fatalf("concurrent starts created %d communities", wa.makeCount)
		}
	})

	t.Run("worker groups hang under the workspace", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		newFake(wa)
		ws := savedWorkspace(t, dir, "skills")
		announceFake(wa, "120363000000000001@g.us")
		if r := provision(s, ws); !r.OK {
			t.Fatalf("provision: %+v", r)
		}
		community := "120363000000000001@g.us"
		group := s.handle(wire.Request{Cmd: "workspacegroup", To: ws.ID, Name: "#4 cc • skills"})
		if group.ID == "" || group.Error != "" {
			t.Fatalf("workspacegroup: %+v", group)
		}
		if wa.madeParents[len(wa.madeParents)-1] != community {
			t.Fatalf("group parent %q, want %q", wa.madeParents[len(wa.madeParents)-1], community)
		}
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(saved.Groups) != 1 || saved.Groups[0] != group.ID {
			t.Fatalf("record groups %v", saved.Groups)
		}
		if set, _, _ := clienv.GroupsIn(s.dir); !set[group.ID] {
			t.Fatalf("group %s is not in the owned set", group.ID)
		}
		// A recorded group also ends the account-wide attempt, so the next create is not fenced.
		status := s.handle(wire.Request{Cmd: "groupcreate", Text: "status"})
		if !status.OK || status.ID != "" || status.Status != "" {
			t.Fatalf("the creation attempt stayed open or unreadable: %+v", status)
		}
	})

	t.Run("a group under another community is never owned", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		newFake(wa)
		ws := savedWorkspace(t, dir, "skills")
		announceFake(wa, "120363000000000001@g.us")
		if r := provision(s, ws); !r.OK {
			t.Fatalf("provision: %+v", r)
		}
		// The fake reports the new group under a different community: the parent check, not the
		// creation guard, is what refuses it.
		wa.wrongParent = true
		bad := s.handle(wire.Request{Cmd: "workspacegroup", To: ws.ID, Name: "#4 cc • skills"})
		if bad.ID != "" || !strings.Contains(bad.Error, "not under workspace") {
			t.Fatalf("wrong parent: %+v", bad)
		}
		saved, err := workspaces.LoadIn(dir, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(saved.Groups) != 0 {
			t.Fatalf("record groups after refusal %v", saved.Groups)
		}
		if set, _, _ := clienv.GroupsIn(s.dir); len(set) != 0 {
			t.Fatalf("refused group is owned: %v", set)
		}
	})
}

// useProvisionClock makes provisioning stamp with at, so a test never waits.
func useProvisionClock(t *testing.T, at time.Time) {
	t.Helper()
	old := provisionNow
	provisionNow = func() time.Time { return at }
	t.Cleanup(func() { provisionNow = old })
}

func TestProvisionPersistsWorkerGroupDelay(t *testing.T) {
	s, wa, dir := newTestServer(t)
	wa.subGroups = map[string][]string{}
	wa.facts = map[string]wsops.GroupFacts{}
	fixed := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	useProvisionClock(t, fixed)
	ws := savedWorkspace(t, dir, "skills")
	announceFake(wa, "120363000000000001@g.us")

	if got := provision(s, ws); !got.OK {
		t.Fatalf("provision: %+v", got)
	}
	saved, err := workspaces.LoadIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := fixed.Add(workerGroupDelay).Unix()
	if saved.WorkerAfter != want {
		t.Fatalf("worker deadline = %v, want %v", saved.WorkerAfter, want)
	}

	// A second provisioning of the ready record keeps the deadline it already has.
	provisionNow = func() time.Time { return fixed.Add(time.Hour) }
	if got := provision(s, ws); !got.OK {
		t.Fatalf("second provision: %+v", got)
	}
	saved, err = workspaces.LoadIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.WorkerAfter != want {
		t.Fatalf("worker deadline moved to %v, want %v", saved.WorkerAfter, want)
	}
}

func TestRepairResetsWorkerGroupDelay(t *testing.T) {
	s, wa, dir := newTestServer(t)
	wa.subGroups = map[string][]string{}
	wa.facts = map[string]wsops.GroupFacts{}
	dead := "120363000000000777@g.us"
	old := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	ws := doneWorkspace(t, dir, dead, "120363000000000778@g.us")
	// The stale deadline an earlier provisioning left behind.
	ws = updateWorkerAfter(t, dir, ws, old)
	wa.subErrFor = map[string]error{dead: goneCommunity()}
	announceFake(wa, "120363000000000001@g.us")
	repaired := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	useProvisionClock(t, repaired)

	if got := provision(s, ws); !got.OK {
		t.Fatalf("provision: %+v", got)
	}
	saved, err := workspaces.LoadIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := repaired.Add(workerGroupDelay).Unix()
	if saved.WorkerAfter != want {
		t.Fatalf("worker deadline = %v, want the fresh %v", saved.WorkerAfter, want)
	}
}

// updateWorkerAfter puts a deadline on a record, the way an earlier provisioning left it.
func updateWorkerAfter(t *testing.T, dir string, ws workspaces.Workspace, at time.Time) workspaces.Workspace {
	t.Helper()
	ws, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) { cur.WorkerAfter = at.Unix() })
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

func TestReadyWorkspaceKeepsNoDelay(t *testing.T) {
	s, wa, dir := newTestServer(t)
	wa.subGroups = map[string][]string{}
	wa.facts = map[string]wsops.GroupFacts{}
	ws := doneWorkspace(t, dir, "120363000000000001@g.us", "120363000000000019@g.us")
	useProvisionClock(t, time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC))

	got := provision(s, ws)
	if !got.OK || got.ID != ws.Community {
		t.Fatalf("provision: %+v", got)
	}
	saved, err := workspaces.LoadIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.WorkerAfter != 0 {
		t.Fatalf("a ready record gained a delay: %v", saved.WorkerAfter)
	}
	if wa.makeCount != 0 {
		t.Fatalf("a ready record created %d groups", wa.makeCount)
	}
}

func TestFailedAnnouncementKeepsNoDelay(t *testing.T) {
	s, wa, dir := newTestServer(t)
	wa.subGroups = map[string][]string{}
	wa.facts = map[string]wsops.GroupFacts{}
	ws := savedWorkspace(t, dir, "skills")
	useProvisionClock(t, time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC))
	community := "120363000000000001@g.us"
	// Two defaults: the daemon refuses to pick one, so the workspace never gets ready.
	wa.subGroups[community] = []string{"120363000000000019@g.us", "120363000000000021@g.us"}
	wa.facts["120363000000000019@g.us"] = wsops.GroupFacts{Name: "Announcement", Parent: community, Default: true}
	wa.facts["120363000000000021@g.us"] = wsops.GroupFacts{Name: "Announcement", Parent: community, Default: true}

	if got := provision(s, ws); got.OK {
		t.Fatalf("two defaults accepted: %+v", got)
	}
	saved, err := workspaces.LoadIn(dir, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Stage == wsops.StageAnnouncement || saved.WorkerAfter != 0 {
		t.Fatalf("record after the refusal %+v", saved)
	}
}

// useWorkerClock fixes the worker deadline clock and records the waits a request asks for. The
// fake wait moves the clock forward, the way a real one does, and setNow moves it by hand.
func useWorkerClock(t *testing.T, at time.Time) (*[]time.Duration, func(time.Time)) {
	t.Helper()
	oldNow, oldSleep := wsops.WorkerNow, wsops.SleepWorkerWait
	current := at
	wsops.WorkerNow = func() time.Time { return current }
	waits := &[]time.Duration{}
	wsops.SleepWorkerWait = func(_ context.Context, d time.Duration) bool {
		*waits = append(*waits, d)
		current = current.Add(d)
		return true
	}
	t.Cleanup(func() { wsops.WorkerNow, wsops.SleepWorkerWait = oldNow, oldSleep })
	return waits, func(next time.Time) { current = next }
}

// readyGroupWorkspace is a workspace whose community and Announcement are on record already.
func readyGroupWorkspace(t *testing.T, dir string) workspaces.Workspace {
	t.Helper()
	return doneWorkspace(t, dir, "120363000000000001@g.us", "120363000000000019@g.us")
}

func TestWorkspaceGroupWaitsForTheWorkerDeadline(t *testing.T) {
	s, wa, dir := newTestServer(t)
	fixed := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	ws := readyGroupWorkspace(t, dir)
	ws = updateWorkerAfter(t, dir, ws, fixed.Add(workerGroupDelay))
	waits, _ := useWorkerClock(t, fixed)

	got := s.handleCtx(context.Background(), wire.Request{Cmd: "workspacegroup", To: ws.ID, Name: "#1 op • proj"})
	if !got.OK || got.ID == "" {
		t.Fatalf("workspacegroup: %+v", got)
	}
	if len(*waits) != 1 || (*waits)[0] != workerGroupDelay {
		t.Fatalf("waits = %v, want one %v", *waits, workerGroupDelay)
	}
	if wa.makeCount != 1 {
		t.Fatalf("made %d groups, want 1", wa.makeCount)
	}
}

func TestWorkspaceGroupPastDeadlineCreatesNow(t *testing.T) {
	s, wa, dir := newTestServer(t)
	fixed := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	ws := readyGroupWorkspace(t, dir)
	ws = updateWorkerAfter(t, dir, ws, fixed.Add(-time.Second))
	waits, _ := useWorkerClock(t, fixed)

	if got := s.handleCtx(context.Background(), wire.Request{Cmd: "workspacegroup", To: ws.ID, Name: "#1 op • proj"}); !got.OK {
		t.Fatalf("workspacegroup: %+v", got)
	}
	if len(*waits) != 0 {
		t.Fatalf("waited %v past the deadline", *waits)
	}
	if wa.makeCount != 1 {
		t.Fatalf("made %d groups, want 1", wa.makeCount)
	}
}

func TestWorkspaceGroupCancellationMakesNothing(t *testing.T) {
	s, wa, dir := newTestServer(t)
	fixed := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	ws := readyGroupWorkspace(t, dir)
	useWorkerClock(t, fixed)
	ws = updateWorkerAfter(t, dir, ws, fixed.Add(workerGroupDelay))
	wsops.SleepWorkerWait = func(context.Context, time.Duration) bool { return false }

	if got := s.handleCtx(context.Background(), wire.Request{Cmd: "workspacegroup", To: ws.ID, Name: "#1 op • proj"}); got.OK {
		t.Fatalf("a cancelled wait still created a group: %+v", got)
	}
	if wa.makeCount != 0 {
		t.Fatalf("made %d groups after cancellation", wa.makeCount)
	}
}

func TestWorkspaceGroupWaitDoesNotHoldTheLock(t *testing.T) {
	s, wa, dir := newTestServer(t)
	fixed := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	ws := readyGroupWorkspace(t, dir)
	ws = updateWorkerAfter(t, dir, ws, fixed.Add(workerGroupDelay))
	_, setNow := useWorkerClock(t, fixed)
	started, release := make(chan struct{}), make(chan struct{})
	wsops.SleepWorkerWait = func(context.Context, time.Duration) bool {
		close(started)
		<-release
		setNow(fixed.Add(workerGroupDelay))
		return true
	}

	done := make(chan daemonapi.Response, 1)
	go func() {
		done <- s.handleCtx(context.Background(), wire.Request{Cmd: "workspacegroup", To: ws.ID, Name: "#1 op • proj"})
	}()
	<-started
	other := make(chan daemonapi.Response, 1)
	go func() { other <- s.handle(wire.Request{Cmd: "status"}) }()
	select {
	case got := <-other:
		if !got.OK {
			t.Fatalf("status while a worker waited: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("another request waited behind the worker wait")
	}
	close(release)
	if got := <-done; !got.OK {
		t.Fatalf("workspacegroup: %+v", got)
	}
	if wa.makeCount != 1 {
		t.Fatalf("made %d groups, want 1", wa.makeCount)
	}
}

func TestWorkspaceGroupAfterWaitRefusesChanges(t *testing.T) {
	fixed := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		change func(t *testing.T, s *server, wa *fakeWA, dir string, ws workspaces.Workspace)
		want   string
	}{
		{"a workspace being removed", func(t *testing.T, s *server, wa *fakeWA, dir string, ws workspaces.Workspace) {
			if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) { cur.Removing = true }); err != nil {
				t.Fatal(err)
			}
		}, "being removed"},
		{"a community replaced while waiting", func(t *testing.T, s *server, wa *fakeWA, dir string, ws workspaces.Workspace) {
			if _, err := workspaces.Update(dir, ws.ID, func(cur *workspaces.Workspace) {
				cur.Community = "120363000000000002@g.us"
				cur.WorkerAfter = fixed.Add(workerGroupDelay).Unix()
			}); err != nil {
				t.Fatal(err)
			}
		}, "community changed"},
		{"a community gone while waiting", func(t *testing.T, s *server, wa *fakeWA, dir string, ws workspaces.Workspace) {
			wa.subErrFor = map[string]error{ws.Community: goneCommunity()}
		}, "is gone"},
		{"a community probe that fails", func(t *testing.T, s *server, wa *fakeWA, dir string, ws workspaces.Workspace) {
			wa.subErrFor = map[string]error{ws.Community: errors.New("no answer from WhatsApp")}
		}, "cannot check community"},
		{"a new cooldown", func(t *testing.T, s *server, wa *fakeWA, dir string, ws workspaces.Workspace) {
			if _, err := chatgroups.NewCreationStore(dir, s.phone).Block("", "a test block"); err != nil {
				t.Fatal(err)
			}
		}, "blocked"},
		{"an unresolved attempt", func(t *testing.T, s *server, wa *fakeWA, dir string, ws workspaces.Workspace) {
			if _, err := chatgroups.NewCreationStore(dir, s.phone).BeginFor("mkgroup", "x", ""); err != nil {
				t.Fatal(err)
			}
		}, "unresolved"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, wa, dir := newTestServer(t)
			ws := readyGroupWorkspace(t, dir)
			ws = updateWorkerAfter(t, dir, ws, fixed.Add(workerGroupDelay))
			_, setNow := useWorkerClock(t, fixed)
			wsops.SleepWorkerWait = func(context.Context, time.Duration) bool {
				c.change(t, s, wa, dir, ws)
				setNow(fixed.Add(workerGroupDelay))
				return true
			}
			got := s.handleCtx(context.Background(), wire.Request{Cmd: "workspacegroup", To: ws.ID, Name: "#1 op • proj"})
			if got.OK {
				t.Fatalf("a changed workspace still created a group: %+v", got)
			}
			if !strings.Contains(got.Error, c.want) {
				t.Fatalf("error %q, want it to hold %q", got.Error, c.want)
			}
			if wa.makeCount != 0 {
				t.Fatalf("made %d groups after the change", wa.makeCount)
			}
		})
	}
}

func TestWorkerDeadlineSurvivesARestart(t *testing.T) {
	_, _, dir := newTestServer(t)
	fixed := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	ws := readyGroupWorkspace(t, dir)
	ws = updateWorkerAfter(t, dir, ws, fixed.Add(workerGroupDelay))
	restarted, wa2 := restartServer(t, dir)
	waits, _ := useWorkerClock(t, fixed)

	got := restarted.handleCtx(context.Background(), wire.Request{Cmd: "workspacegroup", To: ws.ID, Name: "#6 op • proj"})
	if !got.OK || got.ID == "" {
		t.Fatalf("workspacegroup after restart: %+v", got)
	}
	if len(*waits) != 1 || (*waits)[0] != workerGroupDelay {
		t.Fatalf("waits = %v, want one %v", *waits, workerGroupDelay)
	}
	if wa2.makeCount != 1 {
		t.Fatalf("made %d groups after restart, want 1", wa2.makeCount)
	}
}

func TestTwoWaitsWakeTogether(t *testing.T) {
	s, wa, dir := newTestServer(t)
	fixed := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	ws := readyGroupWorkspace(t, dir)
	ws = updateWorkerAfter(t, dir, ws, fixed.Add(workerGroupDelay))
	_, setNow := useWorkerClock(t, fixed)
	arrived, release := make(chan struct{}, 2), make(chan struct{})
	wsops.SleepWorkerWait = func(context.Context, time.Duration) bool {
		arrived <- struct{}{}
		<-release
		return true
	}
	done := make(chan daemonapi.Response, 2)
	for _, name := range []string{"#1 a", "#2 b"} {
		go func(name string) {
			done <- s.handleCtx(context.Background(), wire.Request{Cmd: "workspacegroup", To: ws.ID, Name: name})
		}(name)
	}
	// A wait that held s.mu would let only one waiter arrive, so both receives are bounded:
	// the package fails here instead of hanging until the test timeout.
	timeout := time.After(2 * time.Second)
	for range 2 {
		select {
		case <-arrived:
		case <-timeout:
			t.Fatal("not every waiter reached the wait")
		}
	}
	setNow(fixed.Add(workerGroupDelay))
	close(release)
	for i := range 2 {
		select {
		case got := <-done:
			if !got.OK || got.ID == "" {
				t.Fatalf("waiter %d: %+v", i, got)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("waiter %d never returned", i)
		}
	}
	if wa.makeCount != 2 {
		t.Fatalf("made %d groups, want one per waiter", wa.makeCount)
	}
}

func TestWorkerDeadlineIsNeverEarly(t *testing.T) {
	fixed := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	for _, fraction := range []time.Duration{0, time.Nanosecond, 999*time.Millisecond + 999*time.Microsecond + 999*time.Nanosecond} {
		t.Run(fraction.String(), func(t *testing.T) {
			at := fixed.Add(fraction)
			s, wa, dir := newTestServer(t)
			wa.subGroups = map[string][]string{}
			wa.facts = map[string]wsops.GroupFacts{}
			useProvisionClock(t, at)
			ws := savedWorkspace(t, dir, "skills")
			announceFake(wa, "120363000000000001@g.us")

			if got := provision(s, ws); !got.OK {
				t.Fatalf("provision: %+v", got)
			}
			saved, err := workspaces.LoadIn(dir, ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			// The stored deadline may round later but never earlier than the delay ends.
			if got, want := time.Unix(saved.WorkerAfter, 0), at.Add(workerGroupDelay); got.Before(want) {
				t.Fatalf("stored deadline %v is before %v", got, want)
			}
		})
	}
}

// A provision that finds a new Announcement drops the bound dispatcher's saved link, since it
// opens the old chat. One that keeps the Announcement keeps the link.
func TestProvisionDropsTheOldAnnouncementLink(t *testing.T) {
	for _, replaced := range []bool{true, false} {
		t.Run(map[bool]string{true: "new Announcement", false: "same Announcement"}[replaced], func(t *testing.T) {
			s, wa, dir := newTestServer(t)
			wa.subGroups = map[string][]string{}
			wa.facts = map[string]wsops.GroupFacts{}
			community := "120363000000000001@g.us"
			announcement := announceFake(wa, community)
			ws := doneWorkspace(t, dir, community, announcement)
			if replaced {
				// The phone deleted the old community, so provision makes the next one.
				dead := "120363000000000777@g.us"
				ws = doneWorkspace(t, dir, dead, "120363000000000778@g.us")
				wa.subErrFor = map[string]error{dead: goneCommunity()}
			}
			ws, _ = workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) { w.DispatcherSession = 1 })
			d := statedir.SessionDir(dir, 1)
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(d, "link")
			statedir.WriteFile(link, "https://chat.whatsapp.com/OLDANNOUNCEMENT\n")
			if got := provision(s, ws); !got.OK || got.Parts["announcement"] != announcement {
				t.Fatalf("provision: %+v", got)
			}
			if _, err := os.Stat(link); os.IsNotExist(err) != replaced {
				t.Fatalf("link file gone = %v, want %v", os.IsNotExist(err), replaced)
			}
		})
	}
}
