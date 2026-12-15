package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/delivery"
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
	"walkie/internal/wire"
	"walkie/internal/wiring/wiringtest"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// Group creation: doctor reads what walkie group-create status reads, one line per row.
func TestDoctorGroupCreation(t *testing.T) {
	cases := []struct {
		name  string
		guard func(s *server) chatgroups.GroupCreationGuard
		count string
		want  []string
	}{
		{"free", nil, "", []string{"ok group creation: free"}},
		// A broken count refuses every create, so doctor must not call creation free.
		{"a broken count", nil, "{not json", []string{"fix group creation: the create count cannot be read: "}},
		{"cooling down and an open attempt", func(s *server) chatgroups.GroupCreationGuard {
			return chatgroups.GroupCreationGuard{Account: chatgroups.CanonicalAccount(s.phone), Attempt: "gc_open", Operation: "mkgroup", Name: "Work",
				Phase: chatgroups.CreationPhaseIntent, BlockedUntil: time.Now().UTC().Add(20 * time.Minute).Truncate(time.Second), Policy: chatgroups.CreationPolicy}
		}, "", []string{"fix group creation: cooling down until ", "fix group creation: an attempt is unresolved; run walkie group-create status"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			serveTest(t, s, dir)
			if tc.guard != nil {
				if err := chatgroups.NewCreationStore(dir, s.phone).Save(tc.guard(s)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.count != "" {
				file := chatgroups.NewCreationStore(dir, s.phone).Creates
				if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(tc.count), 0600); err != nil {
					t.Fatal(err)
				}
			}
			_, status, _ := runTestCLI(t, dir, "group-create", "status")
			_, lines, errOut := doctorLines(t, dir)
			for _, want := range tc.want {
				if doctorLine(lines, want) == "" {
					t.Fatalf("no line %q in %q (%q)", want, lines, errOut)
				}
			}
			if free := doctorLine(lines, "ok group creation: free") != ""; free != slices.Contains(tc.want, "ok group creation: free") {
				t.Fatalf("doctor called creation free = %v: %q", free, lines)
			}
			// Same eyes: the real command says blocked exactly when doctor does.
			if strings.Contains(status, "blocked until") != (doctorLine(lines, "fix group creation: cooling down") != "") {
				t.Fatalf("group-create status %q and doctor %q disagree", status, lines)
			}
		})
	}
	t.Run("the daemon refuses", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		wa.user = ""
		serveTest(t, s, dir)
		_, lines, _ := doctorLines(t, dir)
		if l := doctorLine(lines, "unknown group creation: "); l != "unknown group creation: WhatsApp is not linked to this account; see the daemon line" {
			t.Fatalf("lines %q", lines)
		}
	})
	t.Run("the daemon does not answer", func(t *testing.T) {
		_, _, dir := newTestServer(t)
		_, lines, _ := doctorLines(t, dir)
		if doctorLine(lines, "unknown group creation: ") == "" {
			t.Fatalf("lines %q", lines)
		}
	})
}

// pushServer is a test ntfy server: health answers with health, and every post is counted.
type pushServer struct {
	mu     sync.Mutex
	posts  int
	health int
}

func newPushServer(t *testing.T, dir string, health int) (*pushServer, *httptest.Server) {
	t.Helper()
	p := &pushServer{health: health}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if r.Method == http.MethodGet && r.URL.Path == "/v1/health" {
			w.WriteHeader(p.health)
			return
		}
		if r.Method == http.MethodPost {
			p.posts++
		}
	}))
	t.Cleanup(srv.Close)
	statedir.WriteFile(filepath.Join(dir, "topic"), "doctor-topic\n")
	statedir.WriteFile(filepath.Join(dir, "ntfy-url"), srv.URL+"\n")
	return p, srv
}

