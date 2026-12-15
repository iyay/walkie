package app

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"walkie/internal/buildinfo"
	"walkie/internal/clienv"
	"walkie/internal/cmdline"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
	"walkie/internal/wiring/wiringtest"
)

// doctorOwner is the owner process of session n in these tests; its start is doctorAt.
func doctorOwner(n int) int { return 9802000 + n }

var doctorAt = time.Unix(1000, 0)

// doctorSession makes session n of OMP with a group, a label and an owner record. Whether the
// owner runs is up to the fake process table the test sets.
func doctorSession(t *testing.T, s *server, dir string, n int) string {
	t.Helper()
	d := filepath.Join(dir, "sessions", strconv.Itoa(n))
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	group := makeGroup(t, s, "#"+strconv.Itoa(n)+" work")
	for name, body := range map[string]string{
		"group":      group + "\n",
		"label":      "work\n",
		"harness":    "OMP\n",
		"harness-id": "own-" + strconv.Itoa(n) + "\n",
		"owner":      `{"pid":` + strconv.Itoa(doctorOwner(n)) + `,"start":` + strconv.FormatInt(doctorAt.Unix(), 10) + `}` + "\n",
	} {
		statedir.WriteFile(filepath.Join(d, name), body)
	}
	clienv.TouchSeen(d)
	return d
}

// liveOwners makes the owners of these sessions run.
func liveOwners(t *testing.T, ns ...int) {
	t.Helper()
	procs := map[int]fakeProc{}
	for _, n := range ns {
		procs[doctorOwner(n)] = fakeProc{ppid: 1, command: "omp", start: lstart(doctorAt)}
	}
	useFakeProcs(t, procs)
}

// runningWatcher gives session n a watcher process that runs.
func runningWatcher(t *testing.T, d string) {
	t.Helper()
	const pid = 9802900
	statedir.WriteFile(filepath.Join(d, "watch.pid"), strconv.Itoa(pid)+"\n")
	old := statedir.ProcessAliveFunc
	statedir.ProcessAliveFunc = func(p int) bool { return p == pid || old(p) }
	t.Cleanup(func() { statedir.ProcessAliveFunc = old })
}

// doctorLines runs walkie doctor with a home whose hooks are all wired, so the run never
// reads the real home, and splits its output into lines.
func doctorLines(t *testing.T, dir string, args ...string) (int, []string, string) {
	t.Helper()
	home := t.TempDir()
	wiringtest.WriteSettings(t, home, ".claude/settings.json", claudeWired)
	return doctorLinesIn(t, dir, home, args...)
}

// doctorLinesIn is doctorLines with a home the test made.
func doctorLinesIn(t *testing.T, dir, home string, args ...string) (int, []string, string) {
	t.Helper()
	t.Setenv("HOME", home)
	code, out, errOut := runTestCLI(t, dir, append([]string{"doctor"}, args...)...)
	return code, strings.Split(strings.TrimRight(out, "\n"), "\n"), errOut
}

// lineWith finds the one line that starts with prefix.
func doctorLine(lines []string, prefix string) string {
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			return l
		}
	}
	return ""
}

func TestDoctorHealthyIsAllOK(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	d := doctorSession(t, s, dir, 1)
	liveOwners(t, 1)
	runningWatcher(t, d)
	code, lines, errOut := doctorLines(t, dir)
	if code != 0 {
		t.Fatalf("exit %d %q %q", code, lines, errOut)
	}
	for _, l := range lines[:len(lines)-1] {
		if !strings.HasPrefix(l, "ok ") {
			t.Fatalf("line %q in a healthy state, all: %q", l, lines)
		}
	}
	if last := lines[len(lines)-1]; last != "doctor: "+strconv.Itoa(len(lines)-1)+" ok, 0 fix, 0 unknown" {
		t.Fatalf("count line %q for %d lines", last, len(lines)-1)
	}
}

func TestDoctorArguments(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	doctorSession(t, s, dir, 1)
	liveOwners(t, 1)
	for _, args := range [][]string{{"x"}, {"--zap"}, {"1", "2"}} {
		if code, _, errOut := doctorLines(t, dir, args...); code != 2 || !strings.Contains(errOut, "usage: walkie doctor") {
			t.Fatalf("%v: exit %d %q", args, code, errOut)
		}
	}
	if code, _, errOut := doctorLines(t, dir, "7"); code != 2 || !strings.Contains(errOut, "walkie doctor: no session #7") {
		t.Fatalf("unknown session: exit %d %q", code, errOut)
	}
}

