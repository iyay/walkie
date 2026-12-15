package app

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/harnessrt"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wsops"
)

// paneEnv sets exactly the terminal variables one case names and clears the rest, so the test
// never reads the terminal it happens to run in.
func paneEnv(t *testing.T, vars map[string]string) {
	t.Helper()
	for _, name := range []string{"TMUX", "TMUX_PANE", "HERDR_PANE_ID", "HC_TERMINAL_ID", "REX_SESSION", "REX_BLOCK", "REX_SERVER", "TERM_PROGRAM"} {
		t.Setenv(name, vars[name])
	}
}

// claudeUnderShell is a fake process table: this test, a shell, then Claude Code at pid 9600002.
func claudeUnderShell(t *testing.T, at time.Time) {
	t.Helper()
	useFakeProcs(t, map[int]fakeProc{
		os.Getpid(): {ppid: 9600001, command: "/tmp/walkie.test", start: lstart(at)},
		9600001:     {ppid: 9600002, command: "/bin/zsh -c walkie start", start: lstart(at)},
		9600002:     {ppid: 9600003, command: "claude", start: lstart(at)},
		9600003:     {ppid: 1, command: "-zsh", start: lstart(at)},
	})
}

// The pane record names the terminal the harness runs in, for each terminal walkie can type
// into, and still keeps TERM_PROGRAM when the terminal is none of them.
func TestRecordHarnessPIDRecordsThePane(t *testing.T) {
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		env  map[string]string
		want terminals.PaneRecord
	}{
		"tmux":  {map[string]string{"TMUX_PANE": "%7", "TERM_PROGRAM": "tmux"}, terminals.PaneRecord{Backend: "tmux", Pane: "%7", TermProgram: "tmux"}},
		"herdr": {map[string]string{"HERDR_PANE_ID": "p_3", "TERM_PROGRAM": "ghostty"}, terminals.PaneRecord{Backend: "herdr", Pane: "p_3", TermProgram: "ghostty"}},
		"rex": {map[string]string{"REX_SESSION": "session:abc", "REX_BLOCK": "block:def", "REX_SERVER": "unix:///tmp/rex.sock", "TERM_PROGRAM": "rex"},
			terminals.PaneRecord{Backend: "rex", Pane: "block:def", Session: "session:abc", Socket: "unix:///tmp/rex.sock", TermProgram: "rex"}},
		"tmux inside rex is tmux": {map[string]string{"TMUX_PANE": "%2", "REX_SESSION": "session:abc", "REX_BLOCK": "block:def", "TERM_PROGRAM": "tmux"}, terminals.PaneRecord{Backend: "tmux", Pane: "%2", TermProgram: "tmux"}},
		"tmux and herdr together": {map[string]string{"TMUX_PANE": "%2", "HERDR_PANE_ID": "p_3", "TERM_PROGRAM": "tmux"}, terminals.PaneRecord{TermProgram: "tmux"}},
		// The Herdr TUI running inside a Herdr app terminal: walkie cannot tell whose pane it is.
		"herdr tui inside the herdr app": {map[string]string{"HERDR_PANE_ID": "p_3", "HC_TERMINAL_ID": "t7", "TERM_PROGRAM": "ghostty"}, terminals.PaneRecord{TermProgram: "ghostty"}},
		"no known pane":                  {map[string]string{"TERM_PROGRAM": "Apple_Terminal"}, terminals.PaneRecord{TermProgram: "Apple_Terminal"}},
		"rex with half the ids":          {map[string]string{"REX_SESSION": "session:abc", "TERM_PROGRAM": "rex"}, terminals.PaneRecord{TermProgram: "rex"}},
	} {
		t.Run(name, func(t *testing.T) {
			paneEnv(t, tc.env)
			claudeUnderShell(t, at)
			// No real ps or osascript runs: Terminal.app here answers with no tty.
			old := terminals.RealTermRun
			terminals.RealTermRun = func(context.Context, []string, string) (string, error) { return "", errors.New("no tty") }
			t.Cleanup(func() { terminals.RealTermRun = old })
			d := t.TempDir()
			if !terminals.RecordHarnessPID(d, "Claude Code") {
				t.Fatal("terminals.RecordHarnessPID failed")
			}
			got, ok := terminals.SessionPane(d)
			if !ok {
				t.Fatal("no pane record was written")
			}
			got.Program = ""
			if got != tc.want {
				t.Fatalf("pane = %+v, want %+v", got, tc.want)
			}
		})
	}

	t.Run("a missing or garbled file is no record", func(t *testing.T) {
		d := t.TempDir()
		if _, ok := terminals.SessionPane(d); ok {
			t.Fatal("a session with no pane file reported one")
		}
		statedir.WriteFile(filepath.Join(d, "pane"), "{not json\n")
		if _, ok := terminals.SessionPane(d); ok {
			t.Fatal("a garbled pane file reported a pane")
		}
	})
}

