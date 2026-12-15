package app

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/parking"
	"walkie/internal/platform"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

const (
	strandedOld  = "120363000000000501@g.us"
	strandedNew  = "120363000000000502@g.us"
	strandedUsed = "120363000000000503@g.us"
	strandedAnn  = "120363000000000504@g.us"
	strandedBare = "120363000000000505@g.us"
)

// strandedRig saves a workspace whose groups cover every shape the sweep must judge, with the
// clock set to a fixed moment.
func strandedRig(t *testing.T, id string) (string, time.Time) {
	t.Helper()
	dir := t.TempDir()
	now := time.Unix(1_800_000_000, 0)
	oldNow := platform.LeaseNow
	platform.LeaseNow = func() time.Time { return now }
	t.Cleanup(func() { platform.LeaseNow = oldNow })
	w := workspaces.Workspace{
		ID:           id,
		Root:         "/repo",
		Name:         "repo",
		Kind:         "git",
		Announcement: strandedAnn,
		Groups:       []string{strandedOld, strandedNew, strandedUsed, strandedAnn, strandedBare},
		GroupsMade: map[string]int64{
			strandedOld:  now.Add(-11 * time.Minute).Unix(),
			strandedNew:  now.Add(-5 * time.Minute).Unix(),
			strandedUsed: now.Add(-11 * time.Minute).Unix(),
			strandedAnn:  now.Add(-11 * time.Minute).Unix(),
		},
	}
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	session := filepath.Join(dir, "sessions", "1")
	if err := os.MkdirAll(session, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(session, "group"), []byte(strandedUsed+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, now
}

func orphanGroupsIn(t *testing.T, dir string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "orphan-groups"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(data))
}

// Only the group made 11 minutes ago that no session names is handed to prune. A young group, a
// group a session uses, the Announcement and a group with no time all stay.
func TestStrandedGroupGoesToOrphanGroupsAndTheRestStay(t *testing.T) {
	const id = "ws_ab12cd34ef56aa01"
	dir, _ := strandedRig(t, id)
	var out strings.Builder
	if err := wsops.SweepStrandedGroups(dir, id, &out); err != nil {
		t.Fatal(err)
	}
	w, err := workspaces.LoadIn(dir, id)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{strandedNew, strandedUsed, strandedAnn, strandedBare}; !slices.Equal(w.Groups, want) {
		t.Fatalf("groups %q, want %q", w.Groups, want)
	}
	if _, ok := w.GroupsMade[strandedOld]; ok {
		t.Fatalf("the stranded group kept its time: %v", w.GroupsMade)
	}
	if got := orphanGroupsIn(t, dir); !slices.Equal(got, []string{strandedOld}) {
		t.Fatalf("orphan-groups %q, want only the stranded group", got)
	}
	if !strings.Contains(out.String(), strandedOld) || strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("output %q, want one line naming the stranded group", out.String())
	}

	// A second sweep finds nothing new, so the group is not written twice.
	out.Reset()
	if err := wsops.SweepStrandedGroups(dir, id, &out); err != nil {
		t.Fatal(err)
	}
	if got := orphanGroupsIn(t, dir); len(got) != 1 || out.Len() != 0 {
		t.Fatalf("second sweep: orphan-groups %q, output %q", got, out.String())
	}
}

