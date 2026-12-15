package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/lifecycle"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// pruneRig is a served daemon with one session whose owner is gone: its owner record names a
// process that does not run.
func pruneRig(t *testing.T) (*server, *fakeWA, string, string) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	group := makeGroup(t, s, "#1 work")
	d := filepath.Join(dir, "sessions", "1")
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"group":      group + "\n",
		"label":      "work\n",
		"harness":    "OMP\n",
		"harness-id": "own-id\n",
		"owner":      `{"pid":9800801,"start":1000}` + "\n",
	} {
		statedir.WriteFile(filepath.Join(d, name), body)
	}
	clienv.TouchSeen(d)
	useFakeProcs(t, nil)
	return s, wa, dir, group
}

// A listing changes nothing; --yes leaves the group and removes the folder.
func TestPruneListsThenRemovesADeadSession(t *testing.T) {
	useDeadClaimPid(t)
	_, wa, dir, group := pruneRig(t)
	if code, out, errOut := runTestCLI(t, dir, "prune"); code != 0 || !strings.Contains(out, "would remove") || !strings.Contains(out, "offer it for reuse") {
		t.Fatalf("prune: exit %d out %q err %q", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); err != nil {
		t.Fatalf("a listing removed the session: %v", err)
	}
	if len(wa.left) != 0 {
		t.Fatalf("a listing left the group: %v", wa.left)
	}
	if code, out, errOut := runTestCLI(t, dir, "prune", "--yes"); code != 0 || !strings.Contains(out, "removed") {
		t.Fatalf("prune --yes: exit %d out %q err %q", code, out, errOut)
	}
	if !slices.Equal(wa.left, []string{group}) {
		t.Fatalf("left %v, want only the session's group", wa.left)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); !os.IsNotExist(err) {
		t.Fatalf("the session folder stayed: %v", err)
	}
}

// A paused session whose owner still runs is not a leftover.
func TestPruneKeepsALivePausedSession(t *testing.T) {
	_, wa, dir, _ := pruneRig(t)
	at := time.Unix(1000, 0)
	d := filepath.Join(dir, "sessions", "1")
	statedir.WriteFile(filepath.Join(d, "owner"), `{"pid":9800802,"start":`+strconv.FormatInt(at.Unix(), 10)+`}`+"\n")
	statedir.WriteFile(filepath.Join(d, "stop"), "")
	useFakeProcs(t, map[int]fakeProc{9800802: {ppid: 1, command: "omp", start: lstart(at)}})
	if code, out, errOut := runTestCLI(t, dir, "prune"); code != 0 || !strings.Contains(out, "nothing to prune") {
		t.Fatalf("prune: exit %d out %q err %q", code, out, errOut)
	}
	if len(wa.left) != 0 {
		t.Fatalf("a live session's group was left: %v", wa.left)
	}
	if _, err := os.Stat(d); err != nil {
		t.Fatalf("a live session was removed: %v", err)
	}
}

// A session resumed under the same id in a new process is alive, whatever its old record says.
func TestPruneKeepsASessionResumedUnderTheSameID(t *testing.T) {
	_, _, dir, _ := pruneRig(t)
	at := time.Unix(1000, 0)
	useFakeProcs(t, map[int]fakeProc{9800803: {ppid: 1, command: "omp --resume=own-id", start: lstart(at)}})
	if code, out, errOut := runTestCLI(t, dir, "prune"); code != 0 || strings.Contains(out, "removed") {
		t.Fatalf("prune: exit %d out %q err %q", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); err != nil {
		t.Fatalf("a resumed session was removed: %v", err)
	}
}

// A folder with no harness record waits out the grace, so a start mid-flight is never pruned.
func TestPruneWaitsOutAFreshHarnesslessFolder(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	d := filepath.Join(dir, "sessions", "1")
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, "label"), "work\n")
	if code, out, _ := runTestCLI(t, dir, "prune"); code != 0 || strings.Contains(out, "would remove") {
		t.Fatalf("a fresh folder was offered for pruning: %q", out)
	}
	old := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(d, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(d, "label"), old, old); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := runTestCLI(t, dir, "prune"); code != 0 || !strings.Contains(out, "would remove") {
		t.Fatalf("an old harness-less folder was not offered: %q", out)
	}
}