func TestDoctorPush(t *testing.T) {
	t.Run("topic off", func(t *testing.T) {
		_, _, dir := newTestServer(t)
		if _, lines, _ := doctorLines(t, dir); doctorLine(lines, "ok push: off") == "" {
			t.Fatalf("lines %q", lines)
		}
	})
	t.Run("server answers, no push without --push", func(t *testing.T) {
		_, _, dir := newTestServer(t)
		p, _ := newPushServer(t, dir, http.StatusOK)
		_, lines, _ := doctorLines(t, dir)
		if doctorLine(lines, "ok push: the push server answers") == "" || p.posts != 0 {
			t.Fatalf("lines %q posts %d", lines, p.posts)
		}
	})
	t.Run("--push sends exactly one test push", func(t *testing.T) {
		_, _, dir := newTestServer(t)
		p, _ := newPushServer(t, dir, http.StatusOK)
		_, lines, _ := doctorLines(t, dir, "--push")
		if doctorLine(lines, "ok push: a test push was sent") == "" || p.posts != 1 {
			t.Fatalf("lines %q posts %d", lines, p.posts)
		}
	})
	t.Run("server answers something else", func(t *testing.T) {
		_, _, dir := newTestServer(t)
		newPushServer(t, dir, http.StatusInternalServerError)
		if _, lines, _ := doctorLines(t, dir); doctorLine(lines, "unknown push: the push server answered http 500") == "" {
			t.Fatalf("lines %q", lines)
		}
	})
	t.Run("server does not answer", func(t *testing.T) {
		_, _, dir := newTestServer(t)
		_, srv := newPushServer(t, dir, http.StatusOK)
		srv.Close()
		_, lines, _ := doctorLines(t, dir)
		if doctorLine(lines, "fix push: the push server does not answer; check the network and the address set with walkie server") == "" {
			t.Fatalf("lines %q", lines)
		}
		if strings.Contains(strings.Join(lines, "\n"), "127.0.0.1") {
			t.Fatalf("a line names the server address: %q", lines)
		}
	})
}

func TestDoctorHooks(t *testing.T) {
	_, _, dir := newTestServer(t)
	t.Run("every row wired", func(t *testing.T) {
		if _, lines, _ := doctorLines(t, dir); doctorLine(lines, "ok hooks: ") == "" {
			t.Fatalf("lines %q", lines)
		}
	})
	t.Run("a row missing", func(t *testing.T) {
		if _, lines, _ := doctorLinesIn(t, dir, t.TempDir()); doctorLine(lines, "fix hooks: ") == "" || !strings.HasSuffix(doctorLine(lines, "fix hooks: "), "run walkie install") {
			t.Fatalf("lines %q", lines)
		}
	})
	t.Run("settings cannot be read", func(t *testing.T) {
		home := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".claude", "settings.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, lines, _ := doctorLinesIn(t, dir, home); doctorLine(lines, "unknown hooks: ") == "" {
			t.Fatalf("lines %q", lines)
		}
	})
}

