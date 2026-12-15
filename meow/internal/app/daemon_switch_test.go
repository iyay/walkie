package app

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/cmdline"
	"walkie/internal/platform"
	"walkie/internal/wire"

	"walkie/internal/daemonapi"
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
)

// startCommandText is the service start command this platform must run, as loginTest records it.
func startCommandText() string {
	if runtime.GOOS == "darwin" {
		return fmt.Sprintf("launchctl kickstart gui/%d/com.walkie-skill.daemon", os.Getuid())
	}
	return "systemctl --user start walkie.service"
}

// writeAgentFile makes the login agent file under the test HOME and gives its path.
func writeAgentFile(t *testing.T) string {
	t.Helper()
	path, err := upkeep.LoginFile(upkeep.LoginPlanFor())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("agent"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// switchSeams replaces the daemon probe and the quit wait, and counts the quit requests.
func switchSeams(t *testing.T, answers func() bool, ask func(wire.Request) (daemonapi.Response, error)) *[]string {
	t.Helper()
	var asked []string
	oldAsk, oldAnswers, oldWait := upkeep.DaemonAsk, upkeep.DaemonAnswers, upkeep.DaemonQuitWait
	upkeep.DaemonAsk = func(c *clienv.Env, r wire.Request) (daemonapi.Response, error) {
		asked = append(asked, r.Cmd)
		return ask(r)
	}
	upkeep.DaemonAnswers = func(c *clienv.Env) bool { return answers() }
	upkeep.DaemonQuitWait = 200 * time.Millisecond
	t.Cleanup(func() { upkeep.DaemonAsk, upkeep.DaemonAnswers, upkeep.DaemonQuitWait = oldAsk, oldAnswers, oldWait })
	return &asked
}

func TestServerQuitAnswersThenServeReturnsNil(t *testing.T) {
	s, _, dir := newTestServer(t)
	ln, err := platform.ListenSocket(filepath.Join(dir, "meow.sock"))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.serve(ln) }()

	resp, err := newCLI(dir).Ask(wire.Request{Cmd: "quit"})
	if err != nil || !resp.OK {
		t.Fatalf("quit answer %+v, %v; want ok", resp, err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve after quit returned %v, want nil so the process exits 0", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("serve did not return after quit")
	}
	if conn, err := net.DialTimeout("unix", filepath.Join(dir, "meow.sock"), 200*time.Millisecond); err == nil {
		conn.Close()
		t.Fatal("the socket still answers after quit")
	}
}

// A daemon in the middle of a long send holds s.mu. Quit must not wait for it.
func TestServerQuitAnswersWhileTheServerIsBusy(t *testing.T) {
	s, _, dir := newTestServer(t)
	ln, err := platform.ListenSocket(filepath.Join(dir, "meow.sock"))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.serve(ln) }()

	s.mu.Lock()
	defer s.mu.Unlock()
	answer := make(chan daemonapi.Response, 1)
	go func() {
		resp, _ := newCLI(dir).Ask(wire.Request{Cmd: "quit"})
		answer <- resp
	}()
	select {
	case resp := <-answer:
		if !resp.OK {
			t.Fatalf("busy quit answer %+v, want ok", resp)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("quit waited for the busy server")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve after a busy quit returned %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("serve did not return after a busy quit")
	}
}

func TestDaemonSwitchOffStopsALiveDaemonAndWritesTheMark(t *testing.T) {
	_, calls := loginTest(t)
	agent := writeAgentFile(t)
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)

	code, out, errOut := runTestCLI(t, dir, "daemon", "off")
	if code != 0 {
		t.Fatalf("daemon off: exit %d (%q %q)", code, out, errOut)
	}
	if !statedir.FileExists(filepath.Join(dir, "meow-off")) {
		t.Fatal("daemon off must write the off mark")
	}
	if platform.ProbeDaemon(t.Context(), filepath.Join(dir, "meow.sock")) {
		t.Fatal("a daemon still answers after daemon off")
	}
	if len(*calls) != 0 {
		t.Fatalf("daemon off ran service commands %v; it must never load or unload the agent", *calls)
	}
	if data, _ := os.ReadFile(agent); string(data) != "agent" {
		t.Fatalf("daemon off changed the login agent file: %q", data)
	}
}

func TestDaemonSwitchOffWithNoDaemonWritesTheMarkOnly(t *testing.T) {
	_, calls := loginTest(t)
	agent := writeAgentFile(t)
	dir := t.TempDir()
	code, _, errOut := runTestCLI(t, dir, "daemon", "off")
	if code != 0 {
		t.Fatalf("daemon off with no daemon: exit %d (%q)", code, errOut)
	}
	if !statedir.FileExists(filepath.Join(dir, "meow-off")) {
		t.Fatal("the off mark must be written even with no daemon")
	}
	if len(*calls) != 0 || !statedir.FileExists(agent) {
		t.Fatalf("the login agent must stay as it is (calls %v)", *calls)
	}
}

func TestDaemonSwitchOffKeepsTheDaemonWhenTheMarkCannotBeWritten(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	loginTest(t)
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	asked := switchSeams(t, func() bool { return true }, func(wire.Request) (daemonapi.Response, error) { return daemonapi.Response{OK: true}, nil })
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0700) })

	code, _, errOut := runTestCLI(t, dir, "daemon", "off")
	if code != 1 {
		t.Fatalf("daemon off with a read-only folder: exit %d, want 1 (%q)", code, errOut)
	}
	if len(*asked) != 0 {
		t.Fatalf("daemon off sent %v although the mark was not written; the daemon must keep running", *asked)
	}
	if !platform.ProbeDaemon(t.Context(), filepath.Join(dir, "meow.sock")) {
		t.Fatal("the daemon stopped although the mark was not written")
	}
}