// A record walkie cannot read is named and left alone.
func TestPruneReportsAnUnreadableRecord(t *testing.T) {
	_, wa, dir, _ := pruneRig(t)
	d := filepath.Join(dir, "sessions", "1")
	statedir.WriteFile(filepath.Join(d, "owner"), "{not json\n")
	code, out, errOut := runTestCLI(t, dir, "prune", "--yes")
	if code != 0 {
		t.Fatalf("prune: exit %d out %q err %q", code, out, errOut)
	}
	if !strings.Contains(out, "cannot tell") {
		t.Fatalf("the unknown record was not named: %q", out)
	}
	if len(wa.left) != 0 {
		t.Fatalf("an unreadable record left its group: %v", wa.left)
	}
	if _, err := os.Stat(d); err != nil {
		t.Fatalf("an unreadable record was removed: %v", err)
	}
}

// prune all --yes removes every session, retries the old groups and asks for the old chats.
func TestPruneAllRemovesEverySessionAndRetriesLeftovers(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	startSession(t, dir, "one")
	orphan := makeGroup(t, s, "old")
	statedir.WriteFile(filepath.Join(dir, "orphan-groups"), orphan+"\n")
	code, out, errOut := runTestCLI(t, dir, "prune", "all", "--yes")
	if code != 0 {
		t.Fatalf("prune all --yes: exit %d out %q err %q", code, out, errOut)
	}
	if !slices.Contains(wa.left, orphan) {
		t.Fatalf("the orphan group was not left: %v", wa.left)
	}
	if !strings.Contains(out, "left an old group") || !strings.Contains(out, "old chats:") {
		t.Fatalf("prune all printed %q", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); !os.IsNotExist(err) {
		t.Fatalf("the session folder stayed: %v", err)
	}
}

// clean is gone, so an old instruction fails instead of doing something else.
func TestCleanIsGone(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	if code, _, _ := runTestCLI(t, dir, "clean", "1"); code != 2 {
		t.Fatalf("clean: exit %d, want 2", code)
	}
}

// A removal acts only on the folder the scan proved dead: a start may take the number between
// the scan and the removal.
func TestPruneRemovesOnlyTheSessionItScanned(t *testing.T) {
	s, wa, dir, _ := pruneRig(t)
	d := filepath.Join(dir, "sessions", "1")
	fresh := makeGroup(t, s, "#1 fresh")
	old := lifecycle.PruneBeforeRemove
	lifecycle.PruneBeforeRemove = func(n int) {
		if n != 1 {
			return
		}
		if err := os.Rename(d, filepath.Join(dir, "sessions", ".old-1")); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(filepath.Join(d, "group"), fresh+"\n")
		statedir.WriteFile(filepath.Join(d, "harness"), "OMP\n")
	}
	t.Cleanup(func() { lifecycle.PruneBeforeRemove = old })
	code, out, errOut := runTestCLI(t, dir, "prune", "--yes")
	if code != 0 {
		t.Fatalf("prune: exit %d out %q err %q", code, out, errOut)
	}
	if !strings.Contains(out, "changed since the scan") {
		t.Fatalf("the replaced folder was not named: %q", out)
	}
	if len(wa.left) != 0 {
		t.Fatalf("a removal left the replaced folder's group: %v", wa.left)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "group")); got != fresh {
		t.Fatalf("the new session's group became %q", got)
	}
}

// A folder that vanished between the scan and the removal is skipped, not recreated or left.
func TestPruneSkipsAFolderThatVanished(t *testing.T) {
	_, wa, dir, _ := pruneRig(t)
	d := filepath.Join(dir, "sessions", "1")
	old := lifecycle.PruneBeforeRemove
	lifecycle.PruneBeforeRemove = func(n int) {
		if n == 1 {
			os.RemoveAll(d)
		}
	}
	t.Cleanup(func() { lifecycle.PruneBeforeRemove = old })
	code, out, errOut := runTestCLI(t, dir, "prune", "--yes")
	if code != 0 || !strings.Contains(out, "changed since the scan") {
		t.Fatalf("prune: exit %d out %q err %q", code, out, errOut)
	}
	if len(wa.left) != 0 {
		t.Fatalf("a vanished folder's group was left: %v", wa.left)
	}
}

// With the daemon off, the leftovers step names the daemon instead of printing an empty reason.
func TestPruneAllWithTheDaemonOffNamesIt(t *testing.T) {
	_, _, dir := newTestServer(t)
	statedir.WriteFile(filepath.Join(dir, "meow-off"), "")
	statedir.WriteFile(filepath.Join(dir, "orphan-groups"), "120363000000000099@g.us\n")
	code, out, errOut := runTestCLI(t, dir, "prune", "all", "--yes")
	if code != 1 {
		t.Fatalf("prune: exit %d out %q err %q", code, out, errOut)
	}
	if !strings.Contains(out, "prune needs the daemon") {
		t.Fatalf("the daemon was not named: %q", out)
	}
	if strings.Contains(out, "old chats: \n") || strings.HasSuffix(strings.TrimSpace(out), "old chats:") {
		t.Fatalf("an empty reason was printed: %q", out)
	}
}