func TestDoctorDaemonStates(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T) string
		want  string
	}{
		{"answers and linked", func(t *testing.T) string {
			s, _, dir := newTestServer(t)
			serveTest(t, s, dir)
			return dir
		}, "ok daemon: "},
		{"answers and not linked", func(t *testing.T) string {
			s, wa, dir := newTestServer(t)
			wa.user = ""
			serveTest(t, s, dir)
			return dir
		}, "fix daemon: no WhatsApp account is linked; run walkie setup <phone>"},
		{"answers for another account", func(t *testing.T) string {
			s, _, dir := newTestServer(t)
			s.wrong = true
			serveTest(t, s, dir)
			return dir
		}, "fix daemon: " + daemonapi.WrongAccountRefusal},
		{"off mark set", func(t *testing.T) string {
			_, _, dir := newTestServer(t)
			statedir.WriteFile(filepath.Join(dir, "meow-off"), "")
			return dir
		}, "ok daemon: turned off on purpose; turn it on with walkie daemon on"},
		{"off mark with a reason", func(t *testing.T) string {
			_, _, dir := newTestServer(t)
			if err := platform.WriteOffMark(dir, platform.OffState{Reason: platform.OffReplaced, Stopped: time.Now()}); err != nil {
				t.Fatal(err)
			}
			return dir
		}, "fix daemon: " + platform.OffState{Reason: platform.OffReplaced}.Line(time.Now())},
		{"no answer", func(t *testing.T) string {
			_, _, dir := newTestServer(t)
			return dir
		}, "fix daemon: does not answer; the next walkie start or walkie send starts it; with a login agent, walkie daemon on"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := tc.setup(t)
			_, lines, errOut := doctorLines(t, dir)
			got := doctorLine(lines, "ok daemon") + doctorLine(lines, "fix daemon")
			if !strings.HasPrefix(got, tc.want) {
				t.Fatalf("daemon line %q, want %q (all %q %q)", got, tc.want, lines, errOut)
			}
		})
	}
}