func TestDaemonSwitchOffFailsWhenTheDaemonRefusesQuit(t *testing.T) {
	loginTest(t)
	switchSeams(t, func() bool { return true }, func(wire.Request) (daemonapi.Response, error) {
		return daemonapi.Response{Error: "unknown command quit"}, nil
	})
	dir := t.TempDir()
	code, _, errOut := runTestCLI(t, dir, "daemon", "off")
	if code != 1 {
		t.Fatalf("daemon off with an old daemon: exit %d, want 1", code)
	}
	if !statedir.FileExists(filepath.Join(dir, "meow-off")) {
		t.Fatal("the off mark stays written when the daemon cannot be stopped")
	}
	if !strings.Contains(errOut, "unknown command quit") {
		t.Fatalf("the refusal should say why, got %q", errOut)
	}
}

func TestDaemonSwitchOffFailsWhenTheDaemonKeepsAnswering(t *testing.T) {
	loginTest(t)
	asked := switchSeams(t, func() bool { return true }, func(wire.Request) (daemonapi.Response, error) { return daemonapi.Response{OK: true}, nil })
	dir := t.TempDir()
	code, _, errOut := runTestCLI(t, dir, "daemon", "off")
	if code != 1 {
		t.Fatalf("daemon off when the daemon stays up: exit %d, want 1 (%q)", code, errOut)
	}
	if len(*asked) != 1 || (*asked)[0] != "quit" {
		t.Fatalf("daemon off asked %v, want one quit", *asked)
	}
	if !strings.Contains(errOut, "still answers") {
		t.Fatalf("the failure should say the daemon still answers, got %q", errOut)
	}
}