// A start may take the number while prune removes its claimed folder. The number-keyed cleanup
// must not touch that session's markers or folder.
func TestPruneLeavesANewSessionOnTheNumberAlone(t *testing.T) {
	_, wa, dir, _ := pruneRig(t)
	marker := filepath.Join(dir, "codex-wake-1.queued-live")
	old := lifecycle.PruneAfterClaim
	lifecycle.PruneAfterClaim = func(n int) {
		if n != 1 {
			return
		}
		if err := os.MkdirAll(filepath.Join(dir, "sessions", "1"), 0700); err != nil {
			t.Fatal(err)
		}
		statedir.WriteFile(marker, "x")
	}
	t.Cleanup(func() { lifecycle.PruneAfterClaim = old })
	code, out, errOut := runTestCLI(t, dir, "prune", "--yes")
	if code != 0 {
		t.Fatalf("prune: exit %d out %q err %q", code, out, errOut)
	}
	if strings.Contains(out, "changed since the scan") {
		t.Fatalf("the claim was refused: %q", out)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the number-keyed cleanup touched the new session: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); err != nil {
		t.Fatalf("the new folder was removed: %v", err)
	}
	if len(wa.left) != 1 {
		t.Fatalf("the claimed session's group was not left: %v", wa.left)
	}
}

// A folder a failed removal left under a private name comes back on the next run, so its number
// and group stay reachable.
func TestPruneRestoresAFolderLeftByAFailedRemoval(t *testing.T) {
	_, wa, dir, group := pruneRig(t)
	d := filepath.Join(dir, "sessions", "1")
	claim := filepath.Join(dir, "sessions", ".prune-1-999999")
	if err := os.Rename(d, claim); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runTestCLI(t, dir, "prune", "--yes"); code != 0 || !strings.Contains(out, "removed") {
		t.Fatalf("prune: exit %d out %q err %q", code, out, errOut)
	}
	if _, err := os.Stat(d); !os.IsNotExist(err) {
		t.Fatalf("the restored folder stayed: %v", err)
	}
	if len(wa.left) != 1 || wa.left[0] != group {
		t.Fatalf("left %v, want the restored session's group", wa.left)
	}
}

// A claim whose number a start already took stays where it is; the start's folder is never
// replaced by the old one.
func TestPruneRestoreKeepsTheNumberWhenItIsTaken(t *testing.T) {
	useDeadClaimPid(t)
	_, _, dir, _ := pruneRig(t)
	d := filepath.Join(dir, "sessions", "1")
	claim := filepath.Join(dir, "sessions", ".prune-1-999999")
	if err := os.Rename(d, claim); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, "label"), "new\n")
	code, out, errOut := runTestCLI(t, dir, "prune")
	if code != 0 || !strings.Contains(out, "its folder is kept at") {
		t.Fatalf("prune: exit %d out %q err %q", code, out, errOut)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "label")); got != "new" {
		t.Fatalf("the start's folder was replaced: label %q", got)
	}
	if _, err := os.Stat(claim); err != nil {
		t.Fatalf("the claim was not kept: %v", err)
	}
}

// useDeadClaimPid makes the claim's pid read as gone on every host, not just one with a small
// pid_max.
func useDeadClaimPid(t *testing.T) {
	t.Helper()
	old := statedir.ProcessAliveFunc
	statedir.ProcessAliveFunc = func(int) bool { return false }
	t.Cleanup(func() { statedir.ProcessAliveFunc = old })
}

