package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// idFromKey is the id an older build gave a folder spelled as key, before the key kept the
// case the disk stores.
func idFromKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "ws_" + hex.EncodeToString(sum[:8])
}

// mergeRig is a state folder and one project folder named "Bati" on disk. It skips on a volume
// that tells case apart, since there two spellings are two folders and nothing must merge.
func mergeRig(t *testing.T) (state, project, lower, mixed, key string) {
	t.Helper()
	state = t.TempDir()
	project = filepath.Join(fsPath(t, t.TempDir()), "Bati")
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatal(err)
	}
	lower = filepath.Join(filepath.Dir(project), "bati")
	mixed = filepath.Join(filepath.Dir(project), "BATI")
	if _, err := os.Stat(lower); err != nil {
		t.Skip("this volume tells case apart")
	}
	w, err := workspaces.For(project)
	if err != nil {
		t.Fatal(err)
	}
	return state, project, lower, mixed, w.ID
}

// putMergeRecord saves a record the way an older build did: its id hashed from the spelling it was
// started in. The file time is set, so "newest" is decided by the test.
func putMergeRecord(t *testing.T, state string, w workspaces.Workspace, made time.Time) string {
	t.Helper()
	if err := workspaces.SaveIn(state, w); err != nil {
		t.Fatal(err)
	}
	path, _ := workspaces.PathIn(state, w.ID)
	if err := os.Chtimes(path, made, made); err != nil {
		t.Fatal(err)
	}
	return path
}

func recordIDs(t *testing.T, state string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(state, workspaces.DirName))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".json"); ok {
			ids = append(ids, id)
		}
	}
	return ids
}

// backupHolds says the one backup folder of reason holds rel with exactly want.
func backupHolds(t *testing.T, state, reason, rel, want string) {
	t.Helper()
	dirs, _ := filepath.Glob(filepath.Join(state, "backup-*-"+reason))
	if len(dirs) != 1 {
		t.Fatalf("backup folders %v, want one for %s", dirs, reason)
	}
	got, err := os.ReadFile(filepath.Join(dirs[0], rel))
	if err != nil {
		t.Fatalf("backup of %s: %v", rel, err)
	}
	if string(got) != want {
		t.Fatalf("backup of %s holds %q, want %q", rel, got, want)
	}
}