func TestDaemonSwitchOnWithTheAgentFileClearsTheMarkAndStartsIt(t *testing.T) {
	_, calls := loginTest(t)
	writeAgentFile(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTestCLI(t, dir, "daemon", "on")
	if code != 0 {
		t.Fatalf("daemon on: exit %d (%q %q)", code, out, errOut)
	}
	if statedir.FileExists(filepath.Join(dir, "meow-off")) {
		t.Fatal("daemon on must clear the off mark")
	}
	if len(*calls) != 1 || (*calls)[0] != startCommandText() {
		t.Fatalf("service commands %v, want exactly %q", *calls, startCommandText())
	}
}

func TestDaemonSwitchOnWithoutTheAgentFileStartsNothing(t *testing.T) {
	_, calls := loginTest(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTestCLI(t, dir, "daemon", "on")
	if code != 0 {
		t.Fatalf("daemon on with no agent: exit %d (%q %q)", code, out, errOut)
	}
	if statedir.FileExists(filepath.Join(dir, "meow-off")) {
		t.Fatal("daemon on must clear the off mark")
	}
	if len(*calls) != 0 {
		t.Fatalf("daemon on ran %v with no login agent file; it must start nothing", *calls)
	}
	if !strings.Contains(out, "next command") {
		t.Fatalf("daemon on should say the next command starts the daemon, got %q", out)
	}
}

func TestDaemonSwitchOnWithNoMarkIsFine(t *testing.T) {
	loginTest(t)
	dir := t.TempDir()
	if code, _, errOut := runTestCLI(t, dir, "daemon", "on"); code != 0 {
		t.Fatalf("daemon on with no mark: exit %d (%q)", code, errOut)
	}
}

// A ban that has not ended keeps the daemon off: daemon on names the end, keeps the mark and
// starts nothing. Once the ban ends, and for the other reasons, daemon on clears the mark.
func TestDaemonSwitchOnWaitsOutABan(t *testing.T) {
	now := time.Now()
	rows := []struct {
		name  string
		mark  platform.OffState
		holds bool
	}{
		{"a ban that holds", platform.OffState{Reason: platform.OffBanned, Stopped: now, Until: now.Add(2 * time.Hour)}, true},
		{"a ban that ended", platform.OffState{Reason: platform.OffBanned, Stopped: now.Add(-3 * time.Hour), Until: now.Add(-time.Hour)}, false},
		{"replaced", platform.OffState{Reason: platform.OffReplaced, Stopped: now}, false},
		{"outdated", platform.OffState{Reason: platform.OffOutdated, Stopped: now}, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			_, calls := loginTest(t)
			writeAgentFile(t)
			dir := t.TempDir()
			if err := platform.WriteOffMark(dir, row.mark); err != nil {
				t.Fatal(err)
			}
			code, _, errOut := runTestCLI(t, dir, "daemon", "on")
			if !row.holds {
				if code != 0 || statedir.FileExists(filepath.Join(dir, "meow-off")) || len(*calls) != 1 {
					t.Fatalf("daemon on: exit %d, calls %v (%q); want the mark cleared and one start", code, *calls, errOut)
				}
				return
			}
			if code != 1 || len(*calls) != 0 || !strings.Contains(errOut, row.mark.Line(time.Now())) {
				t.Fatalf("daemon on during a ban: exit %d, calls %v, err %q; want 1, no start and the end", code, *calls, errOut)
			}
			if st, off := platform.ReadOffMark(dir); !off || st.Reason != platform.OffBanned {
				t.Fatalf("daemon on during a ban left mark %+v (off %v), want the ban kept", st, off)
			}
		})
	}
}

// daemon off over a mark the daemon wrote keeps the reason, so off then on cannot clear a ban.
func TestDaemonSwitchOffKeepsTheReasonOfAMark(t *testing.T) {
	loginTest(t)
	switchSeams(t, func() bool { return false }, func(wire.Request) (daemonapi.Response, error) { return daemonapi.Response{OK: true}, nil })
	dir := t.TempDir()
	ban := platform.OffState{Reason: platform.OffBanned, Stopped: time.Now(), Until: time.Now().Add(2 * time.Hour)}
	if err := platform.WriteOffMark(dir, ban); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runTestCLI(t, dir, "daemon", "off"); code != 0 {
		t.Fatalf("daemon off: exit %d (%q)", code, errOut)
	}
	if st, off := platform.ReadOffMark(dir); !off || st.Reason != platform.OffBanned {
		t.Fatalf("daemon off left mark %+v (off %v), want the ban kept", st, off)
	}
}

func TestDaemonSwitchOnReportsAStartThatFailsButStaysOn(t *testing.T) {
	loginTest(t)
	writeAgentFile(t)
	upkeep.LoginRunner = func(string, ...string) error { return errors.New("service is not loaded") }
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runTestCLI(t, dir, "daemon", "on")
	if code != 1 {
		t.Fatalf("daemon on with a failing start: exit %d, want 1", code)
	}
	if statedir.FileExists(filepath.Join(dir, "meow-off")) {
		t.Fatal("the mark is cleared even when the start fails")
	}
	if !strings.Contains(errOut, "service is not loaded") {
		t.Fatalf("the failure should say why, got %q", errOut)
	}
}

func TestDaemonSwitchOnCannotClearAMarkItCannotRemove(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes anywhere")
	}
	_, calls := loginTest(t)
	writeAgentFile(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0700) })
	code, _, _ := runTestCLI(t, dir, "daemon", "on")
	if code != 1 {
		t.Fatalf("daemon on with a mark that stays: exit %d, want 1", code)
	}
	if len(*calls) != 0 {
		t.Fatalf("daemon on started the service %v although the mark is still set", *calls)
	}
}