// The pane is written again wherever harness-pid is: at start, on resume and on a takeover, so
// it always names the terminal of the session's current owner.
func TestPaneFollowsTheOwnerAtEveryWritePoint(t *testing.T) {
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)

	t.Run("start", func(t *testing.T) {
		s, _, dir := newTestServer(t)
		serveTest(t, s, dir)
		enterTestRepo(t, "shop-api")
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		paneEnv(t, map[string]string{"TMUX_PANE": "%1", "TERM_PROGRAM": "tmux"})
		claudeUnderShell(t, at)
		if n := startSession(t, dir, "work"); n != "1" {
			t.Fatalf("start printed %q", n)
		}
		if got, _ := terminals.SessionPane(filepath.Join(dir, "sessions", "1")); got.Pane != "%1" {
			t.Fatalf("pane after start = %+v", got)
		}
	})

	for _, step := range []string{"resume", "takeover"} {
		t.Run(step, func(t *testing.T) {
			claudeUnderShell(t, at)
			c := newCLI(t.TempDir())
			c.Err = io.Discard
			d := c.SessionDir(1)
			if err := os.MkdirAll(d, 0700); err != nil {
				t.Fatal(err)
			}
			statedir.WriteFile(filepath.Join(d, "harness"), "Claude Code\n")
			statedir.WriteFile(filepath.Join(d, "harness-id"), "old\n")
			statedir.WriteFile(filepath.Join(d, "pane"), `{"backend":"tmux","pane":"%1"}`+"\n")
			paneEnv(t, map[string]string{"TMUX_PANE": "%9", "TERM_PROGRAM": "tmux"})
			if step == "resume" {
				harnessrt.RefreshOwner(&c.Env, 1, harnessrt.Identity{Name: "Claude Code", ID: "old"})
			} else if err := harnessrt.RebindSession(&c.Env, 1, harnessrt.SessionOwner{ID: "old"}, harnessrt.SessionOwner{ID: "new", Evidence: `{"pid":9600002}`}); err != nil {
				t.Fatal(err)
			}
			if got, _ := terminals.SessionPane(d); got.Pane != "%9" {
				t.Fatalf("pane after %s = %+v, want %%9", step, got)
			}
		})
	}

	// Ghostty sets no pane id, so each write finds the terminal by the harness's tty.
	t.Run("ghostty", func(t *testing.T) {
		if runtime.GOOS != "darwin" {
			t.Skip("Ghostty can only be scripted on macOS")
		}
		const id = "0A1B2C3D-4E5F-4A6B-8C7D-9E0F1A2B3C4D"
		inGhostty := map[string]string{"TERM_PROGRAM": "ghostty"}
		only := terminals.PaneRecord{TermProgram: "ghostty"}
		found := terminals.PaneRecord{Backend: "ghostty", Pane: id, Window: "tab-group-1a", TermProgram: "ghostty"}
		for name, tc := range map[string]struct {
			env     map[string]string
			harness bool   // the session has a harness process on record
			answer  string // what Ghostty says for the tty
			fail    error
			want    terminals.PaneRecord
			asked   bool // whether Ghostty is asked at all
		}{
			"the tty matches one terminal":    {inGhostty, true, id + ",tab-group-1a\n", nil, found, true},
			"no terminal has the tty":         {inGhostty, true, "\n", nil, only, true},
			"the harness process is unknown":  {inGhostty, false, id + ",tab-group-1a\n", nil, only, false},
			"Ghostty gives no answer in time": {inGhostty, true, "", context.DeadlineExceeded, only, true},
			"Ghostty refuses":                 {inGhostty, true, "", errors.New("execution error: Not authorized to send Apple events to Ghostty. (-1743)"), only, true},
			"an answer that is not two ids":   {inGhostty, true, id + `",tab-group-1a` + "\n", nil, only, true},
			"tmux inside Ghostty": {map[string]string{"TMUX_PANE": "%3", "TERM_PROGRAM": "ghostty"}, true, id + ",tab-group-1a\n", nil,
				terminals.PaneRecord{Backend: "tmux", Pane: "%3", TermProgram: "ghostty"}, false},
			"Rex inside Ghostty": {map[string]string{"REX_SESSION": "session:abc", "REX_BLOCK": "block:def", "REX_SERVER": "unix:///tmp/rex.sock", "TERM_PROGRAM": "ghostty"}, true, id + ",tab-group-1a\n", nil,
				terminals.PaneRecord{Backend: "rex", Pane: "block:def", Session: "session:abc", Socket: "unix:///tmp/rex.sock", TermProgram: "ghostty"}, false},
		} {
			t.Run(name, func(t *testing.T) {
				paneEnv(t, tc.env)
				claudeUnderShell(t, at)
				scripts := fakeGhostty(t, "ttys009", &tc.answer, tc.fail)
				d := t.TempDir()
				if tc.harness {
					if !terminals.RecordHarnessPID(d, "Claude Code") {
						t.Fatal("terminals.RecordHarnessPID failed")
					}
				} else if !terminals.RecordPane(d) {
					t.Fatal("terminals.RecordPane failed")
				}
				got, _ := terminals.SessionPane(d)
				// The path of the rex program differs from one machine to the next.
				got.Program = ""
				if got != tc.want {
					t.Fatalf("pane = %+v, want %+v", got, tc.want)
				}
				if asked := len(*scripts) > 0; asked != tc.asked {
					t.Fatalf("Ghostty asked = %v, want %v: %q", asked, tc.asked, *scripts)
				}
				for _, s := range *scripts {
					if !strings.Contains(s, "/dev/ttys009") || strings.Contains(s, "front window") {
						t.Fatalf("lookup script %q must find the terminal by its tty only", s)
					}
				}
			})
		}

		t.Run("a later write after the tab moved to another window", func(t *testing.T) {
			paneEnv(t, inGhostty)
			claudeUnderShell(t, at)
			answer := id + ",tab-group-1a\n"
			fakeGhostty(t, "ttys009", &answer, nil)
			d := t.TempDir()
			terminals.RecordHarnessPID(d, "Claude Code")
			answer = id + ",tab-group-2b\n"
			terminals.RecordHarnessPID(d, "Claude Code")
			got, _ := terminals.SessionPane(d)
			if got.Pane != id || got.Window != "tab-group-2b" {
				t.Fatalf("pane = %+v, want the new window", got)
			}
			if place := terminals.SessionPanePlace(got); place.Backend != "ghostty" || place.Container != "tab-group-2b" || place.Socket != "" {
				t.Fatalf("place = %+v, want the Ghostty window as the container", place)
			}
		})

		t.Run("the pane's process is the terminal's pid", func(t *testing.T) {
			ctx := context.Background()
			if got := terminals.PanePIDs(ctx, paneTerm(map[string]string{"osascript": "4321\n"}, nil), found); len(got) != 1 || got[0] != 4321 {
				t.Fatalf("pids = %v, want the terminal's pid", got)
			}
			gone := errors.New(`execution error: Ghostty got an error: Can’t get terminal id "` + id + `". (-1728)`)
			if got := terminals.PanePIDs(ctx, paneTerm(nil, gone), found); got != nil {
				t.Fatalf("pids = %v, want none for a terminal that is gone", got)
			}
			bad := terminals.PaneRecord{Backend: "ghostty", Pane: `x" & (do shell script "id") & "`, Window: "tab-group-1a"}
			if got := terminals.PanePIDs(ctx, paneTerm(map[string]string{"osascript": "4321\n"}, nil), bad); got != nil {
				t.Fatalf("pids = %v, want none for an id that is not one", got)
			}
		})
	})
}