func TestMergeWorkspacesKeepsOneRecord(t *testing.T) {
	old := time.Now().Add(-2 * time.Hour)
	newer := time.Now().Add(-time.Hour)

	t.Run("joined community wins and the rest moves to it", func(t *testing.T) {
		state, project, lower, mixed, key := mergeRig(t)
		a := workspaces.Workspace{ID: idFromKey(lower), Root: lower, Name: "bati", Kind: "dir", Community: "c1@g.us", Announcement: "a1@g.us",
			Groups: []string{"g1@g.us", "g2@g.us"}, GroupsMade: map[string]int64{"g1@g.us": 5},
			Workers: []workspaces.WorkerEntry{{Launch: "w1", Session: 4}}}
		b := workspaces.Workspace{ID: idFromKey(mixed), Root: mixed, Name: "BATI", Kind: "dir", Community: "c2@g.us", Announcement: "a2@g.us",
			Groups: []string{"g2@g.us", "g3@g.us"}, GroupsMade: map[string]int64{"g3@g.us": 7},
			Workers: []workspaces.WorkerEntry{{Launch: "w1", Session: 4}, {Launch: "w2", Session: 5}}}
		aPath := putMergeRecord(t, state, a, old)
		bPath := putMergeRecord(t, state, b, newer)
		aBytes, _ := os.ReadFile(aPath)
		bBytes, _ := os.ReadFile(bPath)
		bindSession(t, state, "5", b.ID)
		bound := filepath.Join(statedir.SessionDir(state, 5), workspaces.File)

		wsops.MergeWorkspaces(state, map[string]string{"c1@g.us": "bati"})

		if ids := recordIDs(t, state); !slices.Equal(ids, []string{key}) {
			t.Fatalf("records %v, want only %s", ids, key)
		}
		got, err := workspaces.LoadIn(state, key)
		if err != nil {
			t.Fatal(err)
		}
		if got.Community != "c1@g.us" || got.Announcement != "a1@g.us" || got.Name != "bati" || got.Root != project {
			t.Fatalf("winner %+v, want the record whose community is joined, rooted at %s", got, project)
		}
		if !slices.Equal(got.Groups, []string{"g1@g.us", "g2@g.us", "g3@g.us"}) {
			t.Fatalf("groups %v, want the union with no duplicate", got.Groups)
		}
		if got.GroupsMade["g1@g.us"] != 5 || got.GroupsMade["g3@g.us"] != 7 {
			t.Fatalf("groups made %v, want both", got.GroupsMade)
		}
		if len(got.Workers) != 2 || got.Workers[0].Launch != "w1" || got.Workers[1].Launch != "w2" {
			t.Fatalf("workers %+v, want w1 and w2 once each", got.Workers)
		}
		if data, _ := os.ReadFile(bound); strings.TrimSpace(string(data)) != key {
			t.Fatalf("session 5 bound to %q, want %s", data, key)
		}
		rel := func(p string) string { r, _ := filepath.Rel(state, p); return r }
		backupHolds(t, state, "merge", rel(aPath), string(aBytes))
		backupHolds(t, state, "merge", rel(bPath), string(bBytes))
		backupHolds(t, state, "merge", rel(bound), b.ID+"\n")
	})

	t.Run("with no trusted list the one with sessions wins", func(t *testing.T) {
		state, _, lower, mixed, key := mergeRig(t)
		a := workspaces.Workspace{ID: idFromKey(lower), Root: lower, Name: "bati", Kind: "dir"}
		b := workspaces.Workspace{ID: idFromKey(mixed), Root: mixed, Name: "BATI", Kind: "dir", Community: "c2@g.us", Announcement: "a2@g.us"}
		putMergeRecord(t, state, a, old)
		putMergeRecord(t, state, b, newer)
		bindSession(t, state, "3", a.ID)

		logged := captureStderr(t, func() { wsops.MergeWorkspaces(state, nil) })

		// The user must be able to see why the joined community did not decide the winner.
		if strings.Count(logged, "joined-community rule") != 1 || !strings.Contains(logged, "the joined groups list is empty") {
			t.Fatalf("log %q, want one line saying the community rule was skipped and why", logged)
		}

		got, err := workspaces.LoadIn(state, key)
		if err != nil {
			t.Fatal(err)
		}
		// The winner had no community, so the loser's fills it instead of being lost.
		if got.Name != "bati" || got.Community != "c2@g.us" || got.Announcement != "a2@g.us" {
			t.Fatalf("winner %+v, want the record with sessions, filled with the other community", got)
		}
	})

	t.Run("with no sessions the newest wins", func(t *testing.T) {
		state, _, lower, mixed, key := mergeRig(t)
		putMergeRecord(t, state, workspaces.Workspace{ID: idFromKey(lower), Root: lower, Name: "bati", Kind: "dir"}, old)
		putMergeRecord(t, state, workspaces.Workspace{ID: idFromKey(mixed), Root: mixed, Name: "BATI", Kind: "dir"}, newer)

		wsops.MergeWorkspaces(state, map[string]string{"elsewhere@g.us": "x"})

		got, err := workspaces.LoadIn(state, key)
		if err != nil {
			t.Fatal(err)
		}
		if got.Name != "BATI" {
			t.Fatalf("winner %q, want the newest record", got.Name)
		}
	})

	t.Run("a single record moves to its folded id with its own files", func(t *testing.T) {
		state, _, lower, _, key := mergeRig(t)
		id := idFromKey(lower)
		putMergeRecord(t, state, workspaces.Workspace{ID: id, Root: lower, Name: "bati", Kind: "dir"}, old)
		place, _ := terminals.PlacePathIn(state, id)
		space, _ := terminals.RexSpacePath(state, id)
		icon := whatsapp.CommunityIconPath(state, id)
		for path, body := range map[string]string{
			place: `{"workspace":"` + id + `","backend":"tmux","container":"walkie-1"}`,
			space: `{"workspace":"` + id + `","session":"s1"}`,
			icon:  `{"community":"c1@g.us","picture":"color"}`,
		} {
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}

		wsops.MergeWorkspaces(state, nil)

		if ids := recordIDs(t, state); !slices.Equal(ids, []string{key}) {
			t.Fatalf("records %v, want only %s", ids, key)
		}
		for _, oldPath := range []string{place, space, icon} {
			if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
				t.Fatalf("%s is still there", oldPath)
			}
		}
		newPlace, _ := terminals.PlacePathIn(state, key)
		newSpace, _ := terminals.RexSpacePath(state, key)
		for _, path := range []string{newPlace, newSpace} {
			var rec map[string]any
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &rec); err != nil || rec["workspace"] != key {
				t.Fatalf("%s holds %s, want workspace %s", path, data, key)
			}
		}
		if data, err := os.ReadFile(whatsapp.CommunityIconPath(state, key)); err != nil || !strings.Contains(string(data), "c1@g.us") {
			t.Fatalf("icon record %q (%v), want the old one moved", data, err)
		}
		rel, _ := filepath.Rel(state, place)
		backupHolds(t, state, "merge", rel, `{"workspace":"`+id+`","backend":"tmux","container":"walkie-1"}`)
	})

	t.Run("saved files that name the old id follow it", func(t *testing.T) {
		state, _, lower, _, key := mergeRig(t)
		id := idFromKey(lower)
		putMergeRecord(t, state, workspaces.Workspace{ID: id, Root: lower, Name: "bati", Kind: "dir"}, old)
		guard := filepath.Join(state, "group-create", "acc.json")
		pending, _ := chatgroups.PendingGroupPath(state, "12345@g.us")
		native := harnessrt.NativeRegistrationPath(state, id, "Claude Code")
		other := filepath.Join(state, "group-create", "other.json")
		bodies := map[string]string{
			guard:   `{"phase":"created","workspace":"` + id + `"}`,
			pending: `{"group":"12345@g.us","workspace":"` + id + `"}`,
			native:  `{"workspace":"` + id + `","harness":"Claude Code"}`,
			other:   `{"phase":"created","workspace":"ws_abababababababab"}`,
		}
		for path, body := range bodies {
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}

		wsops.MergeWorkspaces(state, nil)

		for _, path := range []string{guard, pending, harnessrt.NativeRegistrationPath(state, key, "Claude Code")} {
			var rec map[string]any
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &rec); err != nil || rec["workspace"] != key {
				t.Fatalf("%s holds %s, want workspace %s", path, data, key)
			}
		}
		if _, err := os.Stat(native); !os.IsNotExist(err) {
			t.Fatalf("the native record under the old id is still there: %v", err)
		}
		if data, _ := os.ReadFile(other); string(data) != bodies[other] {
			t.Fatalf("a file of another workspace changed: %s", data)
		}
		rel, _ := filepath.Rel(state, guard)
		backupHolds(t, state, "merge", rel, bodies[guard])
	})

	t.Run("an unreadable record changes nothing", func(t *testing.T) {
		state, _, lower, mixed, _ := mergeRig(t)
		putMergeRecord(t, state, workspaces.Workspace{ID: idFromKey(lower), Root: lower, Name: "bati", Kind: "dir"}, old)
		putMergeRecord(t, state, workspaces.Workspace{ID: idFromKey(mixed), Root: mixed, Name: "BATI", Kind: "dir"}, newer)
		broken := filepath.Join(state, workspaces.DirName, "ws_abababababababab.json")
		if err := os.WriteFile(broken, []byte("{not json"), 0600); err != nil {
			t.Fatal(err)
		}
		before := stateFiles(t, state)

		logged := captureStderr(t, func() { wsops.MergeWorkspaces(state, nil) })

		if after := stateFiles(t, state); !maps.Equal(before, after) {
			t.Fatalf("files changed:\nbefore %v\nafter  %v", before, after)
		}
		if lines := strings.Count(strings.TrimSpace(logged), "\n") + 1; logged == "" || lines != 1 {
			t.Fatalf("log %q, want one line", logged)
		}
	})

	t.Run("a record whose folder is gone stays as it is", func(t *testing.T) {
		state := t.TempDir()
		gone := filepath.Join(t.TempDir(), "gone")
		putMergeRecord(t, state, workspaces.Workspace{ID: idFromKey(gone), Root: gone, Name: "gone", Kind: "dir"}, old)
		before := stateFiles(t, state)

		logged := captureStderr(t, func() { wsops.MergeWorkspaces(state, nil) })

		if after := stateFiles(t, state); !maps.Equal(before, after) {
			t.Fatalf("files changed:\nbefore %v\nafter  %v", before, after)
		}
		if !strings.Contains(logged, idFromKey(gone)) || strings.Count(strings.TrimSpace(logged), "\n") != 0 {
			t.Fatalf("log %q, want one line naming the record", logged)
		}
	})

	t.Run("a git record stays as it is when git fails", func(t *testing.T) {
		state := t.TempDir()
		repo := fsPath(t, t.TempDir())
		gitRepo(t, repo)
		w, err := workspaces.For(repo)
		if err != nil {
			t.Fatal(err)
		}
		if w.Kind != "git" {
			t.Fatalf("kind %q, want git", w.Kind)
		}
		w.Community = "c1@g.us"
		putMergeRecord(t, state, w, old)
		before := stateFiles(t, state)
		// With no git to ask, the folder looks like a plain folder and gets another id.
		t.Setenv("PATH", "/nonexistent")

		logged := captureStderr(t, func() { wsops.MergeWorkspaces(state, nil) })

		if after := stateFiles(t, state); !maps.Equal(before, after) {
			t.Fatalf("files changed:\nbefore %v\nafter  %v", before, after)
		}
		if !strings.Contains(logged, w.ID) || strings.Count(strings.TrimSpace(logged), "\n") != 0 {
			t.Fatalf("log %q, want one line naming the record", logged)
		}
	})

	t.Run("a connect merges with the joined list", func(t *testing.T) {
		s, wa, state := newTestServer(t)
		_, _, lower, mixed, key := mergeRig(t)
		putMergeRecord(t, state, workspaces.Workspace{ID: idFromKey(lower), Root: lower, Name: "bati", Kind: "dir", Community: "c1@g.us"}, old)
		putMergeRecord(t, state, workspaces.Workspace{ID: idFromKey(mixed), Root: mixed, Name: "BATI", Kind: "dir"}, newer)
		wa.joined = map[string]string{"c1@g.us": "bati"}

		wsops.AfterConnect(s.wa, s.dir)

		got, err := workspaces.LoadIn(state, key)
		if err != nil {
			t.Fatal(err)
		}
		if got.Name != "bati" {
			t.Fatalf("winner %q, want the record whose community the fake WhatsApp lists", got.Name)
		}
	})

	t.Run("a second run changes nothing", func(t *testing.T) {
		state, _, lower, mixed, _ := mergeRig(t)
		putMergeRecord(t, state, workspaces.Workspace{ID: idFromKey(lower), Root: lower, Name: "bati", Kind: "dir"}, old)
		putMergeRecord(t, state, workspaces.Workspace{ID: idFromKey(mixed), Root: mixed, Name: "BATI", Kind: "dir"}, newer)
		bindSession(t, state, "2", idFromKey(mixed))
		wsops.MergeWorkspaces(state, nil)
		before := stateFiles(t, state)

		wsops.MergeWorkspaces(state, nil)

		if after := stateFiles(t, state); !maps.Equal(before, after) {
			t.Fatalf("second run changed files:\nbefore %v\nafter  %v", before, after)
		}
	})
}