func TestDaemonSwitchStatusSaysMarkAgentAndDaemon(t *testing.T) {
	replaced := platform.OffState{Reason: platform.OffReplaced, Stopped: time.Now()}
	marks := []struct {
		name string
		// write puts the mark in dir; nil leaves it out.
		write func(dir string) error
		line  string
	}{
		{"none", nil, "off mark: not set"},
		{"empty", func(dir string) error { return os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600) }, "off mark: set"},
		{"replaced", func(dir string) error { return platform.WriteOffMark(dir, replaced) }, "off mark: set (" + replaced.Line(time.Now()) + ")"},
	}
	for _, mark := range marks {
		for _, agent := range []bool{false, true} {
			for _, answering := range []bool{false, true} {
				name := fmt.Sprintf("mark=%s agent=%v answering=%v", mark.name, agent, answering)
				t.Run(name, func(t *testing.T) {
					_, calls := loginTest(t)
					switchSeams(t, func() bool { return answering }, func(wire.Request) (daemonapi.Response, error) { return daemonapi.Response{OK: true}, nil })
					dir := t.TempDir()
					if mark.write != nil {
						if err := mark.write(dir); err != nil {
							t.Fatal(err)
						}
					}
					if agent {
						writeAgentFile(t)
					}
					code, out, errOut := runTestCLI(t, dir, "daemon", "status")
					if code != 0 {
						t.Fatalf("exit %d (%q)", code, errOut)
					}
					want := mark.line + "\n" +
						map[bool]string{true: "login agent: installed", false: "login agent: not installed"}[agent] + "\n" +
						map[bool]string{true: "daemon: answering", false: "daemon: not answering"}[answering] + "\n"
					if out != want {
						t.Fatalf("status output\n%q\nwant\n%q", out, want)
					}
					if len(*calls) != 0 || statedir.FileExists(filepath.Join(dir, "meow-off")) != (mark.write != nil) {
						t.Fatalf("status must change nothing (calls %v)", *calls)
					}
				})
			}
		}
	}
}

// The three words are subcommands only in the first position and only alone; any other
// first word is still the state folder.
func TestCLIDaemonRoutesTheThreeWordsAndNothingElse(t *testing.T) {
	loginTest(t)
	var started string
	old := cmdline.DaemonMain
	cmdline.DaemonMain = func(d, p string) error { started = d; return nil }
	t.Cleanup(func() { cmdline.DaemonMain = old })

	dir := t.TempDir()
	other := t.TempDir()
	os.WriteFile(filepath.Join(other, "self"), []byte("62800000001"), 0600)

	for _, word := range []string{"on", "off", "status"} {
		started = ""
		runTestCLI(t, dir, "daemon", word)
		if started != "" {
			t.Fatalf("daemon %s ran the daemon on %q; it is a subcommand", word, started)
		}
	}
	if code, _, errOut := runTestCLI(t, dir, "daemon", "off", "extra"); code != 2 || !strings.Contains(errOut, "usage") {
		t.Fatalf("daemon off extra: exit %d (%q), want the usage and 2", code, errOut)
	}
	if code, _, _ := runTestCLI(t, dir, "daemon", other); code != 0 || started != other {
		t.Fatalf("daemon <folder>: exit %d, started %q, want %q", code, started, other)
	}
}

func TestUsageListsTheDaemonSwitchAndTheDetachFlag(t *testing.T) {
	for _, want := range []string{"daemon [state] [phone] | on | off | status", "watch <n> [--once|--detach]"} {
		if !strings.Contains(cmdline.UsageText, want) {
			t.Fatalf("usage text lacks %q", want)
		}
	}
}

func TestKillSwitchMessageNamesTheDaemonSwitch(t *testing.T) {
	msg := platform.ErrMeowOff.Error()
	if !strings.Contains(msg, "walkie daemon on") || strings.Contains(msg, "/walkie meow") {
		t.Fatalf("platform.ErrMeowOff says %q; it must name walkie daemon on", msg)
	}
}