// doctorWorkspace saves the workspace of this test's folder with the dispatcher of session 3.
func doctorWorkspace(t *testing.T, dir string, edit func(w *workspaces.Workspace)) workspaces.Workspace {
	t.Helper()
	enterTestRepo(t, "shop-api")
	cwd, _ := os.Getwd()
	w, err := workspaces.For(cwd)
	if err != nil {
		t.Fatal(err)
	}
	w.Dispatcher, w.Stage = "OMP", wsops.StageAnnouncement
	w.DispatcherSession, w.DispatcherPID, w.DispatcherStart = 3, doctorOwner(3), doctorAt.Unix()
	edit(&w)
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestDoctorWorkspace(t *testing.T) {
	t.Run("no workspace", func(t *testing.T) {
		_, _, dir := newTestServer(t)
		enterTestRepo(t, "plain")
		if _, lines, _ := doctorLines(t, dir); doctorLine(lines, "ok workspace: none") == "" {
			t.Fatalf("lines %q", lines)
		}
	})
	t.Run("a record that cannot be read", func(t *testing.T) {
		_, _, dir := newTestServer(t)
		w := doctorWorkspace(t, dir, func(*workspaces.Workspace) {})
		path, _ := workspaces.PathIn(dir, w.ID)
		statedir.WriteFile(path, "{broken")
		_, lines, _ := doctorLines(t, dir)
		if doctorLine(lines, "unknown workspace: ") == "" || doctorLine(lines, "ok workspace") != "" {
			t.Fatalf("lines %q", lines)
		}
	})
	t.Run("dispatcher none", func(t *testing.T) {
		_, _, dir := newTestServer(t)
		doctorWorkspace(t, dir, func(w *workspaces.Workspace) { w.Dispatcher, w.DispatcherSession = statedir.NoDispatcher, 0 })
		if _, lines, _ := doctorLines(t, dir); doctorLine(lines, "ok workspace: ") == "" {
			t.Fatalf("lines %q", lines)
		}
	})
	t.Run("dispatcher live", func(t *testing.T) {
		_, _, dir := newTestServer(t)
		doctorWorkspace(t, dir, func(*workspaces.Workspace) {})
		liveOwners(t, 3)
		if _, lines, _ := doctorLines(t, dir); doctorLine(lines, "ok workspace: the dispatcher #3 runs") == "" {
			t.Fatalf("lines %q", lines)
		}
	})
	t.Run("a gone dispatcher and two gone workers", func(t *testing.T) {
		_, _, dir := newTestServer(t)
		w := doctorWorkspace(t, dir, func(w *workspaces.Workspace) {
			w.Workers = []workspaces.WorkerEntry{
				{Launch: "w1", PID: 9803101, Start: doctorAt.Unix(), Stage: "started", Harness: "OMP"},
				{Launch: "w2", PID: 9803102, Start: doctorAt.Unix(), Stage: "started", Harness: "OMP"},
			}
		})
		useFakeProcs(t, nil)
		_, status, _ := runTestCLI(t, dir, "workspace", "status")
		// workspace status forgets gone workers, so doctor reads the record again first.
		w.Workers = []workspaces.WorkerEntry{
			{Launch: "w1", PID: 9803101, Start: doctorAt.Unix(), Stage: "started", Harness: "OMP"},
			{Launch: "w2", PID: 9803102, Start: doctorAt.Unix(), Stage: "started", Harness: "OMP"},
		}
		if err := workspaces.SaveIn(dir, w); err != nil {
			t.Fatal(err)
		}
		_, lines, _ := doctorLines(t, dir)
		var fixes []string
		for _, l := range lines {
			if strings.HasPrefix(l, "fix workspace: ") {
				fixes = append(fixes, l)
			}
		}
		if len(fixes) != 3 {
			t.Fatalf("fix lines %q, want the dispatcher and each worker", fixes)
		}
		for _, l := range fixes {
			if !strings.HasSuffix(l, "run walkie workspace status") {
				t.Fatalf("line %q names no command", l)
			}
		}
		// Same eyes: the real command calls the dispatcher gone too.
		if !strings.Contains(status, "process gone") {
			t.Fatalf("workspace status %q", status)
		}
	})
	t.Run("a number checks the workspace of its session", func(t *testing.T) {
		s, _, dir := newTestServer(t)
		serveTest(t, s, dir)
		w := doctorWorkspace(t, dir, func(*workspaces.Workspace) {})
		d := doctorSession(t, s, dir, 1)
		statedir.WriteFile(filepath.Join(d, workspaces.File), w.ID+"\n")
		useFakeProcs(t, nil)
		enterTestRepo(t, "elsewhere")
		if _, lines, _ := doctorLines(t, dir, "1"); doctorLine(lines, "fix workspace: the dispatcher #3 is gone") == "" {
			t.Fatalf("lines %q", lines)
		}
	})
}

// outboxItemFile writes one outbox file for group, in failed/ when failed is set.
func outboxItemFile(t *testing.T, dir, group, name, body string, failed bool) string {
	t.Helper()
	d := filepath.Join(dir, "outbox", group)
	if failed {
		d = filepath.Join(d, delivery.FailedDir)
	}
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(d, name)
	statedir.WriteFile(p, body)
	return p
}

func TestDoctorOutbox(t *testing.T) {
	t.Run("nothing waiting", func(t *testing.T) {
		_, _, dir := newTestServer(t)
		if _, lines, _ := doctorLines(t, dir); doctorLine(lines, "ok outbox: nothing waiting") == "" {
			t.Fatalf("lines %q", lines)
		}
	})
	t.Run("an unreadable failed folder is not called empty", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads a folder whatever its mode")
		}
		_, _, dir := newTestServer(t)
		failed := filepath.Join(dir, "outbox", "120363000000000998@g.us", delivery.FailedDir)
		if err := os.MkdirAll(failed, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(failed, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(failed, 0o700) })
		_, lines, _ := doctorLines(t, dir)
		if doctorLine(lines, "unknown outbox") == "" || doctorLine(lines, "ok outbox: nothing waiting") != "" {
			t.Fatalf("lines %q", lines)
		}
	})
	t.Run("waiting, failed, and a group with no session", func(t *testing.T) {
		s, _, dir := newTestServer(t)
		d := doctorSession(t, s, dir, 1)
		liveOwners(t, 1)
		group := strings.TrimSpace(statedir.SessionFile(d, "group"))
		broken := outboxItemFile(t, dir, group, "000001-a.json", "not json", false)
		outboxItemFile(t, dir, group, "000002-b.json", "{}", true)
		outboxItemFile(t, dir, "120363000000000999@g.us", "000001-c.json", "{}", false)
		_, lines, _ := doctorLines(t, dir)
		if doctorLine(lines, "fix session #1 outbox: 1 waiting, 1 failed; ") == "" || doctorLine(lines, "ok outbox of a group with no session: 1 waiting") == "" {
			t.Fatalf("lines %q", lines)
		}
		if _, err := os.Stat(broken); err != nil {
			t.Fatalf("the unreadable item moved: %v", err)
		}
		_, one, _ := doctorLines(t, dir, "1")
		if strings.Contains(strings.Join(one, "\n"), "no session") {
			t.Fatalf("a number reported another group: %q", one)
		}
	})
}