// fakeGhostty answers ps with the harness's tty and osascript with what answer holds at that
// moment, or with fail. It keeps every script it was given.
func fakeGhostty(t *testing.T, tty string, answer *string, fail error) *[]string {
	t.Helper()
	var scripts []string
	old := terminals.RealTermRun
	terminals.RealTermRun = func(_ context.Context, argv []string, _ string) (string, error) {
		switch argv[0] {
		case "ps":
			return tty + "\n", nil
		case "osascript":
			scripts = append(scripts, argv[len(argv)-1])
			return *answer, fail
		}
		return "", nil
	}
	t.Cleanup(func() { terminals.RealTermRun = old })
	return &scripts
}

// paneTerm answers the one pane query each backend makes, and fails every other call.
func paneTerm(answers map[string]string, fail error) terminals.TermRun {
	return func(_ context.Context, argv []string, _ string) (string, error) {
		if fail != nil {
			return "", fail
		}
		key := strings.Join(argv, " ")
		for prefix, out := range answers {
			if strings.HasPrefix(key, prefix) {
				return out, nil
			}
		}
		return "", errors.New("unexpected call: " + key)
	}
}

// terminals.PaneOwned is true only when the pane's own process is the recorded harness process or one of
// its parents, and that harness process still has its recorded start time.
func TestPaneOwnedProvesThePane(t *testing.T) {
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	harness := `{"pid":9600002,"start":` + itoa64(at.Unix()) + `}`
	tmuxPane := `{"backend":"tmux","pane":"%4"}`
	for name, tc := range map[string]struct {
		pane, harnessPID string
		run              terminals.TermRun
		want             bool
	}{
		"tmux pane runs the shell above the harness": {tmuxPane, harness, paneTerm(map[string]string{"tmux -u display-message": "9600003\n"}, nil), true},
		"tmux pane runs the harness itself":          {tmuxPane, harness, paneTerm(map[string]string{"tmux -u display-message": "9600002\n"}, nil), true},
		"herdr pane": {`{"backend":"herdr","pane":"p_1"}`, harness,
			paneTerm(map[string]string{"herdr pane process-info": `{"result":{"process_info":{"foreground_processes":[{"pid":9600002,"argv":["claude"]}]}}}`}, nil), true},
		"rex block": {`{"backend":"rex","pane":"block:b","session":"session:s","socket":"unix:///tmp/r.sock","program":"rex"}`, harness,
			paneTerm(map[string]string{"rex --autostart=false -S unix:///tmp/r.sock block call process -s session:s --block block:b": `{"child":{"pid":9600003}}`}, nil), true},
		"no pane file":                  {"", harness, paneTerm(nil, nil), false},
		"garbled pane file":             {"{nope", harness, paneTerm(nil, nil), false},
		"a pane with no backend":        {`{"term_program":"Apple_Terminal"}`, harness, paneTerm(nil, nil), false},
		"an unknown backend":            {`{"backend":"kitty","pane":"1"}`, harness, paneTerm(nil, nil), false},
		"dead pane":                     {tmuxPane, harness, paneTerm(nil, errors.New("can't find pane: %4")), false},
		"pane runs another process":     {tmuxPane, harness, paneTerm(map[string]string{"tmux -u display-message": "9600099\n"}, nil), false},
		"pane answer is not a pid":      {tmuxPane, harness, paneTerm(map[string]string{"tmux -u display-message": "zsh\n"}, nil), false},
		"no harness-pid":                {tmuxPane, "", paneTerm(map[string]string{"tmux -u display-message": "9600003\n"}, nil), false},
		"recycled harness pid":          {tmuxPane, `{"pid":9600002,"start":5}`, paneTerm(map[string]string{"tmux -u display-message": "9600003\n"}, nil), false},
		"herdr pane runs other process": {`{"backend":"herdr","pane":"p_1"}`, harness, paneTerm(map[string]string{"herdr pane process-info": `{"result":{"process_info":{"foreground_processes":[{"pid":9600099,"argv":["vim"]}]}}}`}, nil), false},
	} {
		t.Run(name, func(t *testing.T) {
			useFakeProcs(t, map[int]fakeProc{
				9600002: {ppid: 9600003, command: "claude", start: lstart(at)},
				9600003: {ppid: 1, command: "-zsh", start: lstart(at)},
				9600099: {ppid: 1, command: "vim", start: lstart(at)},
			})
			d := t.TempDir()
			if tc.pane != "" {
				statedir.WriteFile(filepath.Join(d, "pane"), tc.pane+"\n")
			}
			if tc.harnessPID != "" {
				statedir.WriteFile(filepath.Join(d, "harness-pid"), tc.harnessPID+"\n")
			}
			if _, got := terminals.PaneOwned(context.Background(), tc.run, d); got != tc.want {
				t.Fatalf("terminals.PaneOwned = %v, want %v", got, tc.want)
			}
		})
	}
}