func TestDoctorSessionStates(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, s *server, dir, d string)
		want  []string
	}{
		{"owner alive, watcher running", func(t *testing.T, s *server, dir, d string) {
			liveOwners(t, 1)
			runningWatcher(t, d)
		}, []string{"ok session #1 owner: alive", "ok session #1 watcher: running"}},
		{"owner gone", func(t *testing.T, s *server, dir, d string) {
			useFakeProcs(t, nil)
		}, []string{"fix session #1 owner: gone; run walkie prune"}},
		{"owner cannot tell", func(t *testing.T, s *server, dir, d string) {
			useFakeProcs(t, nil)
			// The owner runs, but its start time cannot be read.
			old := statedir.ProcessAliveFunc
			statedir.ProcessAliveFunc = func(p int) bool { return p == doctorOwner(1) || old(p) }
			t.Cleanup(func() { statedir.ProcessAliveFunc = old })
		}, []string{"unknown session #1 owner: "}},
		{"watcher paused by the user", func(t *testing.T, s *server, dir, d string) {
			liveOwners(t, 1)
			statedir.WriteFile(filepath.Join(d, "stop"), "")
		}, []string{"ok session #1 watcher: paused by the user; resume with walkie resume 1"}},
		{"watcher stopped on idle", func(t *testing.T, s *server, dir, d string) {
			liveOwners(t, 1)
			statedir.WriteFile(filepath.Join(d, "idle"), "")
		}, []string{"fix session #1 watcher: stopped after a long quiet; run walkie resume 1"}},
		{"idle stop with a waiter that holds the pause", func(t *testing.T, s *server, dir, d string) {
			liveOwners(t, 1)
			statedir.WriteFile(filepath.Join(d, "idle"), "")
			holdPauseLock(t, d)
		}, []string{"fix session #1 watcher: stopped after a long quiet; run walkie resume 1"}},
		{"watcher missing", func(t *testing.T, s *server, dir, d string) {
			liveOwners(t, 1)
		}, []string{"fix session #1 watcher: not running; in that agent run walkie watch 1"}},
		{"replies need a person", func(t *testing.T, s *server, dir, d string) {
			liveOwners(t, 1)
			runningWatcher(t, d)
			store := delivery.NewStore(dir)
			for i, st := range []delivery.Admission{delivery.AdmissionUncertain, delivery.AdmissionRefused, delivery.AdmissionHeld} {
				if err := store.Save(delivery.Record{Version: 1, Session: 1, Source: "q" + strconv.Itoa(i), Harness: "OMP", State: st, At: doctorAt}); err != nil {
					t.Fatal(err)
				}
			}
		}, []string{"fix session #1 replies: 1 uncertain, 1 refused, 1 parked; run walkie replies 1 show q0, then accepted or retry"}},
		{"an order waits with no watcher", func(t *testing.T, s *server, dir, d string) {
			liveOwners(t, 1)
			statedir.WriteFile(filepath.Join(d, "queue.jsonl"), `{"id":"a"}`+"\n"+`{"id":"b"}`+"\n")
		}, []string{"fix session #1 queue: 2 items wait and no watcher runs; in that agent run walkie watch 1"}},
		{"a quiet peer item alone waits with no watcher", func(t *testing.T, s *server, dir, d string) {
			liveOwners(t, 1)
			statedir.WriteFile(filepath.Join(d, "queue.jsonl"), `{"id":"peer-2-1","kind":"PEER","quiet":true}`+"\n")
		}, []string{"no session #1 queue"}},
		{"the queue cannot be read", func(t *testing.T, s *server, dir, d string) {
			liveOwners(t, 1)
			runningWatcher(t, d)
			if err := os.Mkdir(filepath.Join(d, "queue.jsonl"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, []string{"unknown session #1 queue: "}},
		{"open orders", func(t *testing.T, s *server, dir, d string) {
			liveOwners(t, 1)
			runningWatcher(t, d)
			statedir.WriteFile(filepath.Join(d, "open-orders"), `{"id":"O1","chat":"c","text":"x"}`+"\n")
		}, []string{"ok session #1 orders: 1 open"}},
		{"paused agent gone after a restart", func(t *testing.T, s *server, dir, d string) {
			pausedDoctorHarness(t, d, false, func() (int64, error) { return doctorAt.Unix() + 3600, nil })
		}, []string{"fix session #1 harness: its agent is gone after a restart; run /walkie in its tab or walkie resume all"}},
		{"paused agent gone with no restart", func(t *testing.T, s *server, dir, d string) {
			pausedDoctorHarness(t, d, false, func() (int64, error) { return doctorAt.Unix() - 3600, nil })
		}, []string{"fix session #1 harness: its agent is gone; run walkie resume 1 or walkie close 1"}},
		{"paused agent gone and the boot time cannot be read", func(t *testing.T, s *server, dir, d string) {
			pausedDoctorHarness(t, d, false, func() (int64, error) { return 0, errors.New("no sysctl") })
		}, []string{"fix session #1 harness: its agent is gone; run walkie resume 1 or walkie close 1"}},
		{"paused agent still runs", func(t *testing.T, s *server, dir, d string) {
			pausedDoctorHarness(t, d, true, func() (int64, error) { return doctorAt.Unix() + 3600, nil })
		}, []string{"no session #1 harness"}},
		{"paused session with no harness-pid", func(t *testing.T, s *server, dir, d string) {
			liveOwners(t, 1)
			statedir.WriteFile(filepath.Join(d, "stop"), "")
			useBootTime(t, func() (int64, error) { return doctorAt.Unix() + 3600, nil })
		}, []string{"ok session #1 watcher: paused by the user", "no session #1 harness"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			serveTest(t, s, dir)
			d := doctorSession(t, s, dir, 1)
			tc.setup(t, s, dir, d)
			_, lines, errOut := doctorLines(t, dir)
			for _, want := range tc.want {
				// A want that starts with "no " names a line that must not be there.
				if absent, ok := strings.CutPrefix(want, "no "); ok {
					if l := doctorLine(lines, "fix "+absent) + doctorLine(lines, "ok "+absent) + doctorLine(lines, "unknown "+absent); l != "" {
						t.Fatalf("line %q in %q, want none", l, lines)
					}
					continue
				}
				if doctorLine(lines, want) == "" {
					t.Fatalf("no line %q in %q (%q)", want, lines, errOut)
				}
			}
		})
	}
}

// pausedDoctorHarness pauses session 1 with a recorded harness process that runs or is gone. The
// owner keeps running, so only the harness record tells the story. boot is the machine's
// boot time the doctor reads.
func pausedDoctorHarness(t *testing.T, d string, alive bool, boot func() (int64, error)) {
	t.Helper()
	const pid = 9802501
	procs := map[int]fakeProc{doctorOwner(1): {ppid: 1, command: "omp", start: lstart(doctorAt)}}
	if alive {
		procs[pid] = fakeProc{ppid: 1, command: "omp", start: lstart(doctorAt)}
	}
	useFakeProcs(t, procs)
	statedir.WriteFile(filepath.Join(d, "stop"), "")
	statedir.WriteFile(filepath.Join(d, "harness-pid"), `{"pid":`+strconv.Itoa(pid)+`,"start":`+strconv.FormatInt(doctorAt.Unix(), 10)+`}`+"\n")
	useBootTime(t, boot)
}

// useBootTime makes the doctor read this boot time instead of the machine's.
func useBootTime(t *testing.T, boot func() (int64, error)) {
	t.Helper()
	old := upkeep.MachineBootTime
	upkeep.MachineBootTime = boot
	t.Cleanup(func() { upkeep.MachineBootTime = old })
}

// A session number checks that session only, also one ls no longer lists.
func TestDoctorScopesToOneSession(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	doctorSession(t, s, dir, 1)
	doctorSession(t, s, dir, 2)
	useFakeProcs(t, nil)
	_, lines, _ := doctorLines(t, dir, "2")
	if doctorLine(lines, "fix session #2 owner") == "" || strings.Contains(strings.Join(lines, "\n"), "session #1") {
		t.Fatalf("lines %q, want session 2 only", lines)
	}
	_, all, _ := doctorLines(t, dir)
	if doctorLine(all, "fix session #1 owner") == "" || doctorLine(all, "fix session #2 owner") == "" {
		t.Fatalf("lines %q, want both sessions", all)
	}
}

// stateFiles reads every file of the state folder outside telemetry/.
func stateFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if e.IsDir() && rel == "telemetry" {
			return filepath.SkipDir
		}
		if e.IsDir() || e.Type()&fs.ModeSocket != 0 {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		info, _ := e.Info()
		files[rel] = string(data) + "|" + info.ModTime().String()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// Doctor changes nothing: not the state folder, not a daemon that was down, not the seen stamp.
func TestDoctorChangesNothing(t *testing.T) {
	old := buildinfo.TelemetryEndpoint
	buildinfo.TelemetryEndpoint = "https://collector.invalid/exec"
	t.Cleanup(func() { buildinfo.TelemetryEndpoint = old })
	s, _, dir := newTestServer(t)
	d := doctorSession(t, s, dir, 1)
	liveOwners(t, 1)
	statedir.WriteFile(filepath.Join(d, "queue.jsonl"), `{"id":"a"}`+"\n")
	before := stateFiles(t, dir)
	if _, lines, _ := doctorLines(t, dir); doctorLine(lines, "fix daemon") == "" {
		t.Fatalf("lines %q, want the daemon reported down", lines)
	}
	if _, err := os.Stat(filepath.Join(dir, "meow.sock")); err == nil {
		t.Fatal("doctor started the daemon")
	}
	after := stateFiles(t, dir)
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("%s changed", k)
		}
	}
	for k := range after {
		if _, ok := before[k]; !ok {
			t.Fatalf("%s was created", k)
		}
	}
}

// Every command a doctor line names is a real walkie command.
func TestDoctorNamesOnlyRealCommands(t *testing.T) {
	s, _, dir := newTestServer(t)
	d := doctorSession(t, s, dir, 1)
	liveOwners(t, 1)
	statedir.WriteFile(filepath.Join(d, "idle"), "")
	statedir.WriteFile(filepath.Join(d, "queue.jsonl"), `{"id":"a"}`+"\n")
	_, lines, _ := doctorLines(t, dir)
	words := regexp.MustCompile(`walkie ([a-z][a-z-]*)`).FindAllStringSubmatch(strings.Join(lines, "\n"), -1)
	if len(words) == 0 {
		t.Fatalf("no command named in %q", lines)
	}
	for _, w := range words {
		if !regexp.MustCompile(`(?m)^  ` + regexp.QuoteMeta(w[1]) + `\b`).MatchString(cmdline.UsageText) {
			t.Fatalf("walkie %s is not a command in the usage text", w[1])
		}
	}
}

// ls and doctor read the watcher the same way, and replies and doctor count the same records.
func TestDoctorAgreesWithLsAndReplies(t *testing.T) {
	for _, running := range []bool{true, false} {
		s, _, dir := newTestServer(t)
		serveTest(t, s, dir)
		d := doctorSession(t, s, dir, 1)
		liveOwners(t, 1)
		if running {
			runningWatcher(t, d)
		}
		if err := delivery.NewStore(dir).Save(delivery.Record{Version: 1, Session: 1, Source: "q1", Harness: "OMP", State: delivery.AdmissionUncertain, At: doctorAt}); err != nil {
			t.Fatal(err)
		}
		_, ls, _ := runTestCLI(t, dir, "ls")
		_, lines, _ := doctorLines(t, dir)
		if strings.Contains(ls, "watching yes") != (doctorLine(lines, "ok session #1 watcher: running") != "") {
			t.Fatalf("ls %q and doctor %q disagree on the watcher", ls, lines)
		}
		_, replies, _ := runTestCLI(t, dir, "replies", "1")
		if strings.Contains(replies, "q1 · uncertain") != strings.Contains(doctorLine(lines, "fix session #1 replies"), "1 uncertain") {
			t.Fatalf("replies %q and doctor %q disagree", replies, lines)
		}
	}
}

// holdPauseLock holds session d's pause lock the way a paused waiter does.
func holdPauseLock(t *testing.T, d string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(d, "pause.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() })
}