// A record written before GroupsMade existed has no times, so nothing in it is stranded, and it
// saves back with its groups as they were.
func TestOldRecordWithNoGroupsMadeIsLeftAlone(t *testing.T) {
	const id = "ws_ab12cd34ef56aa02"
	dir := t.TempDir()
	path, err := workspaces.PathIn(dir, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	old := `{"id":"` + id + `","root":"/repo","name":"repo","kind":"git","groups":["` + strandedOld + `"]}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := wsops.SweepStrandedGroups(dir, id, &out); err != nil {
		t.Fatal(err)
	}
	w, err := workspaces.LoadIn(dir, id)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.Groups, []string{strandedOld}) || len(w.GroupsMade) != 0 || out.Len() != 0 {
		t.Fatalf("old record changed: groups %q, made %v, output %q", w.Groups, w.GroupsMade, out.String())
	}
	if got := orphanGroupsIn(t, dir); len(got) != 0 {
		t.Fatalf("orphan-groups %q, want none", got)
	}
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "groups_made") {
		t.Fatalf("an old record gained a groups_made field: %s", data)
	}
}

// Recording a new worker group stamps the time it was made, so a later sweep can tell a start
// that died from one still running.
func TestAddWorkspaceGroupStampsWhenTheGroupWasMade(t *testing.T) {
	s, _, dir := newTestServer(t)
	const id = "ws_ab12cd34ef56aa03"
	now := time.Unix(1_800_000_000, 0)
	oldNow := platform.LeaseNow
	platform.LeaseNow = func() time.Time { return now }
	t.Cleanup(func() { platform.LeaseNow = oldNow })
	if err := workspaces.SaveIn(dir, workspaces.Workspace{ID: id, Root: "/repo", Name: "repo", Kind: "git"}); err != nil {
		t.Fatal(err)
	}
	if err := workspaces.AddWorkspaceGroup(s.dir, id, strandedNew); err != nil {
		t.Fatal(err)
	}
	w, err := workspaces.LoadIn(dir, id)
	if err != nil {
		t.Fatal(err)
	}
	if w.GroupsMade[strandedNew] != now.Unix() {
		t.Fatalf("made %v, want %d for the new group", w.GroupsMade, now.Unix())
	}
	// Recording the same group again keeps its first time.
	platform.LeaseNow = func() time.Time { return now.Add(time.Hour) }
	if err := workspaces.AddWorkspaceGroup(s.dir, id, strandedNew); err != nil {
		t.Fatal(err)
	}
	if w, _ = workspaces.LoadIn(dir, id); w.GroupsMade[strandedNew] != now.Unix() {
		t.Fatalf("made %v after a second record, want the first time kept", w.GroupsMade)
	}
}

// Both triggers run the sweep: walkie prune over every workspace, and walkie workspace status
// over the one of this folder.
func TestPruneAndWorkspaceStatusHandStrandedGroupsToPrune(t *testing.T) {
	t.Run("prune", func(t *testing.T) {
		const id = "ws_ab12cd34ef56aa04"
		dir, _ := strandedRig(t, id)
		code, out, errOut := runTestCLI(t, dir, "prune")
		if code != 0 {
			t.Fatalf("prune: exit %d (%q %q)", code, out, errOut)
		}
		if got := orphanGroupsIn(t, dir); !slices.Equal(got, []string{strandedOld}) || !strings.Contains(out, strandedOld) {
			t.Fatalf("prune: orphan-groups %q, output %q", got, out)
		}
	})
	t.Run("workspace status", func(t *testing.T) {
		enterTestRepo(t, "stranded")
		_, _, dir := workspaceCLI(t)
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		ws, err := workspaces.For(cwd)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Unix(1_800_000_000, 0)
		oldNow := platform.LeaseNow
		platform.LeaseNow = func() time.Time { return now }
		t.Cleanup(func() { platform.LeaseNow = oldNow })
		ws.Groups = []string{strandedOld, strandedNew}
		ws.GroupsMade = map[string]int64{strandedOld: now.Add(-11 * time.Minute).Unix(), strandedNew: now.Unix()}
		if err := workspaces.SaveIn(dir, ws); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := runTestCLI(t, dir, "workspace", "status")
		if code != 0 {
			t.Fatalf("status: exit %d (%q %q)", code, out, errOut)
		}
		if got := orphanGroupsIn(t, dir); !slices.Equal(got, []string{strandedOld}) {
			t.Fatalf("status: orphan-groups %q, output %q", got, out)
		}
	})
}

// A group a start took from the parked list is on its way to a session, so the sweep never
// hands it to prune. A claim file nobody can read cannot say which groups are safe, so the
// sweep moves nothing.
func TestStrandedSweepSkipsAClaimedGroup(t *testing.T) {
	for _, broken := range []bool{false, true} {
		const id = "ws_ab12cd34ef56aa04"
		dir, now := strandedRig(t, id)
		claim := workspaces.ParkedClaim{ParkedGroup: workspaces.ParkedGroup{ID: strandedOld, Number: 1, Parked: now.Add(-time.Hour)}, Claimed: now.Add(-11 * time.Minute)}
		if err := parking.SaveClaims(dir, []workspaces.ParkedClaim{claim}); err != nil {
			t.Fatal(err)
		}
		if broken {
			if err := os.WriteFile(filepath.Join(dir, workspaces.ParkedClaimsFile), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		var out strings.Builder
		err := wsops.SweepStrandedGroups(dir, id, &out)
		if broken != (err != nil) {
			t.Fatalf("broken claims %v: sweep error %v", broken, err)
		}
		w, err := workspaces.LoadIn(dir, id)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(w.Groups, strandedOld) || len(orphanGroupsIn(t, dir)) != 0 || out.Len() != 0 {
			t.Fatalf("broken claims %v: groups %q, orphan-groups %q, output %q", broken, w.Groups, orphanGroupsIn(t, dir), out.String())
		}
	}
}

// A group a pending record names waits for its agent, so the sweep never hands it to prune.
// Pending records nobody can read cannot say which groups are safe, so the sweep moves nothing.
func TestStrandedSweepSkipsAPendingGroup(t *testing.T) {
	for _, broken := range []bool{false, true} {
		const id = "ws_ab12cd34ef56aa04"
		dir, _ := strandedRig(t, id)
		if broken {
			if err := os.WriteFile(filepath.Join(dir, "pending-groups"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		} else if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: strandedOld, Workspace: id}); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		err := wsops.SweepStrandedGroups(dir, id, &out)
		if broken != (err != nil) {
			t.Fatalf("broken pending records %v: sweep error %v", broken, err)
		}
		w, err := workspaces.LoadIn(dir, id)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(w.Groups, strandedOld) || len(orphanGroupsIn(t, dir)) != 0 || out.Len() != 0 {
			t.Fatalf("broken pending records %v: groups %q, orphan-groups %q, output %q", broken, w.Groups, orphanGroupsIn(t, dir), out.String())
		}
	}
}
