package app

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/statedir"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// fsPath is a folder with its symlinks resolved and made absolute, which is how a path is
// compared in these tests.
func fsPath(t *testing.T, path string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("resolve %s: %v", path, err)
	}
	abs, err := filepath.Abs(real)
	if err != nil {
		t.Fatalf("abs %s: %v", real, err)
	}
	return abs
}

func TestWorkspaceIdentityAndRegistry(t *testing.T) {
	base := filepath.Join(t.TempDir(), "shop-api")
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	gitRepo(t, base)

	main, err := workspaces.For(base)
	if err != nil {
		t.Fatalf("workspaces.For(root): %v", err)
	}
	if main.Name != "shop-api" {
		t.Fatalf("name %q, want shop-api", main.Name)
	}
	if !strings.HasPrefix(main.ID, "ws_") || len(main.ID) != len("ws_")+16 {
		t.Fatalf("id %q is not ws_ plus sixteen hex digits", main.ID)
	}
	if main.Root != fsPath(t, base) {
		t.Fatalf("root %q, want %q", main.Root, fsPath(t, base))
	}

	t.Run("subdirectory", func(t *testing.T) {
		sub := filepath.Join(base, "src", "deep")
		if err := os.MkdirAll(sub, 0700); err != nil {
			t.Fatal(err)
		}
		got, err := workspaces.For(sub)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID != main.ID || got.Root != main.Root {
			t.Fatalf("subdirectory %q/%q, want %q/%q", got.ID, got.Root, main.ID, main.Root)
		}
	})

	t.Run("symlink alias", func(t *testing.T) {
		alias := filepath.Join(t.TempDir(), "alias")
		if err := os.Symlink(base, alias); err != nil {
			t.Fatal(err)
		}
		got, err := workspaces.For(alias)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID != main.ID || got.Root != main.Root {
			t.Fatalf("alias %q/%q, want %q/%q", got.ID, got.Root, main.ID, main.Root)
		}
	})

	t.Run("linked worktree", func(t *testing.T) {
		wt := filepath.Join(filepath.Dir(base), "feature")
		cmd := exec.Command("git", "worktree", "add", "-q", wt, "-b", "feature")
		cmd.Dir = base
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git worktree add: %v\n%s", err, out)
		}
		got, err := workspaces.For(wt)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID != main.ID || got.Root != main.Root {
			t.Fatalf("worktree %q/%q, want %q/%q", got.ID, got.Root, main.ID, main.Root)
		}
	})

	t.Run("separate clone", func(t *testing.T) {
		clone := filepath.Join(filepath.Dir(base), "clone")
		cmd := exec.Command("git", "clone", "-q", base, clone)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git clone: %v\n%s", err, out)
		}
		got, err := workspaces.For(clone)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID == main.ID {
			t.Fatalf("clone shares the workspace id %q", main.ID)
		}
	})

	t.Run("outside git", func(t *testing.T) {
		first := filepath.Join(t.TempDir(), "a", "acme web")
		second := filepath.Join(t.TempDir(), "b", "acme web")
		for _, dir := range []string{first, second} {
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
		}
		a, err := workspaces.For(first)
		if err != nil {
			t.Fatal(err)
		}
		b, err := workspaces.For(second)
		if err != nil {
			t.Fatal(err)
		}
		if a.ID == b.ID {
			t.Fatalf("two same-named folders outside Git share %q", a.ID)
		}
		if a.Name != "acme web" {
			t.Fatalf("name %q, want acme web", a.Name)
		}
		link := filepath.Join(t.TempDir(), "shortcut")
		if err := os.Symlink(first, link); err != nil {
			t.Fatal(err)
		}
		alias, err := workspaces.For(link)
		if err != nil {
			t.Fatal(err)
		}
		if alias.ID != a.ID || alias.Root != a.Root {
			t.Fatalf("alias %q/%q, want %q/%q", alias.ID, alias.Root, a.ID, a.Root)
		}
	})

	t.Run("other case of one folder", func(t *testing.T) {
		plain := filepath.Join(t.TempDir(), "Bati")
		if err := os.MkdirAll(plain, 0700); err != nil {
			t.Fatal(err)
		}
		lower := filepath.Join(filepath.Dir(plain), "bati")
		// On a case-sensitive volume the other spelling is another folder, so there is
		// nothing to fold.
		if _, err := os.Stat(lower); err != nil {
			t.Skip("this volume tells case apart")
		}
		want, err := workspaces.For(plain)
		if err != nil {
			t.Fatal(err)
		}
		got, err := workspaces.For(lower)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID != want.ID || got.Root != want.Root {
			t.Fatalf("plain folder %q/%q, want %q/%q", got.ID, got.Root, want.ID, want.Root)
		}

		repo := filepath.Join(filepath.Dir(base), "SHOP-API", "src")
		got, err = workspaces.For(repo)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID != main.ID || got.Root != main.Root {
			t.Fatalf("git repo %q/%q, want %q/%q", got.ID, got.Root, main.ID, main.Root)
		}
	})

	t.Run("session keeps its binding", func(t *testing.T) {
		c := newCLI(t.TempDir())
		if err := os.MkdirAll(c.SessionDir(7), 0700); err != nil {
			t.Fatal(err)
		}
		bound, err := wsops.BindWorkspace(&c.Env, 7, base)
		if err != nil {
			t.Fatalf("BindWorkspace: %v", err)
		}
		if bound.ID != main.ID {
			t.Fatalf("bound %q, want %q", bound.ID, main.ID)
		}
		// A second bind from another folder keeps the first binding.
		elsewhere := filepath.Join(t.TempDir(), "other")
		if err := os.MkdirAll(elsewhere, 0700); err != nil {
			t.Fatal(err)
		}
		kept, err := wsops.BindWorkspace(&c.Env, 7, elsewhere)
		if err != nil {
			t.Fatalf("BindWorkspace again: %v", err)
		}
		if kept.ID != main.ID {
			t.Fatalf("cwd change moved the session to %q", kept.ID)
		}
	})

	t.Run("malformed ids", func(t *testing.T) {
		c := newCLI(t.TempDir())
		for _, id := range []string{"", "ws_", "ws_ab12cd34ef56AB78", "ws_ab12cd34ef56ab7", "ws_ab12cd34ef56ab789", "../../etc/passwd", "ws_../../x", "ws/ab12cd34ef56ab78"} {
			if _, err := wsops.WorkspacePath(&c.Env, id); err == nil {
				t.Fatalf("id %q was accepted", id)
			}
		}
		good := "ws_ab12cd34ef56ab78"
		path, err := wsops.WorkspacePath(&c.Env, good)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(path, c.Dir+string(filepath.Separator)) {
			t.Fatalf("path %q escapes %q", path, c.Dir)
		}
	})

	t.Run("corrupt record keeps a valid binding", func(t *testing.T) {
		c := newCLI(t.TempDir())
		if err := os.MkdirAll(c.SessionDir(3), 0700); err != nil {
			t.Fatal(err)
		}
		bound, err := wsops.BindWorkspace(&c.Env, 3, base)
		if err != nil {
			t.Fatal(err)
		}
		bad, err := wsops.WorkspacePath(&c.Env, bound.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bad, []byte("{not json"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := wsops.LoadWorkspace(&c.Env, bound.ID); err == nil {
			t.Fatal("corrupt record loaded")
		}
		if _, err := wsops.BindWorkspace(&c.Env, 3, filepath.Join(t.TempDir(), "moved")); err == nil {
			t.Fatal("BindWorkspace replaced a corrupt binding")
		}
		if got := strings.TrimSpace(statedir.SessionFile(c.SessionDir(3), "workspace")); got != bound.ID {
			t.Fatalf("binding became %q, want %q", got, bound.ID)
		}
	})

	t.Run("interrupted save leaves no record", func(t *testing.T) {
		c := newCLI(t.TempDir())
		rec, err := workspaces.For(base)
		if err != nil {
			t.Fatal(err)
		}
		path, err := wsops.WorkspacePath(&c.Env, rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+".tmp-999", []byte("{half"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := wsops.LoadWorkspace(&c.Env, rec.ID); err == nil {
			t.Fatal("a temp file was read as the record")
		}
		if err := wsops.SaveWorkspace(&c.Env, rec); err != nil {
			t.Fatal(err)
		}
		if _, err := wsops.LoadWorkspace(&c.Env, rec.ID); err != nil {
			t.Fatalf("saved record did not load: %v", err)
		}
	})

	t.Run("concurrent saves", func(t *testing.T) {
		c := newCLI(t.TempDir())
		dirs := make([]string, 8)
		for i := range dirs {
			dirs[i] = filepath.Join(t.TempDir(), "project"+string(rune('a'+i)))
			if err := os.MkdirAll(dirs[i], 0700); err != nil {
				t.Fatal(err)
			}
		}
		records := make([]workspaces.Workspace, len(dirs))
		for i, dir := range dirs {
			rec, err := workspaces.For(dir)
			if err != nil {
				t.Fatal(err)
			}
			records[i] = rec
		}
		var wg sync.WaitGroup
		for range 4 {
			for i := range records {
				wg.Add(1)
				go func(rec workspaces.Workspace) {
					defer wg.Done()
					if err := wsops.SaveWorkspace(&c.Env, rec); err != nil {
						t.Errorf("SaveWorkspace(%s): %v", rec.ID, err)
					}
				}(records[i])
			}
		}
		wg.Wait()
		for _, want := range records {
			got, err := wsops.LoadWorkspace(&c.Env, want.ID)
			if err != nil {
				t.Fatalf("LoadWorkspace(%s): %v", want.ID, err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("record %+v, want %+v", got, want)
			}
			raw, err := os.ReadFile(filepath.Join(c.Dir, "workspaces", want.ID+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var back workspaces.Workspace
			if err := json.Unmarshal(raw, &back); err != nil {
				t.Fatalf("record %s is not one whole json document: %v", want.ID, err)
			}
		}
	})
}

// A record from a build with one stage keeps its guard: the old key becomes the role's stage,
// and a save writes only the two new ones.
func TestWorkspaceRecordKeepsALegacyStage(t *testing.T) {
	dir := t.TempDir()
	const id = "ws_ab12cd34ef56ab78"
	if err := os.MkdirAll(filepath.Join(dir, "workspaces"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ legacy, dispatcher, worker string }{
		{"coordinator-detached", "detached", ""},
		{"coordinator-uncertain", "uncertain", ""},
		{"dispatcher-detached", "detached", ""},
		{"dispatcher-uncertain", "uncertain", ""},
		{"worker-uncertain", "", "uncertain"},
		// A bare value named no role, and the old build read nothing from it.
		{"stopped", "", ""},
	} {
		raw := `{"id":"` + id + `","root":"/tmp/p","name":"proj","kind":"dir","dispatcher_terminal":"term-c","launch_stage":"` + tc.legacy + `"}`
		if err := os.WriteFile(filepath.Join(dir, "workspaces", id+".json"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		w, err := workspaces.LoadIn(dir, id)
		if err != nil {
			t.Fatal(err)
		}
		worker := ""
		if len(w.Workers) == 1 {
			worker = w.Workers[0].Stage
		}
		if w.DispatcherStage != tc.dispatcher || worker != tc.worker || w.LaunchStage != "" {
			t.Fatalf("%q became %+v", tc.legacy, w)
		}
		if err := workspaces.SaveIn(dir, w); err != nil {
			t.Fatal(err)
		}
	}
	w, err := workspaces.LoadIn(dir, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "workspaces", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "launch_stage") {
		t.Fatalf("the old key was written back: %s", data)
	}
}

// A renamed record must keep ownership while older records remain readable.
func TestWorkspaceDispatcherRecordCompatibility(t *testing.T) {
	const id = "ws_ab12cd34ef56ab78"
	fields := map[string]any{
		"coordinator": "Codex", "coordinator_session": 2, "coordinator_terminal": "term-2",
		"coordinator_pid": 42, "coordinator_start": 123, "coordinator_stage": "uncertain",
		"coordinator_place": map[string]any{"workspace": id, "backend": "rex", "container": "place-2"},
	}
	want := workspaces.Workspace{ID: id, Root: "/tmp/project", Name: "project", Dispatcher: "Codex", DispatcherSession: 2,
		DispatcherTerminal: "term-2", DispatcherPID: 42, DispatcherStart: 123, DispatcherStage: "uncertain",
		DispatcherPlace: workspaces.TerminalPlace{Workspace: id, Backend: "rex", Container: "place-2"}}
	for _, mode := range []string{"legacy", "canonical", "equal"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			path, _ := workspaces.PathIn(dir, id)
			os.MkdirAll(filepath.Dir(path), 0700)
			raw := map[string]any{"id": id, "root": "/tmp/project", "name": "project"}
			for key, value := range fields {
				if mode != "canonical" {
					raw[key] = value
				}
				if mode != "legacy" {
					raw[strings.Replace(key, "coordinator", "dispatcher", 1)] = value
				}
			}
			data, _ := json.Marshal(raw)
			if err := statedir.WriteFile(path, string(data)); err != nil {
				t.Fatal(err)
			}
			got, err := workspaces.LoadIn(dir, id)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("record %+v, err %v", got, err)
			}
			unchanged, _ := os.ReadFile(path)
			if string(unchanged) != string(data) {
				t.Fatal("read rewrote record")
			}
			if err := workspaces.SaveIn(dir, got); err != nil {
				t.Fatal(err)
			}
			saved, _ := os.ReadFile(path)
			var out map[string]json.RawMessage
			json.Unmarshal(saved, &out)
			for key := range fields {
				if _, ok := out[key]; ok {
					t.Fatalf("wrote legacy key %s", key)
				}
				if _, ok := out[strings.Replace(key, "coordinator", "dispatcher", 1)]; !ok {
					t.Fatalf("missing canonical key for %s", key)
				}
			}
		})
	}
	for key, value := range fields {
		t.Run("conflict/"+key, func(t *testing.T) {
			dir := t.TempDir()
			path, _ := workspaces.PathIn(dir, id)
			os.MkdirAll(filepath.Dir(path), 0700)
			zero := any(0)
			switch value.(type) {
			case string:
				zero = ""
			case map[string]any:
				zero = map[string]any{}
			}
			raw := map[string]any{"id": id, "root": "/tmp/project", "name": "project", key: value, strings.Replace(key, "coordinator", "dispatcher", 1): zero}
			data, _ := json.Marshal(raw)
			statedir.WriteFile(path, string(data))
			if _, err := workspaces.LoadIn(dir, id); err == nil {
				t.Fatal("conflicting legacy owner accepted")
			}
			unchanged, _ := os.ReadFile(path)
			if string(unchanged) != string(data) {
				t.Fatal("conflict changed record")
			}
		})
	}
}

func TestWorkspaceRejectsDistinctLargeOwnerStarts(t *testing.T) {
	dir := t.TempDir()
	id := "ws_ab12cd34ef56ab78"
	path, _ := workspaces.PathIn(dir, id)
	os.MkdirAll(filepath.Dir(path), 0700)
	raw := `{"id":"ws_ab12cd34ef56ab78","root":"/tmp/p","name":"p","coordinator_start":9007199254740992,"dispatcher_start":9007199254740993}`
	if err := statedir.WriteFile(path, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := workspaces.LoadIn(dir, id); err == nil {
		t.Fatal("different owner start values accepted")
	}
}

func TestDispatcherStageConflictsWithLegacyLaunchStage(t *testing.T) {
	for _, tc := range []struct {
		stage string
		bad   bool
	}{{"", true}, {"chosen", true}, {"uncertain", false}} {
		t.Run(tc.stage, func(t *testing.T) {
			dir := t.TempDir()
			id := "ws_ab12cd34ef56ab78"
			path, _ := workspaces.PathIn(dir, id)
			os.MkdirAll(filepath.Dir(path), 0700)
			raw := `{"id":"ws_ab12cd34ef56ab78","root":"/tmp/p","name":"p","dispatcher_stage":"` + tc.stage + `","launch_stage":"coordinator-uncertain"}`
			if err := statedir.WriteFile(path, raw); err != nil {
				t.Fatal(err)
			}
			got, err := workspaces.LoadIn(dir, id)
			if tc.bad {
				if err == nil {
					t.Fatalf("conflicting stage accepted: %+v", got)
				}
			} else if err != nil || got.DispatcherStage != "uncertain" || got.LaunchStage != "" {
				t.Fatalf("matching stage lost: %+v, %v", got, err)
			}
			after, _ := os.ReadFile(path)
			if string(after) != raw {
				t.Fatal("read changed state")
			}
		})
	}
}

// A harness session that already owns a session gets it back, also when it has been quiet for
// hours. Only a session whose owner is proven gone may be skipped, and only then may the start
// ask for a new group.
func TestStartFromTheOwnerReturnsItsStaleSession(t *testing.T) {
	quiet := strconv.FormatInt(time.Now().Add(-7*time.Hour).Unix(), 10)
	alive := map[int]fakeProc{9800802: {ppid: 1, command: "omp", start: lstart(time.Unix(1000, 0))}}
	cases := []struct {
		name      string
		prepare   func(d string)
		procs     map[int]fakeProc
		wantOwn   bool // the owner gets session 1 back and no group is made
		wantGroup bool // a new group is made
	}{
		{name: "live", prepare: func(d string) {}, wantOwn: true},
		{
			name: "paused",
			prepare: func(d string) {
				statedir.WriteFile(filepath.Join(d, "stop"), "")
				statedir.WriteFile(filepath.Join(d, "seen"), quiet+"\n")
			},
			wantOwn: true,
		},
		{
			name: "stale",
			prepare: func(d string) {
				statedir.WriteFile(filepath.Join(d, "owner"), `{"pid":9800802,"start":1000}`+"\n")
				statedir.WriteFile(filepath.Join(d, "seen"), quiet+"\n")
			},
			procs:   alive,
			wantOwn: true,
		},
		{
			name: "dead",
			// No group is made: the freed session's group is parked and taken again.
			prepare: func(d string) { statedir.WriteFile(filepath.Join(d, "seen"), quiet+"\n") },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, wa, dir, group := pruneRig(t)
			t.Setenv("WALKIE_HARNESS", "OMP")
			t.Setenv("PI_SESSION_ID", "own-id")
			tc.prepare(filepath.Join(dir, "sessions", "1"))
			useFakeProcs(t, tc.procs)
			made := len(wa.madeNames)

			_, out, _ := runTestCLI(t, dir, "start", "again")
			got := strings.TrimSpace(out)
			if tc.wantOwn && got != "1" {
				t.Fatalf("the owner got %q, want its own session 1", got)
			}
			// A dead session is freed and its number taken again, so the number alone proves
			// nothing there. The old group being parked does: it is never left, and the start
			// that freed it takes it again at once.
			if !tc.wantOwn && (!slices.Contains(fakeCalls(wa), "archive "+group) || len(wa.left) != 0) {
				t.Fatalf("calls %v left %v, want the dead session's group %s parked and not left", fakeCalls(wa), wa.left, group)
			}
			if got := strings.TrimSpace(readSessionFile(t, dir, 1, "group")); !tc.wantOwn && got != group {
				t.Fatalf("the new session talks in %q, want the freed group %s", got, group)
			}
			if tc.wantOwn && len(wa.left) != 0 {
				t.Fatalf("a kept session lost its group: %v", wa.left)
			}
			if asked := len(wa.madeNames) > made; asked != tc.wantGroup {
				t.Fatalf("group create asked = %v, want %v", asked, tc.wantGroup)
			}
		})
	}
}

// gitRepo makes a throwaway repository with one commit, so a linked worktree can be added.
func gitRepo(t *testing.T, dir string) {
	t.Helper()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "test")
	if err := os.WriteFile(filepath.Join(dir, "seed.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", "seed.txt")
	run("commit", "-q", "-m", "seed")
}
