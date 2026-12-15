package app

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// clearCallerEnv takes every identity variable away, so the shell that runs the tests never
// decides whose shell the test is.
func clearCallerEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"WALKIE_ROLE", "WALKIE_WORKSPACE", "WALKIE_HARNESS", "CODEX_THREAD_ID", "CODEX_SESSION_ID", "PI_SESSION_ID", "CLAUDECODE", "CLAUDE_CODE_SESSION_ID"} {
		t.Setenv(k, "")
	}
}

// scopedOwnedSession makes session n one this shell's OMP harness started, with role and workspace.
func scopedOwnedSession(t *testing.T, dir string, n int, role, ws string) {
	t.Helper()
	d := filepath.Join(dir, "sessions", strconv.Itoa(n))
	liveSession(t, dir, n, "")
	statedir.WriteFile(filepath.Join(d, "harness"), "OMP\n")
	statedir.WriteFile(filepath.Join(d, "harness-id"), "mine\n")
	if role != "" {
		statedir.WriteFile(filepath.Join(d, statedir.RoleFile), role+"\n")
	}
	if ws != "" {
		statedir.WriteFile(filepath.Join(d, workspaces.File), ws+"\n")
	}
}

func TestCallerScope(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, dir string, a, b workspaces.Workspace)
		want  []string // workspace names; nil means not scoped
		role  string
	}{
		{"a managed dispatcher", func(t *testing.T, dir string, a, b workspaces.Workspace) {
			t.Setenv("WALKIE_ROLE", "dispatcher")
			t.Setenv("WALKIE_WORKSPACE", a.ID)
		}, []string{"acta"}, "dispatcher"},
		{"a legacy coordinator", func(t *testing.T, dir string, a, b workspaces.Workspace) {
			t.Setenv("WALKIE_ROLE", "coordinator")
			t.Setenv("WALKIE_WORKSPACE", a.ID)
		}, []string{"acta"}, "dispatcher"},
		{"a managed worker", func(t *testing.T, dir string, a, b workspaces.Workspace) {
			t.Setenv("WALKIE_ROLE", "worker")
			t.Setenv("WALKIE_WORKSPACE", b.ID)
		}, []string{"blog"}, "worker"},
		{"a role with no workspace and nothing owned", func(t *testing.T, dir string, a, b workspaces.Workspace) {
			t.Setenv("WALKIE_ROLE", "worker")
		}, nil, ""},
		{"an owned dispatcher session", func(t *testing.T, dir string, a, b workspaces.Workspace) {
			t.Setenv("WALKIE_HARNESS", "OMP")
			t.Setenv("PI_SESSION_ID", "mine")
			scopedOwnedSession(t, dir, 1, "dispatcher", a.ID)
		}, []string{"acta"}, "dispatcher"},
		{"owned sessions in two workspaces", func(t *testing.T, dir string, a, b workspaces.Workspace) {
			t.Setenv("WALKIE_HARNESS", "OMP")
			t.Setenv("PI_SESSION_ID", "mine")
			scopedOwnedSession(t, dir, 1, "worker", a.ID)
			scopedOwnedSession(t, dir, 2, "dispatcher", b.ID)
		}, []string{"acta", "blog"}, "dispatcher"},
		{"an owned session with no role", func(t *testing.T, dir string, a, b workspaces.Workspace) {
			t.Setenv("WALKIE_HARNESS", "OMP")
			t.Setenv("PI_SESSION_ID", "mine")
			scopedOwnedSession(t, dir, 1, "", a.ID)
		}, nil, ""},
		{"a shell with no identity", func(t *testing.T, dir string, a, b workspaces.Workspace) {}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearCallerEnv(t)
			dir := t.TempDir()
			a, b := savedWorkspace(t, dir, "acta"), savedWorkspace(t, dir, "blog")
			tc.setup(t, dir, a, b)
			got := harnessrt.CallerScope(&clienv.Env{Dir: dir})
			var names []string
			for id := range got.Workspaces {
				w, err := workspaces.LoadIn(dir, id)
				if err != nil {
					t.Fatal(err)
				}
				names = append(names, w.Name)
			}
			slices.Sort(names)
			if !slices.Equal(names, tc.want) || got.Role != tc.role || got.Scoped() != (tc.want != nil) {
				t.Fatalf("scope %v role %q, want %v %q", names, got.Role, tc.want, tc.role)
			}
		})
	}
}