// A restore cut short leaves the marker and some files behind; the next run finishes it.
func TestPruneFinishesAHalfRestoredFolder(t *testing.T) {
	useDeadClaimPid(t)
	_, _, dir, _ := pruneRig(t)
	d := filepath.Join(dir, "sessions", "1")
	claim := filepath.Join(dir, "sessions", ".prune-1-999999")
	if err := os.Rename(d, claim); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, lifecycle.PruneRestoreMarker), "1")
	if err := os.Rename(filepath.Join(claim, "group"), filepath.Join(d, "group")); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTestCLI(t, dir, "prune")
	if code != 0 || !strings.Contains(out, "would remove") {
		t.Fatalf("prune: exit %d out %q err %q", code, out, errOut)
	}
	if _, err := os.Stat(claim); !os.IsNotExist(err) {
		t.Fatalf("the claim stayed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d, lifecycle.PruneRestoreMarker)); !os.IsNotExist(err) {
		t.Fatalf("the marker stayed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d, "harness")); err != nil {
		t.Fatalf("the rest of the folder never moved: %v", err)
	}
}

// A bad argument changes nothing, not even a claim a crashed run left.
func TestPruneDoesNotRestoreOnABadArgument(t *testing.T) {
	useDeadClaimPid(t)
	_, _, dir, _ := pruneRig(t)
	d := filepath.Join(dir, "sessions", "1")
	claim := filepath.Join(dir, "sessions", ".prune-1-999999")
	if err := os.Rename(d, claim); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runTestCLI(t, dir, "prune", "--bogus"); code != 2 {
		t.Fatalf("prune --bogus: exit %d, want 2", code)
	}
	if _, err := os.Stat(claim); err != nil {
		t.Fatalf("the claim was moved on a bad argument: %v", err)
	}
	if _, err := os.Stat(d); !os.IsNotExist(err) {
		t.Fatalf("a folder appeared on a bad argument: %v", err)
	}
}

// The restored folder keeps the age the claim had, so the grace still reads the real age.
func TestPruneRestoreKeepsTheFoldersAge(t *testing.T) {
	useDeadClaimPid(t)
	_, _, dir, _ := pruneRig(t)
	d := filepath.Join(dir, "sessions", "1")
	claim := filepath.Join(dir, "sessions", ".prune-1-999999")
	if err := os.Rename(d, claim); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(claim, old, old); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runTestCLI(t, dir, "prune"); code != 0 || !strings.Contains(out, "would remove") {
		t.Fatalf("prune: exit %d out %q err %q", code, out, errOut)
	}
	if st, err := os.Stat(d); err != nil || time.Since(st.ModTime()) < time.Minute {
		t.Fatalf("the restored folder looks new: %v %v", st, err)
	}
}

// A session that adopted a half-restored folder keeps its own files; the stale claim copy is
// dropped with the claim.
func TestPruneKeepsTheAdoptedFoldersFiles(t *testing.T) {
	_, _, dir, _ := pruneRig(t)
	useDeadClaimPid(t)
	d := filepath.Join(dir, "sessions", "1")
	claim := filepath.Join(dir, "sessions", ".prune-1-999999")
	if err := os.Rename(d, claim); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, lifecycle.PruneRestoreMarker), "1")
	statedir.WriteFile(filepath.Join(d, "owner"), `{"pid":9800802,"start":2000}`+"\n")
	if code, out, errOut := runTestCLI(t, dir, "prune"); code != 0 {
		t.Fatalf("prune: exit %d out %q err %q", code, out, errOut)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "owner")); got != `{"pid":9800802,"start":2000}` {
		t.Fatalf("the adopted owner became %q", got)
	}
	if _, err := os.Stat(filepath.Join(d, "harness")); err != nil {
		t.Fatalf("the claim's missing files never moved: %v", err)
	}
	if _, err := os.Stat(claim); !os.IsNotExist(err) {
		t.Fatalf("the claim stayed: %v", err)
	}
}