func itoa64(v int64) string { return strconv.FormatInt(v, 10) }

// rexSessionFolder makes session 1 under a fresh state folder with this pane record, and saves
// the Rex server the daemon would use when server is set.
func rexSessionFolder(t *testing.T, pane string, server *terminals.RexServer) string {
	t.Helper()
	state := t.TempDir()
	if server != nil {
		if err := terminals.SaveRexServer(state, *server); err != nil {
			t.Fatal(err)
		}
	}
	d := statedir.SessionDir(state, 1)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, "pane"), pane+"\n")
	return d
}

// The daemon has no rex on its PATH, so a Rex pane record with no program takes the one saved
// in rex-server.json. A pane that names its own program keeps it.
func TestSessionPaneFillsTheSavedRexProgram(t *testing.T) {
	saved := &terminals.RexServer{Socket: "unix:///tmp/r.sock", Program: "/opt/rex/bin/rex"}
	for name, tc := range map[string]struct {
		pane   string
		server *terminals.RexServer
		want   string
	}{
		"a pane with its own program keeps it":         {`{"backend":"rex","pane":"block:b","session":"session:s","socket":"unix:///tmp/r.sock","program":"/usr/local/bin/rex"}`, saved, "/usr/local/bin/rex"},
		"a pane with no program takes the saved one":   {`{"backend":"rex","pane":"block:b","session":"session:s","socket":"unix:///tmp/r.sock"}`, saved, "/opt/rex/bin/rex"},
		"with no saved server the program stays empty": {`{"backend":"rex","pane":"block:b","session":"session:s","socket":"unix:///tmp/r.sock"}`, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			pane, ok := terminals.SessionPane(rexSessionFolder(t, tc.pane, tc.server))
			if !ok || pane.Program != tc.want {
				t.Fatalf("pane %+v ok %v, want program %q", pane, ok, tc.want)
			}
		})
	}
}

