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

	// A group walkie records itself carries its time, so it is handed to prune too.
	const fresh = "120363000000000066@g.us"
	if err := workspaces.AddWorkspaceGroup(dir, id, fresh); err != nil {
		t.Fatal(err)
	}
	// A group recorded again keeps its first time, so it is not young again.
	made := platform.LeaseNow()
	platform.LeaseNow = func() time.Time { return made.Add(5 * time.Minute) }
	if err := workspaces.AddWorkspaceGroup(dir, id, fresh); err != nil {
		t.Fatal(err)
	}
	platform.LeaseNow = func() time.Time { return made.Add(11 * time.Minute) }
	if err := wsops.SweepStrandedGroups(dir, id, &out); err != nil {
		t.Fatal(err)
	}
	if got := orphanGroupsIn(t, dir); !slices.Contains(got, fresh) {
		t.Fatalf("orphan-groups %q, want the recorded group %s", got, fresh)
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

// A group a pending record or a claim names waits for its agent, so the sweep never hands it to
// prune. A file nobody can read cannot say which groups are safe, so the sweep moves nothing.
func TestStrandedSweepSkipsAPendingGroup(t *testing.T) {
	const id = "ws_ab12cd34ef56aa04"
	claim := func(t *testing.T, dir string, now time.Time) {
		t.Helper()
		c := workspaces.ParkedClaim{ParkedGroup: workspaces.ParkedGroup{ID: strandedOld, Number: 1, Parked: now.Add(-time.Hour)}, Claimed: now.Add(-11 * time.Minute)}
		if err := parking.SaveClaims(dir, []workspaces.ParkedClaim{c}); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		set    func(t *testing.T, dir string, now time.Time)
		broken bool
	}{
		"a pending record": {set: func(t *testing.T, dir string, _ time.Time) {
			if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: strandedOld, Workspace: id}); err != nil {
				t.Fatal(err)
			}
		}},
		"unreadable pending records": {set: func(t *testing.T, dir string, _ time.Time) {
			if err := os.WriteFile(filepath.Join(dir, "pending-groups"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, broken: true},
		"a claim": {set: claim},
		"an unreadable claims file": {set: func(t *testing.T, dir string, now time.Time) {
			claim(t, dir, now)
			if err := os.WriteFile(filepath.Join(dir, workspaces.ParkedClaimsFile), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, broken: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir, now := strandedRig(t, id)
			tc.set(t, dir, now)
			var out strings.Builder
			err := wsops.SweepStrandedGroups(dir, id, &out)
			if tc.broken != (err != nil) {
				t.Fatalf("sweep error %v, want one: %v", err, tc.broken)
			}
			w, err := workspaces.LoadIn(dir, id)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(w.Groups, strandedOld) || len(orphanGroupsIn(t, dir)) != 0 || out.Len() != 0 {
				t.Fatalf("groups %q, orphan-groups %q, output %q", w.Groups, orphanGroupsIn(t, dir), out.String())
			}
		})
	}
}