// When the claim cannot be read, only a placeholder this run made is removed; files a cut
// restore already moved into the folder stay.
func TestPruneKeepsMovedFilesWhenTheClaimIsGone(t *testing.T) {
	_, _, dir, _ := pruneRig(t)
	useDeadClaimPid(t)
	d := filepath.Join(dir, "sessions", "1")
	claim := filepath.Join(dir, "sessions", ".prune-1-999999")
	if err := os.Rename(d, claim); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, lifecycle.PruneRestoreMarker), "1")
	if err := os.Rename(filepath.Join(claim, "harness"), filepath.Join(d, "harness")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(claim); err != nil {
		t.Fatal(err)
	}
	// The claim is there but cannot be read as a folder, the way a vanished or corrupt claim is.
	statedir.WriteFile(claim, "not a folder")
	if code, _, _ := runTestCLI(t, dir, "prune"); code != 0 {
		t.Fatalf("prune: exit %d", code)
	}
	if _, err := os.Stat(filepath.Join(d, "harness")); err != nil {
		t.Fatalf("a moved file was deleted with the missing claim: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d, lifecycle.PruneRestoreMarker)); !os.IsNotExist(err) {
		t.Fatalf("the marker stayed: %v", err)
	}
}

// leaveHookWA runs a function in the middle of a leave, so a test can act while prune waits
// for WhatsApp.
type leaveHookWA struct {
	*fakeWA
	onLeave func(jid string)
}

func (w leaveHookWA) Leave(ctx context.Context, jid string) error {
	if w.onLeave != nil {
		w.onLeave(jid)
	}
	return w.fakeWA.Leave(ctx, jid)
}

// A writer may add an id while prune waits for a leave. That id was never tried, so it stays,
// and the ids prune left go, every copy of each.
func TestPruneKeepsIDsAddedDuringRun(t *testing.T) {
	s, wa, dir := newTestServer(t)
	gone := makeGroup(t, s, "gone")
	stays := makeGroup(t, s, "stays")
	wa.leaveErrFor = map[string]bool{stays: true}
	added := "120363000000000077@g.us"
	orphans := filepath.Join(dir, "orphan-groups")
	statedir.WriteFile(orphans, gone+"\n"+stays+"\n"+gone+"\n")
	s.wa = leaveHookWA{fakeWA: wa, onLeave: func(jid string) {
		if jid == gone {
			statedir.AppendLine(orphans, added)
		}
	}}
	serveTest(t, s, dir)
	code, out, errOut := runTestCLI(t, dir, "prune", "all", "--yes")
	if code != 1 {
		t.Fatalf("prune all --yes: exit %d, want 1 for the group that stayed (out %q err %q)", code, out, errOut)
	}
	data, err := os.ReadFile(orphans)
	if err != nil {
		t.Fatalf("orphan-groups was lost: %v", err)
	}
	if got := strings.Fields(string(data)); !slices.Equal(got, []string{stays, added}) {
		t.Fatalf("orphan-groups = %v, want only the group that stayed and the one added during the run", got)
	}
}

// A run that leaves every id empties the file, and an id added meanwhile still stands alone.
func TestPruneRemovesTheFileWhenNothingIsKept(t *testing.T) {
	s, _, dir := newTestServer(t)
	gone := makeGroup(t, s, "gone")
	orphans := filepath.Join(dir, "orphan-groups")
	statedir.WriteFile(orphans, gone+"\n")
	serveTest(t, s, dir)
	code, out, errOut := runTestCLI(t, dir, "prune", "all", "--yes")
	if code != 0 {
		t.Fatalf("prune all --yes: exit %d out %q err %q", code, out, errOut)
	}
	if _, err := os.Stat(orphans); !os.IsNotExist(err) {
		t.Fatalf("orphan-groups stayed with nothing to retry: %v", err)
	}
}

// A writer waits while another holds the orphan-groups lock, so its id is never written into a
// file the holder is about to replace.
func TestAddOrphanGroupWaitsForTheLock(t *testing.T) {
	dir := t.TempDir()
	unlock, err := workspaces.LockOrphanGroups(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- workspaces.AddOrphanGroup(dir, "a@g.us") }()
	select {
	case err := <-done:
		t.Fatalf("add finished while the lock was held: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := os.Stat(filepath.Join(dir, "orphan-groups")); !os.IsNotExist(err) {
		t.Fatalf("add wrote while the lock was held: %v", err)
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatalf("add after the lock was let go: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "orphan-groups")); string(data) != "a@g.us\n" {
		t.Fatalf("orphan-groups = %q", data)
	}
}

// prune all --yes removes the delivery folders no session owns and keeps the rest.
func TestPruneRemovesOrphanDeliveries(t *testing.T) {
	useDeadClaimPid(t)
	t.Run("removes folders with no session folder and keeps odd names", func(t *testing.T) {
		_, _, dir, _ := pruneRig(t)
		seedDelivery(t, dir, "1", "q1.json", "q1.claim", "done/q0.json")
		seedDelivery(t, dir, "9", "q2.json", "q2.claim", "done/q3.json")
		seedDelivery(t, dir, "notanumber", "keep.json")
		seedDelivery(t, dir, "07", "keep.json")
		if err := os.WriteFile(filepath.Join(dir, "delivery", "8"), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "keep.json"), []byte("{}\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "delivery", "5")); err != nil {
			t.Fatal(err)
		}
		code, out, _ := runTestCLI(t, dir, "prune", "all", "--yes")
		// The plain file named 8 is not a directory, so it is named and kept, and the run fails.
		if code != 1 || !strings.Contains(out, "delivery #8") {
			t.Fatalf("prune all --yes: exit %d out %q", code, out)
		}
		if got := deliveryNames(t, dir); !slices.Equal(got, []string{"07", "8", "notanumber"}) {
			t.Fatalf("delivery folder holds %v, want 07, 8 and notanumber", got)
		}
		if _, err := os.Stat(filepath.Join(outside, "keep.json")); err != nil {
			t.Fatalf("prune followed the link and removed what it points to: %v", err)
		}
	})

	t.Run("keeps the records of a session that still has its folder", func(t *testing.T) {
		_, wa, dir, _ := pruneRig(t)
		wa.leaveErr = true
		seedDelivery(t, dir, "1", "q1.json", "q1.claim", "done/q0.json")
		seedDelivery(t, dir, "9", "q2.json")
		code, _, _ := runTestCLI(t, dir, "prune", "all", "--yes")
		if code != 1 {
			t.Fatalf("prune all --yes with a failed leave: exit %d, want 1", code)
		}
		if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); err != nil {
			t.Fatalf("the session folder should have been restored: %v", err)
		}
		if got := deliveryNames(t, dir); !slices.Equal(got, []string{"1"}) {
			t.Fatalf("delivery folder holds %v, want only 1", got)
		}
		if _, err := os.Stat(filepath.Join(dir, "delivery", "1", "done", "q0.json")); err != nil {
			t.Fatalf("the kept session lost a record: %v", err)
		}
	})

	t.Run("removes the folder of a session it just removed", func(t *testing.T) {
		_, _, dir, _ := pruneRig(t)
		seedDelivery(t, dir, "1", "q1.json", "done/q0.json")
		if code, out, errOut := runTestCLI(t, dir, "prune", "all", "--yes"); code != 0 {
			t.Fatalf("prune all --yes: exit %d out %q err %q", code, out, errOut)
		}
		if _, err := os.Stat(filepath.Join(dir, "delivery")); err != nil {
			t.Fatal(err)
		}
		if got := deliveryNames(t, dir); len(got) != 0 {
			t.Fatalf("delivery folder holds %v, want nothing", got)
		}
	})

	t.Run("a listing and a plain prune --yes leave delivery alone", func(t *testing.T) {
		_, _, dir, _ := pruneRig(t)
		seedDelivery(t, dir, "9", "q2.json")
		for _, args := range [][]string{{"prune"}, {"prune", "--yes"}, {"prune", "all"}} {
			runTestCLI(t, dir, args...)
		}
		if got := deliveryNames(t, dir); !slices.Equal(got, []string{"9"}) {
			t.Fatalf("delivery folder holds %v, want 9", got)
		}
	})
}

// scopedPruneRig has two dead sessions: #2 in workspace acta and #3 in blog, plus an orphan
// group and a stale claim, which belong to the whole machine. The caller is acta's dispatcher.
func scopedPruneRig(t *testing.T) (*fakeWA, string, workspaces.Workspace, string) {
	t.Helper()
	clearCallerEnv(t)
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	useFakeProcs(t, nil)
	a, b := savedWorkspace(t, dir, "acta"), savedWorkspace(t, dir, "blog")
	for n, ws := range map[string]string{"2": a.ID, "3": b.ID} {
		d := filepath.Join(dir, "sessions", n)
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{
			"group":           makeGroup(t, s, "#"+n+" work") + "\n",
			"harness":         "OMP\n",
			"harness-id":      "dead-" + n + "\n",
			"owner":           `{"pid":9800801,"start":1000}` + "\n",
			workspaces.File:   ws + "\n",
			statedir.RoleFile: "worker\n",
		} {
			statedir.WriteFile(filepath.Join(d, name), body)
		}
		clienv.TouchSeen(d)
	}
	orphan := makeGroup(t, s, "old")
	statedir.WriteFile(filepath.Join(dir, "orphan-groups"), orphan+"\n")
	t.Setenv("WALKIE_ROLE", "dispatcher")
	t.Setenv("WALKIE_WORKSPACE", a.ID)
	return wa, dir, a, orphan
}

func TestAScopedPruneStaysInItsWorkspace(t *testing.T) {
	for _, args := range [][]string{{"prune", "--yes"}, {"prune", "all", "--yes"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			wa, dir, _, orphan := scopedPruneRig(t)
			code, out, errOut := runTestCLI(t, dir, args...)
			if code != 0 || sessionThere(dir, 2) || !sessionThere(dir, 3) || strings.Contains(out, "#3") || strings.Contains(errOut, "#3") {
				t.Fatalf("exit %d out %q err %q", code, out, errOut)
			}
			// The orphan group belongs to the whole machine, so a scoped prune leaves it alone.
			if slices.Contains(wa.left, orphan) || strings.Contains(out, "old chats:") {
				t.Fatalf("left %v out %q", wa.left, out)
			}
		})
	}
	t.Run("the listing names only the workspace's sessions", func(t *testing.T) {
		_, dir, _, _ := scopedPruneRig(t)
		code, out, errOut := runTestCLI(t, dir, "prune")
		if code != 0 || !strings.Contains(out, "session #2:") || strings.Contains(out, "#3") || !sessionThere(dir, 2) {
			t.Fatalf("exit %d out %q err %q", code, out, errOut)
		}
	})
	t.Run("a stale claim is left for an unscoped prune", func(t *testing.T) {
		_, dir, _, _ := scopedPruneRig(t)
		useDeadClaimPid(t)
		claim := filepath.Join(dir, "sessions", ".prune-3-999999")
		if err := os.Rename(filepath.Join(dir, "sessions", "3"), claim); err != nil {
			t.Fatal(err)
		}
		if code, out, errOut := runTestCLI(t, dir, "prune", "--yes"); code != 0 {
			t.Fatalf("exit %d out %q err %q", code, out, errOut)
		}
		if _, err := os.Stat(claim); err != nil || sessionThere(dir, 3) {
			t.Fatalf("the claim was touched: %v", err)
		}
	})
	t.Run("prune all keeps the shell's own session and says so", func(t *testing.T) {
		_, dir, _, _ := scopedPruneRig(t)
		// This shell's harness started session 2, so prune all must leave it.
		t.Setenv("WALKIE_HARNESS", "OMP")
		t.Setenv("PI_SESSION_ID", "dead-2")
		code, out, errOut := runTestCLI(t, dir, "prune", "all", "--yes")
		if code != 0 || !sessionThere(dir, 2) || strings.Count(out, "session #2 skipped: it is this shell's own session") != 1 {
			t.Fatalf("exit %d out %q err %q", code, out, errOut)
		}
	})
	t.Run("prune without all prints no skip line for the shell's own session", func(t *testing.T) {
		_, dir, _, _ := scopedPruneRig(t)
		t.Setenv("WALKIE_HARNESS", "OMP")
		t.Setenv("PI_SESSION_ID", "dead-2")
		code, out, errOut := runTestCLI(t, dir, "prune", "--yes")
		if code != 0 || strings.Contains(out, "skipped") {
			t.Fatalf("exit %d out %q err %q", code, out, errOut)
		}
	})
	t.Run("a worker's prune all is refused", func(t *testing.T) {
		wa, dir, _, _ := scopedPruneRig(t)
		t.Setenv("WALKIE_ROLE", "worker")
		code, out, errOut := runTestCLI(t, dir, "prune", "all", "--yes")
		if code != 2 || !strings.Contains(errOut, "walkie prune all: a worker may not act on its whole workspace; name the session.") || !sessionThere(dir, 2) || len(wa.left) != 0 {
			t.Fatalf("exit %d out %q err %q left %v", code, out, errOut, wa.left)
		}
	})
	t.Run("an unscoped prune all keeps today's reach", func(t *testing.T) {
		wa, dir, _, orphan := scopedPruneRig(t)
		clearCallerEnv(t)
		if code, out, errOut := runTestCLI(t, dir, "prune", "all", "--yes"); code != 0 || sessionThere(dir, 2) || sessionThere(dir, 3) || !slices.Contains(wa.left, orphan) || strings.Contains(out, "skipped") {
			t.Fatalf("exit %d out %q err %q left %v", code, out, errOut, wa.left)
		}
	})
}

// An old id can still name a group that is live again: a session saved it, or a pending record
// waits for its agent there. prune drops such an id and never leaves the group. A pending folder
// nobody can read proves nothing, so that id stays and nothing is left.
func TestPruneLeftoversKeepsAGroupASessionOrAPendingRecordNames(t *testing.T) {
	cases := []struct {
		name     string
		prepare  func(t *testing.T, dir, g string)
		wantLine string
		wantGone bool
		wantCode int
	}{
		{
			name: "a session's group file names it",
			prepare: func(t *testing.T, dir, g string) {
				if err := os.MkdirAll(statedir.SessionDir(dir, 3), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 3), "group"), g+"\n"); err != nil {
					t.Fatal(err)
				}
			},
			wantLine: "old group %s is the group of a session; dropped from the old groups",
			wantGone: true,
		},
		{
			name: "a pending record names it",
			prepare: func(t *testing.T, dir, g string) {
				if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: g, Workspace: parkTestWorkspace}); err != nil {
					t.Fatal(err)
				}
			},
			wantLine: "old group %s waits for its agent; dropped from the old groups",
			wantGone: true,
		},
		{
			name: "the pending records cannot be read",
			prepare: func(t *testing.T, dir, g string) {
				if err := os.WriteFile(filepath.Join(dir, "pending-groups"), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantLine: "old group %s: NOT LEFT: cannot read the pending groups",
			wantCode: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir := newTestServer(t)
			serveTest(t, s, dir)
			g := makeGroup(t, s, "#3 live")
			tc.prepare(t, dir, g)
			statedir.WriteFile(filepath.Join(dir, "orphan-groups"), g+"\n")
			c := newCLI(dir)
			var out strings.Builder
			c.Out = &out
			code := lifecycle.PruneLeftovers(&c.Env, context.Background())
			if code != tc.wantCode || !strings.Contains(out.String(), fmt.Sprintf(tc.wantLine, g)) {
				t.Fatalf("exit %d, printed %q, want exit %d and %q", code, out.String(), tc.wantCode, fmt.Sprintf(tc.wantLine, g))
			}
			if gone := !slices.Contains(orphanIDs(dir), g); gone != tc.wantGone {
				t.Fatalf("id gone from orphan-groups = %v, want %v", gone, tc.wantGone)
			}
			if len(wa.left) != 0 {
				t.Fatalf("a live group was left: %v", wa.left)
			}
		})
	}
}