func TestScopeRefusalNamesTheWorkspace(t *testing.T) {
	clearCallerEnv(t)
	dir := t.TempDir()
	a, b, c := savedWorkspace(t, dir, "acta"), savedWorkspace(t, dir, "blog"), savedWorkspace(t, dir, "sales")
	bindSession(t, dir, "1", a.ID)
	bindSession(t, dir, "2", c.ID)
	bindSession(t, dir, "3", "ws_gone")
	liveSession(t, dir, 4, "")
	one := clienv.CallerScope{Workspaces: map[string]bool{a.ID: true}, Role: "dispatcher"}
	two := clienv.CallerScope{Workspaces: map[string]bool{a.ID: true, b.ID: true}, Role: "dispatcher"}
	cl := &cli{Env: clienv.Env{Dir: dir}}
	for _, tc := range []struct {
		scope clienv.CallerScope
		n     int
		want  string
	}{
		{one, 1, ""},
		{one, 2, "session #2 is in workspace sales, not acta; nothing done to it."},
		{one, 3, "session #3 is in workspace ws_gone, not acta; nothing done to it."},
		{one, 4, "session #4 is in workspace no workspace, not acta; nothing done to it."},
		{two, 2, "session #2 is in workspace sales, not acta or blog; nothing done to it."},
		{clienv.CallerScope{}, 2, ""},
	} {
		if got := tc.scope.Refusal(&cl.Env, tc.n); got != tc.want {
			t.Errorf("session %d: %q, want %q", tc.n, got, tc.want)
		}
	}
}

// scopedRig is a daemon with workspaces acta and blog: session 1 is acta's dispatcher and this
// shell's own, 2 an acta worker, 3 a blog worker and 4 a session with no workspace.
func scopedRig(t *testing.T) (*fakeWA, string, workspaces.Workspace) {
	t.Helper()
	clearCallerEnv(t)
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	a, b := savedWorkspace(t, dir, "acta"), savedWorkspace(t, dir, "blog")
	for n := 1; n <= 4; n++ {
		liveSession(t, dir, n, makeGroup(t, s, "#"+strconv.Itoa(n)+" work"))
	}
	scopedOwnedSession(t, dir, 1, "dispatcher", a.ID)
	statedir.WriteFile(filepath.Join(dir, "sessions", "2", statedir.RoleFile), "worker\n")
	bindSession(t, dir, "2", a.ID)
	statedir.WriteFile(filepath.Join(dir, "sessions", "3", statedir.RoleFile), "worker\n")
	bindSession(t, dir, "3", b.ID)
	return wa, dir, a
}

func asDispatcherOf(t *testing.T, a workspaces.Workspace) {
	t.Setenv("WALKIE_ROLE", "dispatcher")
	t.Setenv("WALKIE_WORKSPACE", a.ID)
	t.Setenv("WALKIE_HARNESS", "OMP")
	t.Setenv("PI_SESSION_ID", "mine")
}

func paused(dir string, n int) bool {
	_, err := os.Stat(filepath.Join(dir, "sessions", strconv.Itoa(n), "stop"))
	return err == nil
}

func sessionThere(dir string, n int) bool {
	_, err := os.Stat(filepath.Join(dir, "sessions", strconv.Itoa(n)))
	return err == nil
}

func TestAScopedShellStopsOnlyItsWorkspace(t *testing.T) {
	t.Run("a session of another workspace or of none is refused", func(t *testing.T) {
		for _, tc := range []struct {
			n    string
			says string
		}{
			{"3", "session #3 is in workspace blog, not acta; nothing done to it."},
			{"4", "session #4 is in workspace no workspace, not acta; nothing done to it."},
		} {
			_, dir, a := scopedRig(t)
			asDispatcherOf(t, a)
			code, out, errOut := runTestCLI(t, dir, "stop", tc.n)
			n, _ := strconv.Atoi(tc.n)
			if code != 1 || !strings.Contains(errOut, tc.says) || paused(dir, n) {
				t.Fatalf("stop %s: exit %d out %q err %q paused %v", tc.n, code, out, errOut, paused(dir, n))
			}
		}
	})
	t.Run("a session in scope pauses", func(t *testing.T) {
		_, dir, a := scopedRig(t)
		asDispatcherOf(t, a)
		if code, out, errOut := runTestCLI(t, dir, "stop", "2"); code != 0 || !paused(dir, 2) {
			t.Fatalf("exit %d out %q err %q", code, out, errOut)
		}
	})
	t.Run("all pauses the workspace, the dispatcher's own session last", func(t *testing.T) {
		_, dir, a := scopedRig(t)
		asDispatcherOf(t, a)
		code, out, errOut := runTestCLI(t, dir, "stop", "all")
		if code != 0 || !paused(dir, 2) || !paused(dir, 1) || paused(dir, 3) || paused(dir, 4) {
			t.Fatalf("exit %d out %q err %q; paused 1 %v 2 %v 3 %v 4 %v", code, out, errOut, paused(dir, 1), paused(dir, 2), paused(dir, 3), paused(dir, 4))
		}
		// The dispatcher pauses last, so the others are already paused when its own watcher stops.
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if !strings.HasPrefix(lines[len(lines)-1], "session #1:") || strings.Contains(out, "skipped") {
			t.Fatalf("out %q, want session #1 as the last line and no skip line", out)
		}
	})
	t.Run("a missing session keeps today's line", func(t *testing.T) {
		_, dir, a := scopedRig(t)
		asDispatcherOf(t, a)
		if code, out, _ := runTestCLI(t, dir, "stop", "9"); code != 0 || !strings.Contains(out, "session #9 does not exist") {
			t.Fatalf("exit %d out %q", code, out)
		}
	})
	t.Run("an unscoped shell pauses every session with all", func(t *testing.T) {
		_, dir, _ := scopedRig(t)
		code, out, errOut := runTestCLI(t, dir, "stop", "all")
		for n := 1; n <= 4; n++ {
			if !paused(dir, n) {
				t.Fatalf("session %d not paused: exit %d out %q err %q", n, code, out, errOut)
			}
		}
		if strings.Contains(out, "skipped") {
			t.Fatalf("out %q, want no skip line from an unscoped shell", out)
		}
	})
}