// A Rex pane recorded with no program is still proved from the daemon: the call goes to the
// saved program, never to a bare rex the daemon cannot find.
func TestPaneOwnedReachesRexWithTheSavedProgram(t *testing.T) {
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		9600002: {ppid: 9600003, command: "claude", start: lstart(at)},
		9600003: {ppid: 1, command: "-zsh", start: lstart(at)},
	})
	d := rexSessionFolder(t, `{"backend":"rex","pane":"block:b","session":"session:s","socket":"unix:///tmp/r.sock"}`,
		&terminals.RexServer{Socket: "unix:///tmp/r.sock", Program: "/opt/rex/bin/rex"})
	statedir.WriteFile(filepath.Join(d, "harness-pid"), `{"pid":9600002,"start":`+itoa64(at.Unix())+"}\n")
	run := paneTerm(map[string]string{"/opt/rex/bin/rex --autostart=false -S unix:///tmp/r.sock block call process -s session:s --block block:b": `{"child":{"pid":9600003}}`}, nil)
	if _, owned := terminals.PaneOwned(context.Background(), run, d); !owned {
		t.Fatal("a Rex pane with no program was not proved through the saved program")
	}
}

// A start that cannot make its group gives the number back and leaves no session folder, even
// though it already wrote the pane.
func TestFailedStartLeavesNoPaneBehind(t *testing.T) {
	s, wa, dir := newTestServer(t)
	wa.makeGroup = func() (string, error) { return "", errors.New("group refused") }
	serveTest(t, s, dir)
	enterTestRepo(t, "shop-api")
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	paneEnv(t, map[string]string{"TMUX_PANE": "%1", "TERM_PROGRAM": "tmux"})
	claudeUnderShell(t, time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC))
	runTestCLI(t, dir, "start", "work")
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); !os.IsNotExist(err) {
		t.Fatalf("a failed start left its session folder: %v", err)
	}
}