// An id in orphan-groups that can never be left must not make every later prune fail.
func TestPruneDropsAnOldGroupIDItCanNeverLeave(t *testing.T) {
	cases := []struct {
		name     string
		prepare  func(t *testing.T, s *server, wa *fakeWA, dir string) string
		wantLine string
		wantGone bool // the id leaves orphan-groups
		wantCode int
	}{
		{
			name: "a parked group is dropped and never left",
			prepare: func(t *testing.T, s *server, wa *fakeWA, dir string) string {
				g := makeGroup(t, s, "#7 parked")
				if r := s.handle(wire.Request{Cmd: "park", To: g}); !r.OK {
					t.Fatalf("park: %+v", r)
				}
				return g
			},
			wantLine: "is parked for a later session; dropped from the old groups",
			wantGone: true,
		},
		{
			name: "a group a start has claimed is dropped and never left",
			prepare: func(t *testing.T, s *server, wa *fakeWA, dir string) string {
				g := makeGroup(t, s, "#7 parked")
				if r := s.handle(wire.Request{Cmd: "park", To: g}); !r.OK {
					t.Fatalf("park: %+v", r)
				}
				if r := s.handle(wire.Request{Cmd: "takeparked"}); !r.OK || r.ID != g {
					t.Fatalf("take: %+v", r)
				}
				return g
			},
			wantLine: "is taken by a starting session; dropped from the old groups",
			wantGone: true,
		},
		{
			name: "a group walkie never made is dropped",
			prepare: func(t *testing.T, s *server, wa *fakeWA, dir string) string {
				return "120363000000000099@g.us"
			},
			wantLine: "is not a group walkie made; dropped from the old groups",
			wantGone: true,
		},
		{
			name: "a leave WhatsApp did not answer stays for the next run",
			prepare: func(t *testing.T, s *server, wa *fakeWA, dir string) string {
				g := makeGroup(t, s, "#7 old")
				wa.leaveErrFor = map[string]bool{g: true}
				return g
			},
			wantLine: "NOT LEFT",
			wantCode: 1,
		},
		{
			name: "an unreadable parked list keeps the id and leaves nothing",
			prepare: func(t *testing.T, s *server, wa *fakeWA, dir string) string {
				g := makeGroup(t, s, "#7 old")
				breakParkedList(t, dir)
				return g
			},
			wantLine: "NOT LEFT",
			wantCode: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir := newTestServer(t)
			serveTest(t, s, dir)
			id := tc.prepare(t, s, wa, dir)
			statedir.WriteFile(filepath.Join(dir, "orphan-groups"), id+"\n")
			// Two runs: the bug was a list that never got shorter.
			for run := 1; run <= 2; run++ {
				code, out, errOut := runTestCLI(t, dir, "prune", "all", "--yes")
				wantCode, wantLine := tc.wantCode, tc.wantLine
				if tc.wantGone && run == 2 {
					wantLine = ""
				}
				if code != wantCode {
					t.Fatalf("run %d: exit %d, want %d: out %q err %q", run, code, wantCode, out, errOut)
				}
				if wantLine != "" && !strings.Contains(out, wantLine) {
					t.Fatalf("run %d: printed %q, want a line with %q", run, out, wantLine)
				}
				if run == 2 && tc.wantGone && strings.Contains(out, id) {
					t.Fatalf("run 2 still names the dropped id: %q", out)
				}
				if gone := !slices.Contains(orphanIDs(dir), id); gone != tc.wantGone {
					t.Fatalf("run %d: id gone from orphan-groups = %v, want %v", run, gone, tc.wantGone)
				}
				if len(wa.left) != 0 {
					t.Fatalf("run %d: a group was left: %v", run, wa.left)
				}
			}
		})
	}
}