// Stale records: doctor finds two records of one folder, and recorded groups that a trusted
// joined-groups list no longer holds. Without a trusted list it cannot tell, so it says unknown.
func TestDoctorStaleWorkspaceRecords(t *testing.T) {
	const idD, idE = "ws_d0d0d0d0d0d0d0d0", "ws_e0e0e0e0e0e0e0e0"
	record := func(t *testing.T, dir, id, root, community string) {
		t.Helper()
		if err := workspaces.SaveIn(dir, workspaces.Workspace{ID: id, Root: root, Name: "w", Kind: "dir", Community: community}); err != nil {
			t.Fatal(err)
		}
	}
	sessionGroup := func(t *testing.T, dir string, n int, ws, group string) {
		t.Helper()
		bindSession(t, dir, strconv.Itoa(n), ws)
		if err := os.WriteFile(filepath.Join(statedir.SessionDir(dir, n), "group"), []byte(group+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// A plain restart of the login agent sets no off mark, so watchers come back on their own.
	restart := ""
	switch runtime.GOOS {
	case "darwin":
		restart = fmt.Sprintf("launchctl kickstart -k gui/%d/com.walkie-skill.daemon", os.Getuid())
	case "linux":
		restart = "systemctl --user restart walkie.service"
	}
	// The restart is named only with the login agent file in place, since start at login is
	// opt-in and without the file the restart command fails.
	cases := []struct {
		name  string
		agent bool
		setup func(t *testing.T, s *server, wa *fakeWA, dir string)
		want  []string
	}{
		{"two records of one folder", true, func(t *testing.T, s *server, wa *fakeWA, dir string) {
			serveTest(t, s, dir)
			root := t.TempDir()
			record(t, dir, idD, root, makeGroup(t, s, "one"))
			record(t, dir, idE, root, "")
		}, []string{"fix duplicate workspaces: " + idD + " and " + idE + " are one folder; the daemon merges them at its next connect; to do it now run " + restart}},
		{"two records of one folder and no login agent", false, func(t *testing.T, s *server, wa *fakeWA, dir string) {
			serveTest(t, s, dir)
			root := t.TempDir()
			record(t, dir, idD, root, makeGroup(t, s, "one"))
			record(t, dir, idE, root, "")
		}, []string{"fix duplicate workspaces: " + idD + " and " + idE + " are one folder; the daemon merges them at its next connect"}},
		{"a recorded community is gone", true, func(t *testing.T, s *server, wa *fakeWA, dir string) {
			serveTest(t, s, dir)
			record(t, dir, idD, t.TempDir(), "cx@g.us")
			record(t, dir, idE, t.TempDir(), makeGroup(t, s, "kept"))
		}, []string{"ok duplicate workspaces: none", "fix recorded groups: 1 is gone from WhatsApp, held by " + idD + "; the daemon drops its records at its next connect; to do it now run " + restart}},
		{"a session group and a community are gone", true, func(t *testing.T, s *server, wa *fakeWA, dir string) {
			serveTest(t, s, dir)
			record(t, dir, idD, t.TempDir(), "cx@g.us")
			record(t, dir, idE, t.TempDir(), makeGroup(t, s, "kept"))
			sessionGroup(t, dir, 2, idE, "sx@g.us")
		}, []string{"fix recorded groups: 2 are gone from WhatsApp, held by #2 and " + idD + "; the daemon drops their records at its next connect; to do it now run " + restart}},
		{"a session group and a community are gone and no login agent", false, func(t *testing.T, s *server, wa *fakeWA, dir string) {
			serveTest(t, s, dir)
			record(t, dir, idD, t.TempDir(), "cx@g.us")
			record(t, dir, idE, t.TempDir(), makeGroup(t, s, "kept"))
			sessionGroup(t, dir, 2, idE, "sx@g.us")
		}, []string{"fix recorded groups: 2 are gone from WhatsApp, held by #2 and " + idD + "; the daemon drops their records at its next connect"}},
		{"every recorded group is there", false, func(t *testing.T, s *server, wa *fakeWA, dir string) {
			serveTest(t, s, dir)
			record(t, dir, idD, t.TempDir(), makeGroup(t, s, "kept"))
		}, []string{"ok duplicate workspaces: none", "ok recorded groups: all still on WhatsApp"}},
		{"the daemon is off", false, func(t *testing.T, s *server, wa *fakeWA, dir string) {
			record(t, dir, idD, t.TempDir(), "cx@g.us")
		}, []string{"unknown recorded groups: the daemon does not answer"}},
		{"the list is not trusted", false, func(t *testing.T, s *server, wa *fakeWA, dir string) {
			serveTest(t, s, dir)
			record(t, dir, idD, t.TempDir(), "cx@g.us")
			wa.joined = map[string]string{"other@g.us": "x"}
		}, []string{"unknown recorded groups: the joined groups list holds none of the recorded groups"}},
		{"the list read fails with a path and an address", false, func(t *testing.T, s *server, wa *fakeWA, dir string) {
			serveTest(t, s, dir)
			record(t, dir, idD, t.TempDir(), "cx@g.us")
			wa.joinedErr = errors.New("open /Users/someone/state/x.json: dial tcp 10.1.2.3:443: refused")
		}, []string{"unknown recorded groups: the joined groups could not be read"}},
		{"the daemon fails the request with a path", false, func(t *testing.T, s *server, wa *fakeWA, dir string) {
			serveTest(t, s, dir)
			// A folder where state/groups should be makes the daemon fail with the file's path.
			if err := os.Mkdir(filepath.Join(dir, "groups"), 0700); err != nil {
				t.Fatal(err)
			}
		}, []string{"unknown recorded groups: the daemon could not answer"}},
		{"the saved state cannot be read inside the request", false, func(t *testing.T, s *server, wa *fakeWA, dir string) {
			serveTest(t, s, dir)
			// A folder where a workspace file should be makes the state read fail with its
			// path, inside the request this time.
			if err := os.MkdirAll(filepath.Join(dir, workspaces.DirName, idD+".json"), 0700); err != nil {
				t.Fatal(err)
			}
		}, []string{"unknown recorded groups: the saved state cannot be read"}},
		{"WhatsApp is not linked", false, func(t *testing.T, s *server, wa *fakeWA, dir string) {
			wa.user = ""
			serveTest(t, s, dir)
		}, []string{"unknown recorded groups: WhatsApp is not linked to this account; see the daemon line"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir := newTestServer(t)
			tc.setup(t, s, wa, dir)
			home := t.TempDir()
			wiringtest.WriteSettings(t, home, ".claude/settings.json", claudeWired)
			if tc.agent {
				agent := filepath.Join(home, upkeep.LoginPlanFor().Path)
				if err := os.MkdirAll(filepath.Dir(agent), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(agent, []byte("agent"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before := stateFiles(t, dir)
			_, lines, errOut := doctorLinesIn(t, dir, home)
			for _, want := range tc.want {
				// With an agent the line starts with want; without one it is all of want.
				if got := doctorLine(lines, want); got == "" || (!tc.agent && got != want) {
					t.Fatalf("no line %q in %q (%q)", want, lines, errOut)
				}
			}
			// Off writes the meow-off mark and every watcher stays down, so doctor never says it.
			// Lines name no group id, home path or server address either.
			var own []string
			for _, l := range lines {
				if strings.Contains(l, " duplicate workspaces: ") || strings.Contains(l, " recorded groups: ") {
					own = append(own, l)
				}
			}
			all := strings.Join(own, "\n")
			banned := []string{"daemon off", "@g.us", "/Users/", "10.1.2.3", dir}
			if !tc.agent {
				banned = append(banned, "to do it now")
			}
			for _, banned := range banned {
				if strings.Contains(all, banned) {
					t.Fatalf("a doctor line holds %q: %q", banned, own)
				}
			}
			if after := stateFiles(t, dir); !maps.Equal(before, after) {
				t.Fatalf("doctor changed the state:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

// The joinedgroups request answers with the missing recorded ids only, and changes nothing.
func TestJoinedGroupsRequest(t *testing.T) {
	cases := []struct {
		name         string
		joined       map[string]string
		err          error
		status, part string
	}{
		{"trusted with missing ids", map[string]string{"cb@g.us": "Secret B", "keep@g.us": "Secret K", "keep2@g.us": "Secret K2", "p2@g.us": "Secret P"}, nil,
			"trusted", "aa@g.us ab@g.us ac@g.us ca@g.us cc@g.us gb@g.us p1@g.us"},
		{"not trusted", map[string]string{"other@g.us": "Secret O"}, nil, "untrusted", "the joined groups list holds none of the recorded groups"},
		{"a read error with a path and an address", nil, errors.New("open /Users/someone/x: dial tcp 10.1.2.3:443: timed out"), "untrusted", "the joined groups could not be read"},
		{"the saved state cannot be read", map[string]string{"keep@g.us": "Secret K"}, nil, "untrusted", "the saved state cannot be read"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, state := goneRig(t)
			wa.joined, wa.joinedErr = tc.joined, tc.err
			if tc.part == "the saved state cannot be read" {
				// A folder where a workspace file should be makes the state read fail with an
				// error that holds its path.
				if err := os.MkdirAll(filepath.Join(state, workspaces.DirName, "ws_f0f0f0f0f0f0f0f0.json"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			before := stateFiles(t, state)
			resp := s.handle(wire.Request{Cmd: "joinedgroups"})
			key := "missing"
			if tc.status == "untrusted" {
				key = "reason"
			}
			if !resp.OK || resp.Status != tc.status || resp.Parts[key] != tc.part {
				t.Fatalf("answer %+v, want %s with %s %q", resp, tc.status, key, tc.part)
			}
			if data, _ := json.Marshal(resp); strings.Contains(string(data), "Secret") || strings.Contains(string(data), state) {
				t.Fatalf("answer %s carries a group name or a path", data)
			}
			if after := stateFiles(t, state); !maps.Equal(before, after) {
				t.Fatalf("the request changed the state:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}