// The pane record keeps the tmux server the pane lives on, taken from $TMUX.
func TestPaneFromEnvKeepsTheTmuxSocket(t *testing.T) {
	paneEnv(t, map[string]string{"TMUX_PANE": "%5"})
	t.Setenv("TMUX", "/private/tmp/tmux-501/default,4321,0")
	rec := terminals.PaneFromEnv()
	if rec.Backend != "tmux" || rec.Pane != "%5" || rec.Socket != "/private/tmp/tmux-501/default" || rec.ServerPID != "4321" {
		t.Fatalf("pane %+v", rec)
	}
}

// Only a real pid tells one tmux server from the next one on the same socket, so anything else
// in that place is left out.
func TestPaneFromEnvKeepsOnlyARealTmuxServerPid(t *testing.T) {
	for _, tmux := range []string{"", "/tmp/s", "/tmp/s,", "/tmp/s,,0", "/tmp/s,abc,0", "/tmp/s,0,0", "/tmp/s,-5,0", "/tmp/s, 12,0", "/tmp/s,12x,0", "/tmp/s,1.5,0"} {
		paneEnv(t, map[string]string{"TMUX_PANE": "%5"})
		t.Setenv("TMUX", tmux)
		if rec := terminals.PaneFromEnv(); rec.ServerPID != "" {
			t.Fatalf("TMUX %q gave pane %+v, want no server pid", tmux, rec)
		}
	}
	// A pid with no usable socket still names the server.
	paneEnv(t, map[string]string{"TMUX_PANE": "%5"})
	t.Setenv("TMUX", "rel.sock,77,0")
	if rec := terminals.PaneFromEnv(); rec.ServerPID != "77" {
		t.Fatalf("pane %+v, want server pid 77", rec)
	}
	// Other backends never carry one.
	paneEnv(t, map[string]string{"HERDR_PANE_ID": "p1", "TMUX": "/tmp/s,77,0"})
	if rec := terminals.PaneFromEnv(); rec.ServerPID != "" || rec.Backend != "herdr" {
		t.Fatalf("pane %+v, want a herdr pane with no server pid", rec)
	}
}

// Every tmux command walkie runs against a recorded pane names that pane's socket.
func TestTmuxPaneCommandsUseThePaneSocket(t *testing.T) {
	const sock = "/private/tmp/tmux-501/default"
	var calls [][]string
	run := func(_ context.Context, argv []string, _ string) (string, error) {
		calls = append(calls, argv)
		return "", nil
	}
	pane := terminals.PaneRecord{Backend: "tmux", Pane: "%5", Socket: sock}
	if err := terminals.TypeInto(context.Background(), run, pane, "hi"); err != nil {
		t.Fatal(err)
	}
	terminals.PanePIDs(context.Background(), run, pane)
	terminals.PaneScreenIdle(context.Background(), run, pane, "Claude Code")
	for _, call := range calls {
		if !socketArg(call, sock) {
			t.Fatalf("call without the pane's socket: %v", call)
		}
	}
}