func TestAScopedShellClosesOnlyItsWorkspace(t *testing.T) {
	t.Run("a session of another workspace is refused", func(t *testing.T) {
		wa, dir, a := scopedRig(t)
		asDispatcherOf(t, a)
		code, out, errOut := runTestCLI(t, dir, "close", "3")
		if code != 1 || !strings.Contains(errOut, "session #3 is in workspace blog, not acta; nothing done to it.") || !sessionThere(dir, 3) || len(wa.left) != 0 {
			t.Fatalf("exit %d out %q err %q left %v", code, out, errOut, wa.left)
		}
	})
	t.Run("all closes the other sessions of the workspace, never the dispatcher", func(t *testing.T) {
		_, dir, a := scopedRig(t)
		asDispatcherOf(t, a)
		code, out, errOut := runTestCLI(t, dir, "close", "all")
		if code != 0 || sessionThere(dir, 2) || !sessionThere(dir, 1) || !sessionThere(dir, 3) || !sessionThere(dir, 4) {
			t.Fatalf("exit %d out %q err %q", code, out, errOut)
		}
		// The dispatcher is left out on purpose, and the output says so.
		if !strings.Contains(out, "session #1 skipped: it is this shell's own session") {
			t.Fatalf("out %q, want the skip line for session #1", out)
		}
	})
	t.Run("the dispatcher closes itself when it names its number", func(t *testing.T) {
		_, dir, a := scopedRig(t)
		asDispatcherOf(t, a)
		if code, out, errOut := runTestCLI(t, dir, "close", "1"); code != 0 || sessionThere(dir, 1) {
			t.Fatalf("exit %d out %q err %q", code, out, errOut)
		}
	})
	t.Run("a missing session keeps today's line", func(t *testing.T) {
		_, dir, a := scopedRig(t)
		asDispatcherOf(t, a)
		if code, _, errOut := runTestCLI(t, dir, "close", "9"); code != 1 || !strings.Contains(errOut, "session #9 does not exist") {
			t.Fatalf("exit %d err %q", code, errOut)
		}
	})
	t.Run("an unscoped shell closes every session with all", func(t *testing.T) {
		_, dir, _ := scopedRig(t)
		code, out, errOut := runTestCLI(t, dir, "close", "all")
		for n := 1; n <= 4; n++ {
			if sessionThere(dir, n) {
				t.Fatalf("session %d kept: exit %d out %q err %q", n, code, out, errOut)
			}
		}
		if code != 0 {
			t.Fatalf("exit %d", code)
		}
	})
	t.Run("an unscoped close all keeps a session whose close fails and exits 1", func(t *testing.T) {
		wa, dir, _ := scopedRig(t)
		group := strings.TrimSpace(statedir.SessionFile(filepath.Join(dir, "sessions", "3"), "group"))
		breakParkedList(t, dir)
		wa.leaveErrFor = map[string]bool{group: true}
		code, out, errOut := runTestCLI(t, dir, "close", "all")
		if code != 1 || !sessionThere(dir, 3) || sessionThere(dir, 2) || sessionThere(dir, 4) {
			t.Fatalf("exit %d out %q err %q", code, out, errOut)
		}
	})
}

func TestAWorkerMayNotActOnItsWholeWorkspace(t *testing.T) {
	for _, cmd := range []string{"stop", "close"} {
		t.Run(cmd, func(t *testing.T) {
			wa, dir, a := scopedRig(t)
			t.Setenv("WALKIE_ROLE", "worker")
			t.Setenv("WALKIE_WORKSPACE", a.ID)
			code, out, errOut := runTestCLI(t, dir, cmd, "all")
			if code != 2 || !strings.Contains(errOut, "walkie "+cmd+" all: a worker may not act on its whole workspace; name the session.") {
				t.Fatalf("exit %d out %q err %q", code, out, errOut)
			}
			for n := 1; n <= 4; n++ {
				if paused(dir, n) || !sessionThere(dir, n) {
					t.Fatalf("session %d changed", n)
				}
			}
			if len(wa.left) != 0 {
				t.Fatalf("left %v", wa.left)
			}
		})
	}
}