// A relative $TMUX socket would resolve against the daemon's own folder, so it proves nothing
// and is dropped like a missing one.
func TestPaneFromEnvDropsARelativeTmuxSocket(t *testing.T) {
	paneEnv(t, map[string]string{"TMUX_PANE": "%5"})
	t.Setenv("TMUX", "rel.sock,4321,0")
	if rec := terminals.PaneFromEnv(); rec.Socket != "" {
		t.Fatalf("pane %+v, want no socket", rec)
	}
}

// fakeTerminalApp answers ps with the harness's tty and osascript with a window id, and keeps
// every script it was given.
func fakeTerminalApp(t *testing.T, tty, window string) *[]string {
	t.Helper()
	var scripts []string
	old := terminals.RealTermRun
	terminals.RealTermRun = func(_ context.Context, argv []string, _ string) (string, error) {
		switch argv[0] {
		case "ps":
			return tty + "\n", nil
		case "osascript":
			scripts = append(scripts, argv[len(argv)-1])
			return window + "\n", nil
		}
		return "", nil
	}
	t.Cleanup(func() { terminals.RealTermRun = old })
	return &scripts
}

// A session in Terminal.app records the harness's tty and its window, on every write, so a later
// turn never loses what the tab rename needs.
func TestTerminalAppPaneKeepsItsTTYAndWindow(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Terminal.app only exists on macOS")
	}
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	paneEnv(t, map[string]string{"TERM_PROGRAM": "Apple_Terminal"})
	claudeUnderShell(t, at)
	scripts := fakeTerminalApp(t, "ttys003", "42")
	d := t.TempDir()
	want := terminals.PaneRecord{Backend: "terminal", Pane: "/dev/ttys003", Window: "42", TermProgram: "Apple_Terminal"}
	for turn := 1; turn <= 2; turn++ {
		if !terminals.RecordHarnessPID(d, "Claude Code") {
			t.Fatal("terminals.RecordHarnessPID failed")
		}
		got, _ := terminals.SessionPane(d)
		if got != want {
			t.Fatalf("turn %d: pane = %+v, want %+v", turn, got, want)
		}
	}
	for _, s := range *scripts {
		if strings.Contains(s, "front window") || strings.Contains(s, "selected tab") || !strings.Contains(s, "/dev/ttys003") {
			t.Fatalf("window lookup script %q must find the tab by its tty only", s)
		}
	}
}

// When Terminal names no window for the tty, the record keeps the tty and leaves Window empty,
// so no rename aims at a guessed window.
func TestTerminalAppPaneWithNoWindowLeavesItEmpty(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Terminal.app only exists on macOS")
	}
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	paneEnv(t, map[string]string{"TERM_PROGRAM": "Apple_Terminal"})
	claudeUnderShell(t, at)
	fakeTerminalApp(t, "ttys003", "")
	d := t.TempDir()
	if !terminals.RecordHarnessPID(d, "Claude Code") {
		t.Fatal("terminals.RecordHarnessPID failed")
	}
	got, _ := terminals.SessionPane(d)
	if got.Backend != "terminal" || got.Pane != "/dev/ttys003" || got.Window != "" {
		t.Fatalf("pane = %+v, want the tty and no window", got)
	}
}

// Rex does not always export REX_SESSION. A pane with its block and server still belongs to Rex,
// so walkie asks Rex which session holds the block, and only then calls it Rex.
func TestPaneFromEnvAsksRexForAMissingSession(t *testing.T) {
	for name, tc := range map[string]struct {
		env       map[string]string
		answer    string
		fail      bool
		wantPane  terminals.PaneRecord
		wantBack  string
		wantCalls int
	}{
		"REX_SESSION set asks nothing": {
			env:      map[string]string{"REX_SESSION": "session:abc", "REX_BLOCK": "block:def", "REX_SERVER": "unix:///tmp/rex.sock"},
			wantPane: terminals.PaneRecord{Backend: "rex", Pane: "block:def", Session: "session:abc", Socket: "unix:///tmp/rex.sock"},
			wantBack: "rex",
		},
		"no REX_SESSION and Rex names it": {
			env: map[string]string{"REX_BLOCK": "block:def", "REX_SERVER": "unix:///tmp/rex.sock"}, answer: "session:xyz",
			wantPane: terminals.PaneRecord{Backend: "rex", Pane: "block:def", Session: "session:xyz", Socket: "unix:///tmp/rex.sock"},
			wantBack: "rex", wantCalls: 2,
		},
		"no REX_SESSION and Rex fails": {
			env: map[string]string{"REX_BLOCK": "block:def", "REX_SERVER": "unix:///tmp/rex.sock"}, fail: true,
			wantBack: "terminal", wantCalls: 2,
		},
		"no REX_SESSION and Rex names none": {
			env:      map[string]string{"REX_BLOCK": "block:def", "REX_SERVER": "unix:///tmp/rex.sock"},
			wantBack: "terminal", wantCalls: 2,
		},
		"no block asks nothing": {
			env:      map[string]string{"REX_SERVER": "unix:///tmp/rex.sock"},
			wantBack: "terminal",
		},
		"tmux inside rex stays tmux": {
			env:      map[string]string{"TMUX_PANE": "%2", "REX_BLOCK": "block:def", "REX_SERVER": "unix:///tmp/rex.sock"},
			wantPane: terminals.PaneRecord{Backend: "tmux", Pane: "%2"}, wantBack: "rex", wantCalls: 1, answer: "session:xyz",
		},
	} {
		t.Run(name, func(t *testing.T) {
			paneEnv(t, tc.env)
			t.Setenv("HERDR_ENV", "")
			calls := 0
			old := terminals.RexSessionOfBlock
			terminals.RexSessionOfBlock = func() (string, error) {
				calls++
				if tc.fail {
					return "", errors.New("rex is down")
				}
				return tc.answer, nil
			}
			t.Cleanup(func() { terminals.RexSessionOfBlock = old })
			got := terminals.PaneFromEnv()
			got.Program = ""
			if got != tc.wantPane {
				t.Fatalf("pane %+v, want %+v", got, tc.wantPane)
			}
			if b := wsops.DefaultWorkspaceBackend(); b != tc.wantBack {
				t.Fatalf("backend %q, want %q", b, tc.wantBack)
			}
			if calls != tc.wantCalls {
				t.Fatalf("asked Rex %d times, want %d", calls, tc.wantCalls)
			}
		})
	}
}

// The real ask reads session_id and block_id from rex whoami, and an answer about another
// block names no session, so a pane never takes another pane's session.
func TestRexSessionOfBlockReadsWhoami(t *testing.T) {
	for name, tc := range map[string]struct {
		answer string
		fail   bool
		want   string
	}{
		"its own block":    {answer: `{"session_id":"session:s1","block_id":"block:b1","window_id":"window:w1"}`, want: "session:s1"},
		"another block":    {answer: `{"session_id":"session:s2","block_id":"block:b9"}`},
		"not json":         {answer: "rex: no server"},
		"rex fails":        {fail: true},
		"no session in it": {answer: `{"block_id":"block:b1"}`},
	} {
		t.Run(name, func(t *testing.T) {
			paneEnv(t, map[string]string{"REX_BLOCK": "block:b1", "REX_SERVER": "unix:///tmp/rex.sock"})
			oldRun, oldLook := terminals.RealTermRun, platform.LookProgram
			var argv []string
			terminals.RealTermRun = func(_ context.Context, a []string, _ string) (string, error) {
				argv = a
				if tc.fail {
					return "", errors.New("exit 1")
				}
				return tc.answer, nil
			}
			platform.LookProgram = func(string) (string, error) { return "/opt/rex", nil }
			t.Cleanup(func() { terminals.RealTermRun, platform.LookProgram = oldRun, oldLook })
			got, _ := terminals.RexSessionOfBlock()
			if got != tc.want {
				t.Fatalf("session %q, want %q", got, tc.want)
			}
			if strings.Join(argv, " ") != "/opt/rex --autostart=false -S unix:///tmp/rex.sock whoami --json" {
				t.Fatalf("argv %q", argv)
			}
		})
	}
}

// socketArg says whether argv names socket right after a -S.
func socketArg(argv []string, socket string) bool {
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "-S" && argv[i+1] == socket {
			return true
		}
	}
	return false
}
