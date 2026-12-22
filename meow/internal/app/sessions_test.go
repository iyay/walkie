package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/installer"
	"walkie/internal/launcher"
	"walkie/internal/lifecycle"
	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/watching"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// startSession runs the start command and returns the session number it printed.
func startSession(t *testing.T, dir, label string) string {
	t.Helper()
	code, out, errOut := runTestCLI(t, dir, "start", label)
	if code != 0 {
		t.Fatalf("start %q: exit %d (out %q err %q)", label, code, out, errOut)
	}
	return strings.TrimSpace(out)
}

func readSessionFile(t *testing.T, dir string, n int, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "sessions", strconv.Itoa(n), name))
	if err != nil {
		return ""
	}
	return string(data)
}

func TestSessionCommandsStartListStop(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "shop-api")
	t.Setenv("WALKIE_HARNESS", "Claude Code")

	n := startSession(t, dir, "qa · debt")
	if n != "1" {
		t.Fatalf("first start printed %q, want 1", n)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "label")); got != "shop-api" {
		t.Fatalf("label is %q, want the project name", got)
	}
	if got := readSessionFile(t, dir, 1, "group"); strings.TrimSpace(got) != "120363000000000001@g.us" {
		t.Fatalf("group is %q, want the group the daemon made", got)
	}
	if len(wa.madeNames) != 1 || wa.madeNames[0] != "#1 "+strings.TrimSpace(readSessionFile(t, dir, 1, "name")) {
		t.Fatalf("group names %q, want the word and number of session 1", wa.madeNames)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "status-mark")); got != "💤" {
		t.Fatalf("first pin is %q, want the idle mark", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1", "sent-ids")); err != nil {
		t.Fatalf("a session starts with an empty sent-ids: %v", err)
	}

	// The list shows the live session, its label and its watcher state.
	code, out, errOut := runTestCLI(t, dir, "ls")
	if code != 0 {
		t.Fatalf("ls: exit %d (%q)", code, errOut)
	}
	// A named session shows its word in its own column; the start gave session 1 its word.
	want := regexp.MustCompile(`^@1 · shop-api · name ` + regexp.QuoteMeta(strings.TrimSpace(readSessionFile(t, dir, 1, "name"))) + ` · harness Claude Code · last seen \d\d:\d\d · watching no$`)
	if !want.MatchString(strings.TrimSpace(out)) {
		t.Fatalf("ls printed %q", out)
	}

	code, out, _ = runTestCLI(t, dir, "stop", "1")
	if code != 0 {
		t.Fatalf("stop: exit %d (%q)", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1", "stop")); err != nil {
		t.Fatalf("stop should leave the stop flag: %v", err)
	}
	if !strings.Contains(out, "no watcher running") {
		t.Fatalf("stop with no watcher printed %q", out)
	}
	// A stopped session is paused, not gone: it stays listed, and a new start takes the next
	// number instead of taking its number back.
	if _, out, _ := runTestCLI(t, dir, "ls"); !strings.Contains(out, "· paused ·") {
		t.Fatalf("ls after stop printed %q, want the paused session", out)
	}
	if n := startSession(t, dir, "new work"); n != "2" {
		t.Fatalf("a paused number must stay reserved, start printed %q", n)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "label")); got != "shop-api" {
		t.Fatalf("the paused session's label became %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1", "stop")); err != nil {
		t.Fatalf("a new start dropped the pause: %v", err)
	}
}

func TestSessionCommandsRefuseBadNumbers(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	for _, bad := range []string{"0", "100", "07", "1a", ""} {
		for _, cmd := range []string{"stop", "prune"} {
			if code, out, _ := runTestCLI(t, dir, cmd, bad); code != 2 {
				t.Fatalf("%s %q: exit %d, want 2 (out %q)", cmd, bad, code, out)
			}
		}
	}
}

func TestSessionCommandsStartWithoutADaemon(t *testing.T) {
	dir := t.TempDir()
	old := platform.SpawnDaemon
	platform.SpawnDaemon = func(string) error { return daemonapi.ErrNoDaemon }
	t.Cleanup(func() { platform.SpawnDaemon = old })

	code, out, errOut := runTestCLI(t, dir, "start", "work")
	if code != 1 {
		t.Fatalf("start without a daemon: exit %d, want 1 (out %q)", code, out)
	}
	if strings.TrimSpace(out) != "" {
		t.Fatalf("a failed start must print no number, got %q", out)
	}
	if !strings.Contains(errOut, "no session group") {
		t.Fatalf("a failed start should say why, got %q", errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); !os.IsNotExist(err) {
		t.Fatalf("a failed start must free its folder: %v", err)
	}
}

func TestSessionCommandsReuseADeadNumber(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	startSession(t, dir, "old")
	group := strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
	made := len(wa.madeNames)
	// Seven hours of silence alone does not make a session dead. This one also has an owner
	// record that names a process that is gone. Its group must be parked for later, not lost.
	old := time.Now().Add(-7 * time.Hour).Unix()
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "seen"), []byte(strconv.FormatInt(old, 10)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "sent-ids"), []byte("OLDID\n"), 0600); err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(dir, "sessions", "1")
	for name, body := range map[string]string{
		"harness":    "OMP\n",
		"harness-id": "own-id\n",
		"owner":      `{"pid":9800801,"start":1000}` + "\n",
	} {
		statedir.WriteFile(filepath.Join(d, name), body)
	}
	useFakeProcs(t, nil)
	if n := startSession(t, dir, "fresh"); n != "1" {
		t.Fatalf("a dead number should be reused, got %q", n)
	}
	// The dead session's group is parked, and the start that freed it takes it again at once:
	// it is never left, and no new group is made.
	if !slices.Contains(fakeCalls(wa), "archive "+group) || len(wa.left) != 0 {
		t.Fatalf("calls %v left %v, want the dead session's group parked and not left", fakeCalls(wa), wa.left)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "group")); got != group || len(wa.madeNames) != made {
		t.Fatalf("the new session talks in %q after %d creates, want the freed group %s and no create", got, len(wa.madeNames)-made, group)
	}
	if got := readSessionFile(t, dir, 1, "sent-ids"); strings.Contains(got, "OLDID") {
		t.Fatalf("the reused folder kept old sent ids %q", got)
	}
}

// A session quiet for seven hours with no stop mark is only old. A start from another harness
// frees its number only when the owner is proven gone.
func TestStartFreesAQuietSessionOnlyWhenItsOwnerIsGone(t *testing.T) {
	cases := []struct {
		name  string
		owner string // the owner record; "" keeps the record the rig wrote (a process that is gone)
		procs map[int]fakeProc
		want  string // the number the new session gets
	}{
		{
			name:  "owner alive",
			owner: `{"pid":9800802,"start":1000}`,
			procs: map[int]fakeProc{9800802: {ppid: 1, command: "omp", start: lstart(time.Unix(1000, 0))}},
			want:  "2",
		},
		{
			name:  "owner cannot be checked",
			owner: "{not json",
			want:  "2",
		},
		{
			name: "owner stopped",
			want: "1",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, wa, dir, group := pruneRig(t)
			t.Setenv("WALKIE_HARNESS", "Claude Code")
			d := filepath.Join(dir, "sessions", "1")
			if tc.owner != "" {
				statedir.WriteFile(filepath.Join(d, "owner"), tc.owner+"\n")
			}
			useFakeProcs(t, tc.procs)
			quiet := strconv.FormatInt(time.Now().Add(-7*time.Hour).Unix(), 10)
			statedir.WriteFile(filepath.Join(d, "seen"), quiet+"\n")

			if got := startSession(t, dir, "fresh"); got != tc.want {
				t.Fatalf("the new session got number %q, want %q", got, tc.want)
			}
			if tc.want == "2" {
				if len(wa.left) != 0 {
					t.Fatalf("start left the group of a session whose owner is not gone: %v", wa.left)
				}
				if got := strings.TrimSpace(readSessionFile(t, dir, 1, "group")); got != group {
					t.Fatalf("the quiet session lost its group file: %q", got)
				}
				return
			}
			// A freed session's group is parked and not left, and the start that freed it takes
			// it again at once.
			if !slices.Contains(fakeCalls(wa), "archive "+group) || len(wa.left) != 0 {
				t.Fatalf("calls %v left %v, want the dead session's group %s parked and not left", fakeCalls(wa), wa.left, group)
			}
			if got := strings.TrimSpace(readSessionFile(t, dir, 1, "group")); got != group {
				t.Fatalf("the new session talks in %q, want the freed group %s", got, group)
			}
		})
	}
}

// A number that start would not give away must show in the list. Only a session whose owner
// is proven gone is hidden. A quiet one whose owner runs, or cannot be checked, is shown as stale.
func TestListShowsEverySessionThatHoldsANumber(t *testing.T) {
	aliveOwner := `{"pid":9800802,"start":1000}`
	cases := []struct {
		name  string
		owner string // the owner record; "" keeps the record the rig wrote (a process that is gone)
		procs map[int]fakeProc
		quiet bool // seen seven hours ago
		stop  bool
		hold  bool // a paused waiter holds the pause lock
		want  []string
		deny  []string
	}{
		// The rig's session has no name file, like one made before names, so no name column shows.
		{name: "live", want: []string{"@1 · work", "watching no"}, deny: []string{"stale", "paused", "· name "}},
		{name: "paused", stop: true, quiet: true, want: []string{"@1 · work", "· paused ·"}, deny: []string{"stale"}},
		{name: "pause held", hold: true, quiet: true, want: []string{"@1 · work", "· paused · waiting resume"}, deny: []string{"stale"}},
		{
			name:  "stale with a live owner",
			owner: aliveOwner,
			procs: map[int]fakeProc{9800802: {ppid: 1, command: "omp", start: lstart(time.Unix(1000, 0))}},
			quiet: true,
			want:  []string{"@1 · work", "· stale ·"},
		},
		{name: "stale with an owner that cannot be checked", owner: "{not json", quiet: true, want: []string{"@1 · work", "· stale ·"}},
		{name: "dead", quiet: true, deny: []string{"@1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, dir, _ := pruneRig(t)
			d := filepath.Join(dir, "sessions", "1")
			if tc.owner != "" {
				statedir.WriteFile(filepath.Join(d, "owner"), tc.owner+"\n")
			}
			useFakeProcs(t, tc.procs)
			if tc.quiet {
				statedir.WriteFile(filepath.Join(d, "seen"), strconv.FormatInt(time.Now().Add(-7*time.Hour).Unix(), 10)+"\n")
			}
			if tc.stop {
				statedir.WriteFile(filepath.Join(d, "stop"), "")
			}
			if tc.hold {
				lock, err := os.OpenFile(filepath.Join(d, "pause.lock"), os.O_CREATE|os.O_RDWR, 0600)
				if err != nil {
					t.Fatal(err)
				}
				if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); lock.Close() })
			}
			code, out, errOut := runTestCLI(t, dir, "ls")
			if code != 0 {
				t.Fatalf("ls: exit %d (%q)", code, errOut)
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Fatalf("ls printed %q, want it to hold %q", out, w)
				}
			}
			for _, w := range tc.deny {
				if strings.Contains(out, w) {
					t.Fatalf("ls printed %q, want it free of %q", out, w)
				}
			}
		})
	}
}

func TestSessionCommandsStopSparesAnUnrelatedProcess(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	startSession(t, dir, "work")
	// A pid file that now names this test process: its command line is no watcher.
	pid := strconv.Itoa(os.Getpid())
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "watch.pid"), []byte(pid), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runTestCLI(t, dir, "stop", "1")
	if code != 0 {
		t.Fatalf("stop: exit %d (%q)", code, out)
	}
	if !strings.Contains(out, "no watcher running") {
		t.Fatalf("stop should not claim it stopped an unrelated process, got %q", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1", "watch.pid")); !os.IsNotExist(err) {
		t.Fatalf("stop should remove the stale pid file: %v", err)
	}
}

// TestSessionPauseReservation keeps a stopped session reserved: its number, group and
// delivery state stay, the list still shows it, and no start may take it back.
func TestSessionPauseReservation(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "shop-api")
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	if n := startSession(t, dir, "kept"); n != "1" {
		t.Fatalf("start printed %q", n)
	}
	// State a pause must keep, so a resume can carry on where the session stopped.
	d := filepath.Join(dir, "sessions", "1")
	if err := os.WriteFile(filepath.Join(d, "sent-ids"), []byte("SENT1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "queue.jsonl"), []byte("{\"id\":\"Q1\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store := delivery.NewStore(dir)
	if err := store.Save(delivery.Record{Session: 1, Source: "Q1", State: delivery.AdmissionUncertain, At: time.Now()}); err != nil {
		t.Fatal(err)
	}

	code, out, _ := runTestCLI(t, dir, "stop", "1")
	if code != 0 {
		t.Fatalf("stop: exit %d (%q)", code, out)
	}
	// A pause never touches the group.
	if len(wa.left) != 0 || len(wa.deleted) != 0 {
		t.Fatalf("stop left or deleted: %v %v", wa.left, wa.deleted)
	}
	// A second stop is safe.
	if code, out, _ := runTestCLI(t, dir, "stop", "1"); code != 0 || !strings.Contains(out, "no watcher running") {
		t.Fatalf("second stop: exit %d (%q)", code, out)
	}
	// The list still shows it, paused and not watched.
	code, out, _ = runTestCLI(t, dir, "ls")
	if code != 0 {
		t.Fatalf("ls: exit %d", code)
	}
	want := regexp.MustCompile(`^@1 · shop-api · name [a-z]+ · harness Claude Code · last seen \d\d:\d\d · paused · watching no`)
	if !want.MatchString(strings.TrimSpace(out)) {
		t.Fatalf("ls printed %q", out)
	}

	// A later start takes the next number, and the paused session keeps everything.
	if got := startSession(t, dir, "new work"); got != "2" {
		t.Fatalf("start took %q, want 2", got)
	}
	if len(wa.left) != 0 {
		t.Fatalf("start left a paused group: %v", wa.left)
	}
	for name, want := range map[string]string{
		"label":   "shop-api",
		"group":   firstGroup,
		"harness": "Claude Code",
	} {
		if got := strings.TrimSpace(readSessionFile(t, dir, 1, name)); got != want {
			t.Fatalf("the pause changed %s to %q", name, got)
		}
	}
	if got := readSessionFile(t, dir, 1, "sent-ids"); got != "SENT1\n" {
		t.Fatalf("sent-ids became %q", got)
	}
	if got := readSessionFile(t, dir, 1, "queue.jsonl"); got != "{\"id\":\"Q1\"}\n" {
		t.Fatalf("queued state became %q", got)
	}
	if rec, err := store.Load(1, "Q1"); err != nil || rec.State != delivery.AdmissionUncertain {
		t.Fatalf("delivery state: %+v %v", rec, err)
	}

	// Seven quiet hours do not free it either.
	old := time.Now().Add(-7 * time.Hour).Unix()
	if err := os.WriteFile(filepath.Join(d, "seen"), []byte(strconv.FormatInt(old, 10)), 0600); err != nil {
		t.Fatal(err)
	}
	if got := startSession(t, dir, "third"); got != "3" {
		t.Fatalf("start took %q after quiet hours, want 3", got)
	}
}

// TestPruneAllFreesTheNumber keeps prune from stranding a number: a removed session has no group
// to resume, so nothing reserves it any more.
func TestPruneAllFreesTheNumber(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	startSession(t, dir, "one")
	startSession(t, dir, "two")
	if code, out, errOut := runTestCLI(t, dir, "prune", "all", "--yes"); code != 0 {
		t.Fatalf("prune all --yes: exit %d (%q %q)", code, out, errOut)
	}
	if len(wa.left) != 2 {
		t.Fatalf("left %v, want both groups", wa.left)
	}
	// A removed session holds no number, so nothing is listed after prune all --yes.
	if _, out, _ := runTestCLI(t, dir, "ls"); strings.TrimSpace(out) != "" {
		t.Fatalf("ls still lists a pruned session: %q", out)
	}
	if n := startSession(t, dir, "fresh"); n != "1" {
		t.Fatalf("start after prune all printed %q, want 1", n)
	}
}

// TestSessionPauseReservationExhaustion keeps a full folder of paused sessions from losing a
// group to a start that cannot get a number.
func TestSessionPauseReservationExhaustion(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	for n := 1; n <= statedir.MaxSession; n++ {
		d := filepath.Join(dir, "sessions", strconv.Itoa(n))
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
		// A paused session keeps its number only while it still has the group a resume wakes.
		if err := os.WriteFile(filepath.Join(d, "group"), []byte("120363000000000088@g.us\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "stop"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "label"), []byte("reserved\n"), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTestCLI(t, dir, "start", "wanted")
	if code != 1 || strings.TrimSpace(out) != "" || !strings.Contains(errOut, "no free session number") {
		t.Fatalf("start on a full folder: exit %d (out %q err %q)", code, out, errOut)
	}
	if len(wa.left) != 0 || len(wa.deleted) != 0 {
		t.Fatalf("a failed start took a group: %v %v", wa.left, wa.deleted)
	}
	if got := readSessionFile(t, dir, 1, "label"); got != "reserved\n" {
		t.Fatalf("a failed start touched a reserved session: %q", got)
	}
}

// TestSessionPathRecorded keeps the PATH of whoever last started or resumed a session. The
// daemon wakes a session with that PATH, since its own may not find the harness program.
func TestSessionPathRecorded(t *testing.T) {
	startPath := os.Getenv("PATH") + ":/walkie-start-marker"
	t.Setenv("PATH", startPath)
	dir := codexTestSession(t)
	if got := readSessionFile(t, dir, 1, "path"); got != startPath+"\n" {
		t.Fatalf("start wrote path %q, want %q", got, startPath)
	}
	old := watching.DetachCmd
	// The stub names true by its full path: the last resume below runs with an empty PATH.
	trueBin, err := exec.LookPath("true")
	if err != nil {
		t.Fatal(err)
	}
	watching.DetachCmd = func(string, int) *exec.Cmd { return exec.Command(trueBin) }
	t.Cleanup(func() { watching.DetachCmd = old })
	d := filepath.Join(dir, "sessions", "1")
	pause := func() {
		if err := os.WriteFile(filepath.Join(d, "stop"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}

	// A refused resume leaves the older PATH as it was.
	pause()
	group := readSessionFile(t, dir, 1, "group")
	os.WriteFile(filepath.Join(d, "group"), nil, 0600)
	t.Setenv("PATH", startPath+":/walkie-refused-marker")
	if code, _, errOut := runTestCLI(t, dir, "resume", "1"); code != 1 {
		t.Fatalf("resume of a session with no group: exit %d (%q), want 1", code, errOut)
	}
	if got := readSessionFile(t, dir, 1, "path"); got != startPath+"\n" {
		t.Fatalf("a refused resume changed path to %q", got)
	}
	os.WriteFile(filepath.Join(d, "group"), []byte(group), 0600)

	// A resume that keeps the session writes the caller's PATH.
	resumePath := startPath + ":/walkie-resume-marker"
	t.Setenv("PATH", resumePath)
	if code, out, errOut := runTestCLI(t, dir, "resume", "1"); code != 0 {
		t.Fatalf("resume: exit %d (%q %q)", code, out, errOut)
	}
	if got := readSessionFile(t, dir, 1, "path"); got != resumePath+"\n" {
		t.Fatalf("resume wrote path %q, want %q", got, resumePath)
	}

	// An empty PATH is written as empty, not skipped, so an old one never stays behind.
	pause()
	t.Setenv("PATH", "")
	if code, out, errOut := runTestCLI(t, dir, "resume", "1"); code != 0 {
		t.Fatalf("resume with an empty PATH: exit %d (%q %q)", code, out, errOut)
	}
	if got, err := os.ReadFile(filepath.Join(d, "path")); err != nil || string(got) != "\n" {
		t.Fatalf("an empty PATH left path %q (%v)", got, err)
	}
}

// TestSessionResume wakes a paused session in its own group, and refuses everything that
// could take a number, a group or a watcher it does not own.
func TestSessionResume(t *testing.T) {
	// A resume must never start a real watcher, so each scenario sets its own stand-in.
	detach := func(t *testing.T, stand func(string, int) *exec.Cmd) {
		t.Helper()
		old := watching.DetachCmd
		watching.DetachCmd = stand
		t.Cleanup(func() { watching.DetachCmd = old })
	}
	harmless := func(string, int) *exec.Cmd { return exec.Command("true") }
	pause := func(t *testing.T, dir string) string {
		t.Helper()
		stop := filepath.Join(dir, "sessions", "1", "stop")
		if err := os.WriteFile(stop, nil, 0600); err != nil {
			t.Fatal(err)
		}
		return stop
	}

	t.Run("a paused session resumes and keeps its group, cursor and sent ids", func(t *testing.T) {
		dir := codexTestSession(t)
		group := readSessionFile(t, dir, 1, "group")
		cursor := readSessionFile(t, dir, 1, "inbox-cursor")
		ids := readSessionFile(t, dir, 1, "sent-ids")
		stop := pause(t, dir)
		started := []int{}
		detach(t, func(_ string, n int) *exec.Cmd {
			started = append(started, n)
			return exec.Command("true")
		})

		code, out, errOut := runTestCLI(t, dir, "resume", "1", "--detach")
		if code != 0 || !strings.Contains(out, "started") {
			t.Fatalf("resume: exit %d (out %q err %q)", code, out, errOut)
		}
		if len(started) != 1 || started[0] != 1 {
			t.Fatalf("the watcher started for %v", started)
		}
		if _, err := os.Stat(stop); !os.IsNotExist(err) {
			t.Fatalf("resume must clear the pause: %v", err)
		}
		// The session keeps its group, binding and cursor: a resume never replaces them.
		if got := readSessionFile(t, dir, 1, "group"); got != group {
			t.Fatalf("group became %q", got)
		}
		if got := readSessionFile(t, dir, 1, "inbox-cursor"); got != cursor {
			t.Fatalf("cursor became %q", got)
		}
		if got := readSessionFile(t, dir, 1, "sent-ids"); got != ids {
			t.Fatalf("sent ids became %q", got)
		}
	})

	t.Run("a missing session and bad arguments are refused", func(t *testing.T) {
		dir := codexTestSession(t)
		detach(t, harmless)
		// A session that does not exist is refused, and nothing is created for it.
		code, _, errOut := runTestCLI(t, dir, "resume", "2", "--detach")
		if code != 1 || !strings.Contains(errOut, "walkie start") {
			t.Fatalf("resume of a missing session: exit %d (%q)", code, errOut)
		}
		// Bad numbers and flags are refused.
		for _, args := range [][]string{
			{"resume", "0", "--detach"},
			{"resume", "100"},
			{"resume", "1", "--once"},
			{"resume", "1", "--detach-child"},
			{"resume", "1", "extra"},
			{"resume", "--once"},
			{"resume", "--detach", "1"},
		} {
			if code, out, _ := runTestCLI(t, dir, args...); code != 2 {
				t.Fatalf("%v: exit %d, want 2 (out %q)", args, code, out)
			}
		}
	})

	t.Run("a session that lost its group points at close", func(t *testing.T) {
		// Close frees its number; start never would.
		dir := codexTestSession(t)
		detach(t, harmless)
		if err := os.Remove(filepath.Join(dir, "sessions", "1", "group")); err != nil {
			t.Fatal(err)
		}
		if code, _, errOut := runTestCLI(t, dir, "resume", "1", "--detach"); code != 1 || !strings.Contains(errOut, "walkie close 1") {
			t.Fatalf("resume without a group: exit %d (%q)", code, errOut)
		}
	})

	t.Run("a watcher that cannot start leaves the session paused", func(t *testing.T) {
		dir := codexTestSession(t)
		stop := pause(t, dir)
		detach(t, func(string, int) *exec.Cmd { return exec.Command(filepath.Join(dir, "no-such-binary")) })
		if code, _, errOut := runTestCLI(t, dir, "resume", "1", "--detach"); code == 0 {
			t.Fatalf("a watcher that cannot start must fail: %q", errOut)
		}
		if _, err := os.Stat(stop); err != nil {
			t.Fatalf("a failed resume must keep the pause: %v", err)
		}
	})

	t.Run("a pause that cannot be cleared is reported", func(t *testing.T) {
		// A watcher started now would stop at once.
		dir := codexTestSession(t)
		stop := pause(t, dir)
		detach(t, harmless)
		if os.Geteuid() == 0 {
			t.Skip("root removes anywhere")
		}
		if err := os.Chmod(filepath.Join(dir, "sessions", "1"), 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(filepath.Join(dir, "sessions", "1"), 0700) })
		if code, _, errOut := runTestCLI(t, dir, "resume", "1", "--detach"); code != 1 || !strings.Contains(errOut, "cannot clear the pause") {
			t.Fatalf("resume with an unclearable pause: exit %d (%q)", code, errOut)
		}
		if _, err := os.Stat(stop); err != nil {
			t.Fatalf("the pause must stay when it could not be cleared: %v", err)
		}
	})

	t.Run("a direct watch of a paused session with no group points at close", func(t *testing.T) {
		dir := codexTestSession(t)
		detach(t, harmless)
		if err := os.Remove(filepath.Join(dir, "sessions", "1", "group")); err != nil {
			t.Fatal(err)
		}
		pause(t, dir)
		if code, _, errOut := runTestCLI(t, dir, "watch", "1"); code != 1 || !strings.Contains(errOut, "walkie close 1") {
			t.Fatalf("watch on a paused groupless session: exit %d (%q)", code, errOut)
		}
	})

	t.Run("a direct watch of a paused session points at resume", func(t *testing.T) {
		dir := codexTestSession(t)
		detach(t, harmless)
		pause(t, dir)
		for _, args := range [][]string{{"watch", "1"}, {"watch", "1", "--detach"}} {
			code, out, errOut := runTestCLI(t, dir, args...)
			if code != 1 || !strings.Contains(errOut, "walkie resume 1") || strings.Contains(out, "started") {
				t.Fatalf("%v on a paused session: exit %d (out %q err %q)", args, code, out, errOut)
			}
		}
	})
}

// orderLog is what a close did, in order, from two goroutines: the CLI and the daemon.
type orderLog struct {
	mu     sync.Mutex
	events []string
}

func (l *orderLog) add(event string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
}

func (l *orderLog) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.events...)
}

// recordingWA writes the daemon calls it gets into an order log.
type recordingWA struct {
	*fakeWA
	log *orderLog
}

func (w recordingWA) Leave(ctx context.Context, jid string) error {
	w.log.add("leave")
	return w.fakeWA.Leave(ctx, jid)
}

func (w recordingWA) Archive(ctx context.Context, jid string) error {
	w.log.add("archive")
	return w.fakeWA.Archive(ctx, jid)
}

func (w recordingWA) DeleteChat(ctx context.Context, jid string) error {
	w.log.add("delete")
	return w.fakeWA.DeleteChat(ctx, jid)
}

// TestSessionCloseLifecycle ends a session for good: the watcher stops first, the group and
// its chat go, and only a full cleanup frees the number. The harness is left alone.
func TestSessionCloseLifecycle(t *testing.T) {
	t.Run("close frees the number", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		serveTest(t, s, dir)
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		startSession(t, dir, "done")

		code, out, errOut := runTestCLI(t, dir, "close", "1")
		if code != 0 {
			t.Fatalf("close: exit %d (%q %q)", code, out, errOut)
		}
		if len(parkedIDs(t, dir)) != 1 || len(wa.left) != 0 || len(wa.deleted) != 0 {
			t.Fatalf("parked %v left %v deleted %v", parkedIDs(t, dir), wa.left, wa.deleted)
		}
		if !strings.Contains(out, "parked its group") {
			t.Fatalf("close printed %q", out)
		}
		if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); !os.IsNotExist(err) {
			t.Fatalf("close must forget the session: %v", err)
		}
		if n := startSession(t, dir, "next"); n != "1" {
			t.Fatalf("start after close printed %q, want the freed 1", n)
		}
	})

	t.Run("stops the watcher before cleanup", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		log := &orderLog{}
		s.wa = recordingWA{fakeWA: wa, log: log}
		serveTest(t, s, dir)
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		startSession(t, dir, "busy")
		if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "watch.pid"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
			t.Fatal(err)
		}
		old := platform.PIDKillerFor
		platform.PIDKillerFor = func() platform.PIDKiller {
			return platform.PIDKiller{
				Command: func(int) string { return "walkie watch 1" },
				Kill:    func(int) error { log.add("stop"); return nil },
			}
		}
		t.Cleanup(func() { platform.PIDKillerFor = old })
		if code, out, errOut := runTestCLI(t, dir, "close", "1"); code != 0 {
			t.Fatalf("close: exit %d (%q %q)", code, out, errOut)
		}
		if got := strings.Join(log.list(), ","); got != "stop,archive" {
			t.Fatalf("close did %q, want the watcher stopped before the cleanup", got)
		}
	})

	t.Run("a failed cleanup keeps the session", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		serveTest(t, s, dir)
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		startSession(t, dir, "stuck")
		breakParkedList(t, dir)
		wa.leaveErr = true
		code, out, errOut := runTestCLI(t, dir, "close", "1")
		if code != 1 || !strings.Contains(out, "NOT CLOSED") {
			t.Fatalf("close with a failed leave: exit %d (out %q err %q)", code, out, errOut)
		}
		if got := strings.TrimSpace(readSessionFile(t, dir, 1, "group")); got == "" {
			t.Fatal("a failed close must keep the group for a retry")
		}
		if _, err := os.Stat(filepath.Join(dir, "sessions", "1", "stop")); err != nil {
			t.Fatalf("a failed close must leave the session paused for a retry: %v", err)
		}
		// The retry finishes it.
		wa.leaveErr = false
		if code, out, errOut := runTestCLI(t, dir, "close", "1"); code != 0 {
			t.Fatalf("retry: exit %d (%q %q)", code, out, errOut)
		}
		if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); !os.IsNotExist(err) {
			t.Fatalf("the retried close must forget the session: %v", err)
		}
	})

	t.Run("a folder it cannot forget is reported and retried", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		serveTest(t, s, dir)
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		startSession(t, dir, "stuck")
		// The folder cannot be unlinked from the sessions folder, so the close cannot finish.
		if os.Geteuid() == 0 {
			t.Skip("root removes anywhere")
		}
		if err := os.Chmod(filepath.Join(dir, "sessions"), 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(filepath.Join(dir, "sessions"), 0700) })
		code, out, _ := runTestCLI(t, dir, "close", "1")
		if code != 1 || !strings.Contains(out, "cannot forget the session") {
			t.Fatalf("close with an unremovable folder: exit %d (%q)", code, out)
		}
		if len(parkedIDs(t, dir)) != 1 || len(wa.left) != 0 {
			t.Fatalf("parked %v left %v, want the group parked once", parkedIDs(t, dir), wa.left)
		}
		// The next close does not ask the daemon to leave a group twice: the group is gone.
		if err := os.Chmod(filepath.Join(dir, "sessions"), 0700); err != nil {
			t.Fatal(err)
		}
		if code, out, errOut := runTestCLI(t, dir, "close", "1"); code != 0 {
			t.Fatalf("retry: exit %d (%q %q)", code, out, errOut)
		}
		if n := strings.Count(strings.Join(wa.calls, "\n"), "archive "); n != 1 || len(wa.left) != 0 {
			t.Fatalf("the retry parked the group again: %v", wa.calls)
		}
		if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); !os.IsNotExist(err) {
			t.Fatalf("the retried close must forget the session: %v", err)
		}
	})

	t.Run("refuses what it cannot close", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		serveTest(t, s, dir)
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		startSession(t, dir, "keep")
		if code, _, errOut := runTestCLI(t, dir, "close", "2"); code != 1 || !strings.Contains(errOut, "does not exist") {
			t.Fatalf("close of a missing session: exit %d (%q)", code, errOut)
		}
		for _, args := range [][]string{{"close"}, {"close", "0"}, {"close", "100"}, {"close", "1", "extra"}} {
			if code, _, _ := runTestCLI(t, dir, args...); code != 2 {
				t.Fatalf("%v: exit %d, want 2", args, code)
			}
		}
		if len(wa.left) != 0 {
			t.Fatalf("a refused close left %v", wa.left)
		}
		if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); err != nil {
			t.Fatalf("a refused close must keep the session: %v", err)
		}
	})
}

func TestSessionCommandsDropOldWakeMarkers(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	old := filepath.Join(dir, "codex-wake-1.queued-abc")
	if err := os.WriteFile(old, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	startSession(t, dir, "work")
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("a new session must not inherit an old wake marker: %v", err)
	}
	// Prune drops this session's markers on the way out.
	keep := filepath.Join(dir, "codex-wake-2.queued-xyz")
	if err := os.WriteFile(keep, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	again := filepath.Join(dir, "codex-wake-1.queued-def")
	if err := os.WriteFile(again, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runTestCLI(t, dir, "prune", "all", "--yes"); code != 0 {
		t.Fatalf("prune all --yes: exit %d (%q %q)", code, out, errOut)
	}
	if _, err := os.Stat(again); !os.IsNotExist(err) {
		t.Fatalf("prune should drop its session's markers: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("prune must keep another session's markers: %v", err)
	}
}

func TestSessionResumeFindsThisShellsSession(t *testing.T) {
	// A bare resume wakes the session this shell started, and a Codex session comes back
	// detached, the only way Codex can be woken.
	dir := codexTestSession(t)
	stop := filepath.Join(dir, "sessions", "1", "stop")
	os.WriteFile(stop, nil, 0600)
	started := []int{}
	old := watching.DetachCmd
	watching.DetachCmd = func(_ string, n int) *exec.Cmd { started = append(started, n); return exec.Command("true") }
	t.Cleanup(func() { watching.DetachCmd = old })
	code, out, errOut := runTestCLI(t, dir, "resume")
	if code != 0 || len(started) != 1 || started[0] != 1 {
		t.Fatalf("bare resume: exit %d started %v (%q %q)", code, started, out, errOut)
	}

	// A number alone still picks detached for a Codex session.
	os.WriteFile(stop, nil, 0600)
	if code, _, errOut := runTestCLI(t, dir, "resume", "1"); code != 0 || len(started) != 2 {
		t.Fatalf("resume 1: exit %d started %v (%q)", code, started, errOut)
	}

	// A shell that started no session, with none it may take back, is told to name one, and
	// nothing starts. Walkie left session 1's group, so that session is no candidate.
	t.Setenv("CODEX_THREAD_ID", "thread-other")
	statedir.WriteFile(filepath.Join(dir, "left-groups"), strings.TrimSpace(readSessionFile(t, dir, 1, "group"))+"\n")
	if code, _, errOut := runTestCLI(t, dir, "resume"); code != 1 || !strings.Contains(errOut, "walkie resume <n>") || len(started) != 2 {
		t.Fatalf("no session of this shell: exit %d (%q) started %v", code, errOut, started)
	}
}

func TestSessionResumeRefusesTwoSessionsOfOneShell(t *testing.T) {
	dir := codexTestSession(t)
	// --new makes the second session: a bare start from this thread returns the one it owns.
	if code, _, _ := runTestCLI(t, dir, "start", "--new", "second"); code != 0 {
		t.Fatal("second start failed")
	}
	started := 0
	old := watching.DetachCmd
	watching.DetachCmd = func(string, int) *exec.Cmd { started++; return exec.Command("true") }
	t.Cleanup(func() { watching.DetachCmd = old })
	code, _, errOut := runTestCLI(t, dir, "resume")
	if code != 1 || !strings.Contains(errOut, "#1") || !strings.Contains(errOut, "#2") || started != 0 {
		t.Fatalf("two sessions: exit %d (%q) started %d, want a refusal naming both", code, errOut, started)
	}
}

func TestSessionResumeCodexMatchesEitherID(t *testing.T) {
	// SKILL.md starts a Codex session with $CODEX_THREAD_ID; a shell that also sets a different
	// CODEX_SESSION_ID still finds it.
	dir := codexTestSession(t)
	os.WriteFile(filepath.Join(dir, "sessions", "1", "stop"), nil, 0600)
	t.Setenv("CODEX_SESSION_ID", "session-root")
	started := 0
	old := watching.DetachCmd
	watching.DetachCmd = func(string, int) *exec.Cmd { started++; return exec.Command("true") }
	t.Cleanup(func() { watching.DetachCmd = old })
	if code, out, errOut := runTestCLI(t, dir, "resume"); code != 0 || started != 1 {
		t.Fatalf("exit %d started %d (%q %q)", code, started, out, errOut)
	}
}

func TestResumeBlockersAnOldPausedSessionStaysLive(t *testing.T) {
	// A session paused for longer than the live window is live again once resumed, so a new
	// start cannot take its number and replace its group.
	dir := codexTestSession(t)
	d := filepath.Join(dir, "sessions", "1")
	os.WriteFile(filepath.Join(d, "stop"), nil, 0600)
	old := strconv.FormatInt(time.Now().Add(-7*time.Hour).Unix(), 10)
	os.WriteFile(filepath.Join(d, "seen"), []byte(old+"\n"), 0600)
	oldCmd := watching.DetachCmd
	watching.DetachCmd = func(string, int) *exec.Cmd { return exec.Command("true") }
	t.Cleanup(func() { watching.DetachCmd = oldCmd })
	if code, out, errOut := runTestCLI(t, dir, "resume", "1"); code != 0 {
		t.Fatalf("resume: exit %d (%q %q)", code, out, errOut)
	}
	if !clienv.Live(&(&cli{Env: clienv.Env{Dir: dir}}).Env, 1) {
		t.Fatal("a resumed session is not live, so start may take its number")
	}
}

func TestResumeBlockersForegroundBecomesTheWatchCommand(t *testing.T) {
	// A foreground resume turns into `walkie watch <n>`, the command line stop and the ask
	// guard know as the session's watcher.
	_, _, dir, _ := watchTestSession(t, "x")
	os.WriteFile(filepath.Join(dir, "sessions", "1", "stop"), nil, 0600)
	var got []string
	old := lifecycle.ResumeExec
	lifecycle.ResumeExec = func(argv []string) error { got = argv; return nil }
	t.Cleanup(func() { lifecycle.ResumeExec = old })
	if code, out, errOut := runTestCLI(t, dir, "resume", "1"); code != 0 {
		t.Fatalf("resume: exit %d (%q %q)", code, out, errOut)
	}
	if len(got) != 4 || filepath.Base(got[0]) == "" || got[1] != "watch" || got[2] != "1" || got[3] != "--resumed" {
		t.Fatalf("resume ran %q, want <walkie> watch 1 --resumed", got)
	}
	if !clienv.IsWatcherCommand(strings.Join(append([]string{"walkie"}, got[1:]...), " "), 1) {
		t.Fatalf("%q is not a command line stop recognises", got)
	}
}

func TestResumeBlockersAFailedStartStaysPaused(t *testing.T) {
	// When the watcher cannot be started, the session goes back to paused, so it stays
	// reserved and resumable.
	_, _, dir, _ := watchTestSession(t, "x")
	stop := filepath.Join(dir, "sessions", "1", "stop")
	os.WriteFile(stop, nil, 0600)
	old := lifecycle.ResumeExec
	lifecycle.ResumeExec = func([]string) error { return errors.New("exec refused") }
	t.Cleanup(func() { lifecycle.ResumeExec = old })
	if code, _, errOut := runTestCLI(t, dir, "resume", "1"); code == 0 || !strings.Contains(errOut, "cannot start the watcher") {
		t.Fatalf("exit %d (%q), want a failure", code, errOut)
	}
	if _, err := os.Stat(stop); err != nil {
		t.Fatalf("the session is no longer paused: %v", err)
	}
}

// pausedSessionNoDaemon is a paused Claude Code session in a state folder with no daemon, so a
// watcher started there fails at once.
func pausedSessionNoDaemon(t *testing.T) string {
	t.Helper()
	// A unix socket path has a short length limit, so the state folder is a short temp folder.
	dir, err := os.MkdirTemp("/tmp", "wr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	d := filepath.Join(dir, "sessions", "1")
	os.MkdirAll(d, 0700)
	for name, body := range map[string]string{"harness": "Claude Code", "group": "120363000000000001@g.us", "label": "work"} {
		os.WriteFile(filepath.Join(d, name), []byte(body+"\n"), 0600)
	}
	return dir
}

func TestResumeRepauseWhenTheResumedWatchFails(t *testing.T) {
	// A watcher started by resume that fails at once puts the pause back, so the session
	// stays reserved; a plain watch that fails never pauses a session on its own.
	dir := pausedSessionNoDaemon(t)
	// The user turned the daemon off on purpose. A watcher does not wait for a daemon that
	// stays off; any other missing daemon is retried, so it would never fail here.
	os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600)
	stop := filepath.Join(dir, "sessions", "1", "stop")
	if code, _, _ := runTestCLI(t, dir, "watch", "1", "--resumed"); code != 3 {
		t.Fatalf("resumed watch with no daemon: exit %d, want 3", code)
	}
	if _, err := os.Stat(stop); err != nil {
		t.Fatalf("a failed resumed watch left the session unpaused: %v", err)
	}
	os.Remove(stop)
	runTestCLI(t, dir, "watch", "1")
	if _, err := os.Stat(stop); err == nil {
		t.Fatal("a plain watch paused the session")
	}
	// Refused because another watcher owns it: that watcher keeps it, nothing is paused.
	lock, _ := os.OpenFile(filepath.Join(dir, "sessions", "1", "watch.lock"), os.O_CREATE|os.O_RDWR, 0600)
	syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	defer lock.Close()
	if code, _, errOut := runTestCLI(t, dir, "watch", "1", "--resumed"); code != 3 || !strings.Contains(errOut, "already has a watcher") {
		t.Fatalf("refused resumed watch: exit %d (%q)", code, errOut)
	}
	if _, err := os.Stat(stop); err == nil {
		t.Fatal("a refused resumed watch paused a watched session")
	}
}

func TestResumeRefusesWhileTheLockIsHeld(t *testing.T) {
	// A stop followed at once by a resume: the old watcher still holds the lock, so resume
	// waits for it and, when it does not let go, refuses with the pause kept.
	dir := pausedSessionNoDaemon(t)
	stop := filepath.Join(dir, "sessions", "1", "stop")
	os.WriteFile(stop, nil, 0600)
	lock, _ := os.OpenFile(filepath.Join(dir, "sessions", "1", "watch.lock"), os.O_CREATE|os.O_RDWR, 0600)
	syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	oldWait, oldExec := clienv.ResumeLockWait, lifecycle.ResumeExec
	clienv.ResumeLockWait = 0
	ran := false
	lifecycle.ResumeExec = func([]string) error { ran = true; return nil }
	t.Cleanup(func() { clienv.ResumeLockWait, lifecycle.ResumeExec = oldWait, oldExec })
	if code, _, errOut := runTestCLI(t, dir, "resume", "1"); code == 0 || ran || !strings.Contains(errOut, "already has a watcher") {
		t.Fatalf("held lock: exit %d ran %v (%q)", code, ran, errOut)
	}
	if _, err := os.Stat(stop); err != nil {
		t.Fatalf("the pause was cleared: %v", err)
	}
	// Once the old watcher lets go, resume goes ahead.
	lock.Close()
	if code, _, errOut := runTestCLI(t, dir, "resume", "1"); code != 0 || !ran {
		t.Fatalf("free lock: exit %d ran %v (%q)", code, ran, errOut)
	}
}

func TestResumeRepauseOnlyWhenTheWatchNeverStarted(t *testing.T) {
	// A resumed watch that was waiting and then lost the daemon leaves the session unpaused,
	// so the usual restart of a watcher works; only a start that never got going re-pauses.
	dir := pausedSessionNoDaemon(t)
	ln, err := net.Listen("unix", filepath.Join(dir, "meow.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		bufio.NewReader(conn).ReadString('\n')
		// The daemon drops the wait and is then turned off. A watcher would retry a dropped
		// wait for ever, so the off mark is what lets it end.
		os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600)
		conn.Close()
	}()
	code, _, errOut := runTestCLI(t, dir, "watch", "1", "--resumed")
	if code != 3 {
		t.Fatalf("dropped wait: exit %d (%q), want 3", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1", "stop")); err == nil {
		t.Fatal("a watch that was already waiting paused the session")
	}
}

func TestResumeResumedIsItsOwnMode(t *testing.T) {
	// --resumed is only for the watcher resume starts, so it never mixes with another mode.
	dir := pausedSessionNoDaemon(t)
	for _, other := range []string{"--once", "--detach", "--detach-child"} {
		if code, _, _ := runTestCLI(t, dir, "watch", "1", "--resumed", other); code != 2 {
			t.Fatalf("--resumed %s: exit %d, want 2", other, code)
		}
	}
}

func TestResumeWaitsForAWatcherLettingGo(t *testing.T) {
	// Right after a stop the old watcher still holds the lock and its lease until it is gone;
	// resume waits for it instead of refusing.
	dir := pausedSessionNoDaemon(t)
	d := filepath.Join(dir, "sessions", "1")
	os.WriteFile(filepath.Join(d, "stop"), nil, 0600)
	lock, _ := os.OpenFile(filepath.Join(d, "watch.lock"), os.O_CREATE|os.O_RDWR, 0600)
	syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	start, _ := clienv.LeaseIdentity(os.Getppid())
	data, _ := json.Marshal(clienv.WatchLease{Pid: os.Getppid(), Start: start, Beat: time.Now().Unix()})
	os.WriteFile(filepath.Join(d, "watch.lease"), append(data, '\n'), 0600)
	if !clienv.WatchedByOther(&(&cli{Env: clienv.Env{Dir: dir}}).Env, 1) {
		t.Fatal("the fake old watcher does not count as live")
	}
	time.AfterFunc(150*time.Millisecond, func() {
		os.Remove(filepath.Join(d, "watch.lease"))
		lock.Close()
	})
	old := lifecycle.ResumeExec
	ran := false
	lifecycle.ResumeExec = func([]string) error { ran = true; return nil }
	t.Cleanup(func() { lifecycle.ResumeExec = old })
	if code, _, errOut := runTestCLI(t, dir, "resume", "1"); code != 0 || !ran {
		t.Fatalf("exit %d ran %v (%q)", code, ran, errOut)
	}
}

func TestResumeNoRepauseAfterTheFirstBatch(t *testing.T) {
	// A resumed watcher that already finished a batch has started: a daemon that is gone at
	// its next wait does not pause the session.
	dir := pausedSessionNoDaemon(t)
	store := delivery.NewStore(dir)
	store.Begin(delivery.Record{Session: 1, Source: "old-1", Harness: "Claude Code", Text: "x"})
	store.Mark(1, "old-1", delivery.AdmissionConfirmed, "")
	ln, err := net.Listen("unix", filepath.Join(dir, "meow.sock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := ln.(*net.UnixListener).SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		ln.Close()
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { ln.Close(); <-done })
	go func() {
		defer close(done)
		defer ln.Close()
		defer os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600)
		conn, err := ln.Accept()
		if err != nil {
			t.Errorf("accept wait: %v", err)
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(2 * time.Second))
		dec := json.NewDecoder(conn)
		var req wire.Request
		if err := dec.Decode(&req); err != nil || req.Cmd != "wait" || req.To != "1" {
			t.Errorf("wait request %+v: %v", req, err)
			return
		}
		if err := json.NewEncoder(conn).Encode(daemonapi.Response{OK: true, Items: []delivery.Routed{{N: 1, Kind: "ORDER", ID: "old-1", Text: "x"}}}); err != nil {
			t.Errorf("send batch: %v", err)
			return
		}
		// Delivery reports use another connection before the batch can be acknowledged.
		report, err := ln.Accept()
		if err != nil {
			t.Errorf("accept delivery report: %v", err)
			return
		}
		defer report.Close()
		report.SetDeadline(time.Now().Add(2 * time.Second))
		var delivered wire.Request
		if err := json.NewDecoder(report).Decode(&delivered); err != nil || delivered.Cmd != "delivered" || delivered.To != "1" || delivered.Parts["ids"] != "old-1" {
			t.Errorf("delivery request %+v: %v", delivered, err)
			return
		}
		if err := json.NewEncoder(report).Encode(daemonapi.Response{OK: true}); err != nil {
			t.Errorf("answer delivery report: %v", err)
			return
		}
		var ack wire.Request
		if err := dec.Decode(&ack); err != nil || ack.Cmd != "ack" {
			t.Errorf("ack request %+v: %v", ack, err)
			return
		}
		// Turning the daemon off ends the next wait without repausing this watcher.
		if err := os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600); err != nil {
			t.Errorf("turn daemon off: %v", err)
			return
		}
		ln.Close()
		if err := json.NewEncoder(conn).Encode(daemonapi.Response{OK: true}); err != nil {
			t.Errorf("answer ack: %v", err)
		}
	}()
	if code, _, errOut := runTestCLI(t, dir, "watch", "1", "--resumed"); code != 3 {
		t.Fatalf("exit %d (%q), want 3", code, errOut)
	}
	if rec, err := store.Load(1, "old-1"); err != nil || !rec.Told {
		t.Fatalf("delivery report was not saved: told %v, error %v", rec.Told, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1", "stop")); err == nil {
		t.Fatal("a watcher that already ran a batch paused the session")
	}
}

// TestStartProjectLabel pins the new naming: the project is the main repository's folder, the
// start word is ignored, and a rename never loses the project.
func TestStartProjectLabel(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "shop-api")
	t.Setenv("WALKIE_HARNESS", "Claude Code")

	if n := startSession(t, dir, "bug fix"); n != "1" {
		t.Fatalf("start printed %q", n)
	}
	for name, want := range map[string]string{"project": "shop-api", "label": "shop-api"} {
		if got := strings.TrimSpace(readSessionFile(t, dir, 1, name)); got != want {
			t.Fatalf("%s is %q, want %q", name, got, want)
		}
	}
	if len(wa.madeNames) != 1 || wa.madeNames[0] != "#1 "+strings.TrimSpace(readSessionFile(t, dir, 1, "name")) {
		t.Fatalf("group names %q, want the word and number of session 1", wa.madeNames)
	}
}

// A session whose watcher ended on the idle stop wakes with a clean idle mark and a new idle
// window. The pause is not touched by the idle step: resume still clears it as it always did.
func TestResumeClearsTheIdleMarkAndStartsANewWindow(t *testing.T) {
	for _, paused := range []bool{false, true} {
		t.Run(fmt.Sprintf("paused=%v", paused), func(t *testing.T) {
			_, _, dir, _ := watchTestSession(t, "x")
			d := filepath.Join(dir, "sessions", "1")
			os.WriteFile(filepath.Join(d, "idle"), nil, 0600)
			stale := strconv.FormatInt(time.Now().Add(-7*time.Hour).Unix(), 10)
			os.WriteFile(filepath.Join(d, "idle-since"), []byte(stale), 0600)
			if paused {
				os.WriteFile(filepath.Join(d, "stop"), nil, 0600)
			}
			old := lifecycle.ResumeExec
			lifecycle.ResumeExec = func([]string) error { return nil }
			t.Cleanup(func() { lifecycle.ResumeExec = old })
			if code, out, errOut := runTestCLI(t, dir, "resume", "1"); code != 0 {
				t.Fatalf("resume: exit %d (%q %q)", code, out, errOut)
			}
			if statedir.FileExists(filepath.Join(d, "idle")) {
				t.Error("resume left the idle mark")
			}
			since, err := strconv.ParseFloat(statedir.SessionFile(d, "idle-since"), 64)
			if err != nil || time.Since(time.Unix(int64(since), 0)) > time.Minute {
				t.Errorf("idle-since is %q, want a time from just now", statedir.SessionFile(d, "idle-since"))
			}
		})
	}
}

// A resume that cannot start the watcher puts the session back as it was, idle mark and idle
// window included, so a guard still reads it as idle and not as dead.
func TestResumeThatFailsToStartKeepsTheIdleMarkAndWindow(t *testing.T) {
	_, _, dir, _ := watchTestSession(t, "x")
	d := filepath.Join(dir, "sessions", "1")
	os.WriteFile(filepath.Join(d, "idle"), nil, 0600)
	stale := strconv.FormatInt(time.Now().Add(-7*time.Hour).Unix(), 10)
	os.WriteFile(filepath.Join(d, "idle-since"), []byte(stale), 0600)
	old := lifecycle.ResumeExec
	lifecycle.ResumeExec = func([]string) error { return errors.New("exec refused") }
	t.Cleanup(func() { lifecycle.ResumeExec = old })
	if code, _, _ := runTestCLI(t, dir, "resume", "1"); code == 0 {
		t.Fatal("resume succeeded with a watcher that cannot start")
	}
	if !statedir.FileExists(filepath.Join(d, "idle")) {
		t.Error("a failed resume cleared the idle mark")
	}
	if got := statedir.SessionFile(d, "idle-since"); got != stale {
		t.Errorf("a failed resume left idle-since %q, want the old %q", got, stale)
	}
}

func TestSessionCommandsListNamesRefusedRepliesApartFromTheUncertainOnes(t *testing.T) {
	_, dir, group := deliveryTestSession(t)
	store := delivery.NewStore(dir)
	for _, id := range []string{"src-r", "src-u"} {
		if err := store.Begin(delivery.Record{Session: 1, Source: id, Group: group, Harness: "Claude Code", Text: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Mark(1, "src-r", delivery.AdmissionRefused, "refused four times"); err != nil {
		t.Fatal(err)
	}
	// A refused reply never reached the harness, so accepted is the wrong answer for it.
	code, out, _ := runTestCLI(t, dir, "ls")
	if code != 0 || !strings.Contains(out, "1 reply refused") || strings.Contains(out, "uncertain") {
		t.Fatalf("ls with one refused reply: exit %d, out %q, want it named refused and not uncertain", code, out)
	}
	if err := store.Mark(1, "src-u", delivery.AdmissionInflight, "interrupted"); err != nil {
		t.Fatal(err)
	}
	code, out, _ = runTestCLI(t, dir, "ls")
	if code != 0 || !strings.Contains(out, "1 reply uncertain") || !strings.Contains(out, "1 reply refused") {
		t.Fatalf("ls: exit %d, out %q, want one uncertain (the inflight one) and one refused", code, out)
	}
	if err := store.Mark(1, "src-u", delivery.AdmissionUncertain, "no answer"); err != nil {
		t.Fatal(err)
	}
	if err := store.Mark(1, "src-r", delivery.AdmissionUncertain, "no answer either"); err != nil {
		t.Fatal(err)
	}
	code, out, _ = runTestCLI(t, dir, "ls")
	if code != 0 || !strings.Contains(out, "2 replies uncertain") || strings.Contains(out, "refused") {
		t.Fatalf("ls: exit %d, out %q, want two uncertain and no refused", code, out)
	}
}

// oldWatcher stands for a detached watcher that still runs for session 1: it holds the watch
// lock and a fresh lease under another live pid. Nothing is signalled: its stop only lets go
// of the lock and the lease, the way a real exit does.
type oldWatcher struct {
	session string
	killed  int
	lock    *os.File
	// kill is what the stop of the old watcher does; a test replaces it to make the stop fail.
	kill func() error
}

func runOldWatcher(t *testing.T, dir string) *oldWatcher {
	t.Helper()
	w := &oldWatcher{session: filepath.Join(dir, "sessions", "1")}
	lock, err := os.OpenFile(filepath.Join(w.session, "watch.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	w.lock = lock
	other := os.Getppid()
	start, _ := platform.ProcessStartIdentity(other)
	lease, _ := json.Marshal(clienv.WatchLease{Pid: other, Start: start, Beat: time.Now().Unix()})
	os.WriteFile(filepath.Join(w.session, "watch.lease"), append(lease, '\n'), 0600)
	os.WriteFile(filepath.Join(w.session, "watch.pid"), []byte(strconv.Itoa(other)+"\n"), 0600)
	w.kill = w.endWatcher
	oldKiller, oldWait := platform.PIDKillerFor, clienv.ResumeLockWait
	platform.PIDKillerFor = func() platform.PIDKiller {
		return platform.PIDKiller{
			Command: func(pid int) string {
				if pid == other {
					return "walkie watch 1 --detach-child"
				}
				return ""
			},
			Kill: func(int) error { w.killed++; return w.kill() },
		}
	}
	clienv.ResumeLockWait = 100 * time.Millisecond
	t.Cleanup(func() {
		platform.PIDKillerFor, clienv.ResumeLockWait = oldKiller, oldWait
		w.endWatcher()
	})
	return w
}

// endWatcher lets go of the old watcher's lock and lease, as its exit would.
func (w *oldWatcher) endWatcher() error {
	if w.lock != nil {
		syscall.Flock(int(w.lock.Fd()), syscall.LOCK_UN)
		w.lock.Close()
		w.lock = nil
	}
	os.Remove(filepath.Join(w.session, "watch.lease"))
	return nil
}

// takeoverRig is a Codex session bound to thread-1 in its own home, whose detached watcher
// still runs, about to be resumed from thread-2 in another home.
type takeoverRig struct {
	*oldWatcher
	dir, oldHome, newHome string
	started               int
}

func newTakeoverRig(t *testing.T) *takeoverRig {
	t.Helper()
	r := &takeoverRig{oldHome: t.TempDir(), newHome: t.TempDir()}
	t.Setenv("CODEX_HOME", r.oldHome)
	r.dir = codexTestSession(t)
	r.oldWatcher = runOldWatcher(t, r.dir)
	oldCmd := watching.DetachCmd
	watching.DetachCmd = func(string, int) *exec.Cmd { r.started++; return exec.Command("true") }
	t.Cleanup(func() { watching.DetachCmd = oldCmd })
	// The caller is another Codex thread, alive, in another home.
	t.Setenv("CODEX_THREAD_ID", "thread-2")
	t.Setenv("CODEX_HOME", r.newHome)
	t.Cleanup(holdThreadLock(t, r.newHome, "thread-2"))
	return r
}

// binding is the thread and home session 1 names right now.
func (r *takeoverRig) binding(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(readSessionFile(t, r.dir, 1, "harness-id")) + " in " + strings.TrimSpace(readSessionFile(t, r.dir, 1, "codex-home"))
}

func (r *takeoverRig) paused() bool {
	_, err := os.Stat(filepath.Join(r.dir, "sessions", "1", "stop"))
	return err == nil
}

func TestSessionResumeTakeover(t *testing.T) {
	kept := []string{"group", "label", "project", "thinking", "inbox-cursor", "sent-ids", "harness", "link"}

	t.Run("a stopped owner's session moves to this thread", func(t *testing.T) {
		r := newTakeoverRig(t)
		before := map[string]string{}
		for _, name := range kept {
			before[name] = readSessionFile(t, r.dir, 1, name)
		}
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1")
		if code != 0 || r.killed != 1 || r.started != 1 {
			t.Fatalf("exit %d killed %d started %d (out %q err %q)", code, r.killed, r.started, out, errOut)
		}
		if got, want := r.binding(t), "thread-2 in "+r.newHome; got != want {
			t.Fatalf("binding %q, want %q", got, want)
		}
		for _, name := range kept {
			if got := readSessionFile(t, r.dir, 1, name); got != before[name] {
				t.Fatalf("%s became %q, want %q", name, got, before[name])
			}
		}
		if r.paused() {
			t.Fatal("the moved session is still paused")
		}
		if !strings.Contains(out, "thread-1") {
			t.Fatalf("the move is not reported: %q", out)
		}
	})

	t.Run("a paused session with no watcher moves too", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.endWatcher()
		os.WriteFile(filepath.Join(r.dir, "sessions", "1", "stop"), nil, 0600)
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1")
		if code != 0 || r.started != 1 || r.paused() {
			t.Fatalf("exit %d started %d paused %v (out %q err %q)", code, r.started, r.paused(), out, errOut)
		}
		if got, want := r.binding(t), "thread-2 in "+r.newHome; got != want {
			t.Fatalf("binding %q, want %q", got, want)
		}
	})

	// Every refusal before the old watcher stops leaves the session exactly as it was.
	refused := func(t *testing.T, r *takeoverRig, why string) {
		t.Helper()
		was := r.binding(t)
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1")
		if code != 1 || r.killed != 0 || r.started != 0 || !strings.Contains(errOut, why) {
			t.Fatalf("exit %d killed %d started %d (out %q err %q), want a refusal saying %q", code, r.killed, r.started, out, errOut, why)
		}
		if got := r.binding(t); got != was {
			t.Fatalf("binding became %q, want %q", got, was)
		}
		if r.paused() {
			t.Fatal("a refused takeover paused the session")
		}
	}

	t.Run("a live owner keeps its session", func(t *testing.T) {
		r := newTakeoverRig(t)
		t.Cleanup(holdThreadLock(t, r.oldHome, "thread-1"))
		refused(t, r, "thread-1 is still alive")
	})

	t.Run("an owner with no home on record cannot be checked", func(t *testing.T) {
		r := newTakeoverRig(t)
		os.Remove(filepath.Join(r.dir, "sessions", "1", "codex-home"))
		refused(t, r, "cannot tell whether")
	})

	t.Run("an owner whose lock cannot be read cannot be checked", func(t *testing.T) {
		r := newTakeoverRig(t)
		os.MkdirAll(filepath.Join(r.oldHome, "thread-writer-locks", "thread-1.lock"), 0700)
		refused(t, r, "cannot tell whether")
	})

	t.Run("a second resume at the same time is refused", func(t *testing.T) {
		r := newTakeoverRig(t)
		f, err := os.OpenFile(filepath.Join(r.dir, "sessions", "1", "takeover.lock"), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		refused(t, r, "another resume")
	})

	t.Run("an id another session holds is never taken", func(t *testing.T) {
		r := newTakeoverRig(t)
		// Session 2 already runs as thread-2, the caller. Two sessions with one id would make
		// every lookup by that id find nobody, so session 1 must stay where it is.
		one, two := filepath.Join(r.dir, "sessions", "1"), filepath.Join(r.dir, "sessions", "2")
		if err := os.MkdirAll(two, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(two, "harness-id"), []byte("thread-2\n"), 0600); err != nil {
			t.Fatal(err)
		}
		wasOne, wasTwo := sessionFiles(t, one), sessionFiles(t, two)
		refused(t, r, "session #2 already holds")
		if !maps.Equal(sessionFiles(t, one), wasOne) || !maps.Equal(sessionFiles(t, two), wasTwo) {
			t.Fatal("a refused resume changed a session's files")
		}
	})

	t.Run("the same thread never takes its own session over", func(t *testing.T) {
		r := newTakeoverRig(t)
		t.Setenv("CODEX_THREAD_ID", "thread-1")
		code, _, errOut := runTestCLI(t, r.dir, "resume", "1")
		if code != 1 || r.killed != 0 || !strings.Contains(errOut, "already has a watcher") {
			t.Fatalf("exit %d killed %d (%q), want the old refusal", code, r.killed, errOut)
		}
	})

	t.Run("a watcher that does not stop keeps the session as it was", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.kill = func() error { return errors.New("operation not permitted") }
		was := r.binding(t)
		code, _, errOut := runTestCLI(t, r.dir, "resume", "1")
		if code != 1 || r.started != 0 || !strings.Contains(errOut, "did not stop") || !strings.Contains(errOut, "thread-1") {
			t.Fatalf("exit %d started %d (%q)", code, r.started, errOut)
		}
		if got := r.binding(t); got != was || r.paused() {
			t.Fatalf("binding %q paused %v, want %q unpaused", got, r.paused(), was)
		}
	})

	t.Run("an owner that comes back while its watcher stops keeps the session", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.kill = func() error {
			t.Cleanup(holdThreadLock(t, r.oldHome, "thread-1"))
			return r.endWatcher()
		}
		was := r.binding(t)
		code, _, errOut := runTestCLI(t, r.dir, "resume", "1")
		if code != 1 || r.started != 0 || !strings.Contains(errOut, "paused") {
			t.Fatalf("exit %d started %d (%q)", code, r.started, errOut)
		}
		// Its watcher is gone, so the session says so by staying paused.
		if got := r.binding(t); got != was || !r.paused() {
			t.Fatalf("binding %q paused %v, want %q paused", got, r.paused(), was)
		}
	})

	t.Run("a replacement watcher that cannot start leaves the session bound and paused", func(t *testing.T) {
		r := newTakeoverRig(t)
		watching.DetachCmd = func(string, int) *exec.Cmd { return exec.Command(filepath.Join(r.dir, "no-such-binary")) }
		code, _, errOut := runTestCLI(t, r.dir, "resume", "1")
		if code == 0 || !strings.Contains(errOut, "no watcher runs") {
			t.Fatalf("exit %d (%q)", code, errOut)
		}
		if got, want := r.binding(t), "thread-2 in "+r.newHome; got != want || !r.paused() {
			t.Fatalf("binding %q paused %v, want %q paused", got, r.paused(), want)
		}
	})

	// A resume from another harness takes the session too, harness and all. Before, it only
	// started a watcher, and the agent then spoke under the old harness's name.
	binding := []string{"harness", "harness-id", "owner", "codex-home", "harness-pid"}
	snapshot := func(t *testing.T, dir string) map[string]string {
		t.Helper()
		files := map[string]string{}
		for _, name := range binding {
			files[name] = statedir.SessionFile(filepath.Join(dir, "sessions", "1"), name)
		}
		return files
	}
	claudeCaller := func(t *testing.T, r *harnessRig) (int, string, string) {
		t.Helper()
		r.runUnder("Claude Code", newOwnerPid)
		return runTestCLI(t, r.dir, "resume", "1", "--harness", "Claude Code", "--harness-id", "new-id")
	}
	movedToClaude := func(t *testing.T, dir string) {
		t.Helper()
		d := filepath.Join(dir, "sessions", "1")
		if got := strings.TrimSpace(statedir.SessionFile(d, "harness")); got != "Claude Code" {
			t.Fatalf("harness %q, want Claude Code", got)
		}
		if got := strings.TrimSpace(statedir.SessionFile(d, "harness-id")); got != "new-id" {
			t.Fatalf("harness-id %q, want new-id", got)
		}
		if got := statedir.SessionFile(d, "owner"); !strings.Contains(got, strconv.Itoa(newOwnerPid)) {
			t.Fatalf("owner %q, want the Claude Code process %d", got, newOwnerPid)
		}
		if got := statedir.SessionFile(d, "harness-pid"); !strings.Contains(got, strconv.Itoa(newOwnerPid)) {
			t.Fatalf("harness-pid %q, want the Claude Code process %d", got, newOwnerPid)
		}
		if got := harnessrt.SessionIdentity(&clienv.Env{Dir: dir}, 1).Name; got != "Claude Code" {
			t.Fatalf("the session speaks as %q, want Claude Code", got)
		}
	}

	t.Run("an OMP session whose owner stopped moves to Claude Code", func(t *testing.T) {
		r := newHarnessRig(t, "OMP")
		code, out, errOut := claudeCaller(t, r)
		if code != 0 {
			t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
		}
		movedToClaude(t, r.dir)
	})

	// The old harness's model would be a wrong claim once another harness runs the session.
	t.Run("a session moved to another harness shows the caller's model", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			extra []string
			want  string
		}{
			{"with --model", []string{"--model", "Opus 5.5 · low"}, "Opus 5.5 · xhigh"},
			{"with a --model that ends in no effort word", []string{"--model", "Opus 5.5 · fast"}, "Opus 5.5 · fast · xhigh"},
			{"without --model", nil, "unknown"},
		} {
			t.Run(c.name, func(t *testing.T) {
				r := newHarnessRig(t, "OMP")
				os.WriteFile(filepath.Join(r.dir, "sessions", "1", "model"), []byte("omp-model\n"), 0600)
				r.runUnder("Claude Code", newOwnerPid)
				claudeRuns(t, effortConversation, "xhigh")
				args := append([]string{"resume", "1"}, c.extra...)
				code, out, errOut := runTestCLI(t, r.dir, append(args, "--harness", "Claude Code", "--harness-id", effortConversation)...)
				if code != 0 {
					t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
				}
				if got := strings.TrimSpace(readSessionFile(t, r.dir, 1, "model")); got != c.want {
					t.Fatalf("model %q, want %q", got, c.want)
				}
			})
		}
	})

	// A wrong model or effort given at the first start can be fixed by running up again.
	t.Run("a same-harness resume saves its --model", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			extra []string
			want  string
		}{
			{"with --model", []string{"--model", "other"}, "other"},
			{"without --model", nil, "omp-model"},
		} {
			t.Run(c.name, func(t *testing.T) {
				r := newHarnessRig(t, "OMP")
				os.WriteFile(filepath.Join(r.dir, "sessions", "1", "model"), []byte("omp-model\n"), 0600)
				if code, out, errOut := r.as(t, append([]string{"resume", "1"}, c.extra...)...); code != 0 {
					t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
				}
				if got := strings.TrimSpace(readSessionFile(t, r.dir, 1, "model")); got != c.want {
					t.Fatalf("model %q, want %q", got, c.want)
				}
			})
		}
	})

	// The group shows who runs it now, and says so once, so a new marker is no surprise.
	t.Run("the group hears about a move to another harness", func(t *testing.T) {
		notice := func(r *harnessRig) string {
			return "text " + strings.TrimSpace(statedir.SessionFile(filepath.Join(r.dir, "sessions", "1"), "group")) + " Session #1 moved from OMP to Claude Code."
		}
		said := func(r *harnessRig, line string) int {
			r.wa.mu.Lock()
			defer r.wa.mu.Unlock()
			count := 0
			for _, s := range r.wa.sent {
				if s == line {
					count++
				}
			}
			return count
		}
		photos := func(r *harnessRig) [][]byte {
			r.wa.mu.Lock()
			defer r.wa.mu.Unlock()
			return slices.Clone(r.wa.photos)
		}

		t.Run("a move sets the new icon and says it once", func(t *testing.T) {
			r := newHarnessRig(t, "OMP")
			before := len(photos(r))
			if code, out, errOut := claudeCaller(t, r); code != 0 {
				t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
			}
			icon, _ := harnessrt.HarnessIcon("Claude Code", strings.TrimSpace(statedir.SessionFile(filepath.Join(r.dir, "sessions", "1"), "group")), 1)
			got := photos(r)
			if len(got) != before+1 || !bytes.Equal(got[len(got)-1], icon) {
				t.Fatalf("%d icons after the move, want one more with the Claude Code icon", len(got)-before)
			}
			if n := said(r, notice(r)); n != 1 {
				t.Fatalf("the notice went out %d times, want once; sent %q", n, r.wa.sent)
			}
		})

		t.Run("a same-harness takeover changes neither", func(t *testing.T) {
			r := newHarnessRig(t, "OMP")
			before, sent := len(photos(r)), len(r.wa.sent)
			if code, out, errOut := r.as(t, "resume", "1"); code != 0 {
				t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
			}
			if len(photos(r)) != before || len(r.wa.sent) != sent {
				t.Fatalf("a same-harness move sent %q", r.wa.sent[sent:])
			}
		})

		t.Run("a refused move changes neither", func(t *testing.T) {
			r := newHarnessRig(t, "OMP")
			r.oldOwnerLive()
			before, sent := len(photos(r)), len(r.wa.sent)
			if code, _, _ := claudeCaller(t, r); code != 1 {
				t.Fatalf("exit %d, want the refusal", code)
			}
			if len(photos(r)) != before || len(r.wa.sent) != sent {
				t.Fatalf("a refused move sent %q", r.wa.sent[sent:])
			}
		})

		t.Run("a refused icon only warns", func(t *testing.T) {
			r := newHarnessRig(t, "OMP")
			r.wa.photoErr = true
			code, out, errOut := claudeCaller(t, r)
			if code != 0 || !strings.Contains(errOut, "no group icon") {
				t.Fatalf("exit %d (out %q err %q), want the move with a warning", code, out, errOut)
			}
			movedToClaude(t, r.dir)
			if n := said(r, notice(r)); n != 1 {
				t.Fatalf("the notice went out %d times, want once", n)
			}
		})
	})

	t.Run("an OMP owner nobody can prove stopped keeps its session", func(t *testing.T) {
		r := newHarnessRig(t, "OMP")
		r.procs[9000540] = fakeProc{ppid: 1, command: "bun /opt/omp/bin/omp --yolo", start: r.old.start}
		was := snapshot(t, r.dir)
		code, out, errOut := claudeCaller(t, r)
		if code != 1 || !strings.Contains(errOut, "cannot tell whether") || r.started != 0 {
			t.Fatalf("exit %d started %d (out %q err %q), want a refusal saying cannot tell", code, r.started, out, errOut)
		}
		if got := snapshot(t, r.dir); !maps.Equal(got, was) {
			t.Fatalf("binding became %v, want %v", got, was)
		}
	})

	t.Run("a live OMP owner keeps its session", func(t *testing.T) {
		r := newHarnessRig(t, "OMP")
		r.oldOwnerLive()
		was := snapshot(t, r.dir)
		code, out, errOut := claudeCaller(t, r)
		if code != 1 || !strings.Contains(errOut, "is still alive") || r.started != 0 {
			t.Fatalf("exit %d started %d (out %q err %q), want a refusal saying still alive", code, r.started, out, errOut)
		}
		if got := snapshot(t, r.dir); !maps.Equal(got, was) {
			t.Fatalf("binding became %v, want %v", got, was)
		}
	})

	t.Run("a Codex session whose thread stopped moves to Claude Code", func(t *testing.T) {
		r := newTakeoverRig(t)
		clearHarnessEnv(t)
		hr := &harnessRig{dir: r.dir, procs: map[int]fakeProc{}}
		useFakeProcs(t, hr.procs)
		// Claude Code reads the printed reply, so the resume runs its watcher in the foreground.
		// A real exec would start this test binary again.
		oldExec := lifecycle.ResumeExec
		lifecycle.ResumeExec = func([]string) error { hr.started++; return nil }
		t.Cleanup(func() { lifecycle.ResumeExec = oldExec })
		code, out, errOut := claudeCaller(t, hr)
		if code != 0 {
			t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
		}
		movedToClaude(t, r.dir)
		if got := statedir.SessionFile(filepath.Join(r.dir, "sessions", "1"), "codex-home"); got != "" {
			t.Fatalf("codex-home %q stayed on a Claude Code session", got)
		}
	})

	t.Run("a Claude Code session whose owner stopped moves to Codex", func(t *testing.T) {
		r := newHarnessRig(t, "Claude Code")
		home := t.TempDir()
		t.Setenv("CODEX_THREAD_ID", "thread-2")
		t.Setenv("CODEX_HOME", home)
		t.Cleanup(holdThreadLock(t, home, "thread-2"))
		r.runUnder("Codex", newOwnerPid)
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--harness", "Codex", "--harness-id", "thread-2")
		if code != 0 {
			t.Fatalf("exit %d (out %q err %q), want the takeover", code, out, errOut)
		}
		d := filepath.Join(r.dir, "sessions", "1")
		if got := strings.TrimSpace(statedir.SessionFile(d, "harness")); got != "Codex" {
			t.Fatalf("harness %q, want Codex", got)
		}
		if got := strings.TrimSpace(statedir.SessionFile(d, "harness-id")) + " in " + strings.TrimSpace(statedir.SessionFile(d, "codex-home")); got != "thread-2 in "+home {
			t.Fatalf("binding %q, want thread-2 in %s", got, home)
		}
		if got := statedir.SessionFile(d, "owner"); got != "" {
			t.Fatalf("owner %q stayed on a Codex session", got)
		}
	})
}

// stateSnapshot is every file under the sessions folder with its content, so a test can tell
// that a command changed nothing there. Lock files are left out: they are empty and only make
// two commands take turns.
func stateSnapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	filepath.Walk(filepath.Join(dir, "sessions"), func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && !strings.HasSuffix(path, ".lock") {
			data, _ := os.ReadFile(path)
			files[path] = string(data)
		}
		return nil
	})
	return files
}

// stateChanges names the files a command added, removed or rewrote.
func stateChanges(before, after map[string]string) []string {
	var changed []string
	for path, data := range after {
		if old, ok := before[path]; !ok || old != data {
			changed = append(changed, path)
		}
	}
	for path := range before {
		if _, ok := after[path]; !ok {
			changed = append(changed, path)
		}
	}
	sort.Strings(changed)
	return changed
}

// startOffer runs a Codex start from thread-2 and returns the offer it printed for each
// session number, failing the test when start did not stop at an offer.
func startOffer(t *testing.T, dir string) map[string]string {
	t.Helper()
	code, out, errOut := runTestCLI(t, dir, "start", "--harness", "Codex", "--harness-id", "thread-2")
	if code != 3 || !strings.HasPrefix(out, "REUSE AVAILABLE\n") {
		t.Fatalf("start: exit %d (out %q err %q), want a reuse offer", code, out, errOut)
	}
	offers := map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^@(\d+) .* offer ([0-9a-f]+)$`).FindAllStringSubmatch(out, -1) {
		offers[m[1]] = m[2]
	}
	return offers
}

// addStoppedSession gives the rig a second session, of thread-3 in the old home, whose thread
// stopped too. With two candidates a start lists them and takes neither.
func (r *takeoverRig) addStoppedSession(t *testing.T) {
	t.Helper()
	t.Setenv("CODEX_HOME", r.oldHome)
	if code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Codex", "--harness-id", "thread-3", "--new"); code != 0 || strings.TrimSpace(out) != "2" {
		t.Fatalf("second session: exit %d (%q %q)", code, out, errOut)
	}
	t.Setenv("CODEX_HOME", r.newHome)
}

// listedOffer lists the rig's two stopped sessions and returns the offer printed for session 1.
func listedOffer(t *testing.T, r *takeoverRig) string {
	t.Helper()
	r.addStoppedSession(t)
	return startOffer(t, r.dir)["1"]
}

// startTakes runs a Codex start from thread-2 and fails unless it took session n back: n is the
// first line, the session names thread-2 now, it is not paused, and no session after it was made.
func startTakes(t *testing.T, r *takeoverRig, n int) string {
	t.Helper()
	code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Codex", "--harness-id", "thread-2")
	first, _, _ := strings.Cut(out, "\n")
	if code != 0 || first != strconv.Itoa(n) {
		t.Fatalf("start: exit %d (out %q err %q), want session %d taken back", code, out, errOut, n)
	}
	if got := strings.TrimSpace(readSessionFile(t, r.dir, n, "harness-id")); got != "thread-2" {
		t.Fatalf("session %d is bound to %q, want thread-2", n, got)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "sessions", strconv.Itoa(n), "stop")); err == nil {
		t.Fatalf("session %d is still paused after the start took it", n)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "sessions", strconv.Itoa(n+1))); err == nil {
		t.Fatalf("the start made session %d as well", n+1)
	}
	return out
}

func TestSessionStartReuseOffer(t *testing.T) {
	t.Run("a single stopped owner's session is taken back with no new group", func(t *testing.T) {
		r := newTakeoverRig(t)
		os.WriteFile(filepath.Join(r.dir, "sessions", "1", "stop"), nil, 0600)
		startTakes(t, r, 1)
		if r.killed != 1 {
			t.Fatalf("the old watcher was stopped %d times, want once", r.killed)
		}
	})

	t.Run("an unanswered list changes nothing", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		// Paused or still watched, a session of a stopped thread is listed all the same.
		os.WriteFile(filepath.Join(r.dir, "sessions", "1", "stop"), nil, 0600)
		// A parked group waits too. The offer comes first, so the start must not take it:
		// the snapshot below would show a changed parked list.
		if err := addParked(r.dir, workspaces.ParkedGroup{ID: "120363000000000900@g.us", Number: 1, Parked: time.Now()}); err != nil {
			t.Fatal(err)
		}
		before := stateSnapshot(t, r.dir)
		offers := startOffer(t, r.dir)
		if len(offers) != 2 || offers["1"] == "" {
			t.Fatalf("offers %v, want sessions 1 and 2", offers)
		}
		if changed := stateChanges(before, stateSnapshot(t, r.dir)); len(changed) > 0 {
			t.Fatalf("an unanswered offer changed %v", changed)
		}
		if r.killed != 0 || r.started != 0 {
			t.Fatalf("an offer killed %d and started %d watchers", r.killed, r.started)
		}
	})

	t.Run("every eligible session is offered, each with its own offer", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		offers := startOffer(t, r.dir)
		if len(offers) != 2 || offers["1"] == "" || offers["2"] == "" || offers["1"] == offers["2"] {
			t.Fatalf("offers %v, want sessions 1 and 2 with different offers", offers)
		}
	})

	// A start with nothing to offer makes its session the way it always did.
	normal := func(t *testing.T, r *takeoverRig, thread string) {
		t.Helper()
		code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Codex", "--harness-id", thread)
		if code != 0 || strings.TrimSpace(out) != "2" {
			t.Fatalf("start: exit %d (out %q err %q), want session 2", code, out, errOut)
		}
	}
	// A candidate walkie may not take is listed with why, so the start makes no group for it.
	listedWith := func(t *testing.T, r *takeoverRig, why string) {
		t.Helper()
		code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Codex", "--harness-id", "thread-2")
		if code != 3 || !regexp.MustCompile(`(?m)^@1 .*`+why+`.* offer [0-9a-f]{16}$`).MatchString(out) {
			t.Fatalf("start: exit %d (out %q err %q), want session 1 listed saying %q", code, out, errOut, why)
		}
		if _, err := os.Stat(filepath.Join(r.dir, "sessions", "2")); err == nil {
			t.Fatal("a list made session 2")
		}
		if got := r.binding(t); !strings.HasPrefix(got, "thread-1 in ") {
			t.Fatalf("a list moved session 1 to %q", got)
		}
	}
	t.Run("a live owner's session is listed with its reason", func(t *testing.T) {
		r := newTakeoverRig(t)
		t.Cleanup(holdThreadLock(t, r.oldHome, "thread-1"))
		listedWith(t, r, "still alive")
	})
	t.Run("a session nobody can check is listed with its reason", func(t *testing.T) {
		r := newTakeoverRig(t)
		os.Remove(filepath.Join(r.dir, "sessions", "1", "codex-home"))
		listedWith(t, r, "cannot tell")
	})
	t.Run("a session without a group is not offered", func(t *testing.T) {
		r := newTakeoverRig(t)
		os.Remove(filepath.Join(r.dir, "sessions", "1", "group"))
		normal(t, r, "thread-2")
	})
	// Walkie deleted that chat, so orders sent there would reach nobody.
	t.Run("a session whose group walkie left is not offered", func(t *testing.T) {
		r := newTakeoverRig(t)
		group := strings.TrimSpace(readSessionFile(t, r.dir, 1, "group"))
		statedir.WriteFile(filepath.Join(r.dir, "left-groups"), "other@g.us\n  "+group+"  \n")
		normal(t, r, "thread-2")
	})
	t.Run("a session whose group is not in left-groups is still taken", func(t *testing.T) {
		r := newTakeoverRig(t)
		statedir.WriteFile(filepath.Join(r.dir, "left-groups"), "other@g.us\n\n")
		startTakes(t, r, 1)
	})
	// The tests run inside this Git repository, so with the By project layout the start's
	// folder names a workspace even before it has a record.
	ownWorkspace := func(t *testing.T, r *takeoverRig) string {
		t.Helper()
		statedir.WriteFile(installer.LayoutPath(r.dir), installer.LayoutByProject+"\n")
		cwd, _ := os.Getwd()
		w, err := workspaces.For(cwd)
		if err != nil {
			t.Fatal(err)
		}
		return w.ID
	}
	t.Run("a session of another workspace is not offered", func(t *testing.T) {
		r := newTakeoverRig(t)
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", workspaces.File), "other-project\n")
		normal(t, r, "thread-2")
	})
	t.Run("a session of the start's own workspace is taken", func(t *testing.T) {
		r := newTakeoverRig(t)
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", workspaces.File), ownWorkspace(t, r)+"\n")
		startTakes(t, r, 1)
	})
	t.Run("a session with no workspace is not offered to a start whose folder has one", func(t *testing.T) {
		r := newTakeoverRig(t)
		ownWorkspace(t, r)
		code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Codex", "--harness-id", "thread-2")
		if code == 3 || strings.Contains(out, "REUSE") {
			t.Fatalf("start: exit %d (out %q err %q), want no offer", code, out, errOut)
		}
	})
	t.Run("a stopped dispatcher session is not offered", func(t *testing.T) {
		r := newTakeoverRig(t)
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", statedir.RoleFile), "dispatcher\n")
		normal(t, r, "thread-2")
	})
	t.Run("a start walkie launched is not offered and makes its own session", func(t *testing.T) {
		r := newTakeoverRig(t)
		id := ownWorkspace(t, r)
		statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", workspaces.File), id+"\n")
		cwd, _ := os.Getwd()
		w, _ := workspaces.For(cwd)
		w.Dispatcher, w.Community, w.Announcement, w.Stage = statedir.NoDispatcher, "c-1@g.us", "a-1@g.us", wsops.StageAnnouncement
		w.Workers = []workspaces.WorkerEntry{{Launch: "w1", Stage: "started", Harness: "Codex"}}
		if err := workspaces.SaveIn(r.dir, w); err != nil {
			t.Fatal(err)
		}
		t.Setenv("WALKIE_WORKSPACE", id)
		t.Setenv("WALKIE_ROLE", "worker")
		t.Setenv("WALKIE_LAUNCH", "w1")
		code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Codex", "--harness-id", "thread-2")
		if code != 0 || strings.TrimSpace(out) != "2" {
			t.Fatalf("start: exit %d (out %q err %q), want session 2 with no offer", code, out, errOut)
		}
		if got := r.binding(t); !strings.HasPrefix(got, "thread-1 in ") {
			t.Fatalf("the launch took session 1 over: %q", got)
		}
	})
	t.Run("a thread that already owns a session gets it back", func(t *testing.T) {
		r := newTakeoverRig(t)
		t.Setenv("CODEX_THREAD_ID", "thread-1")
		// The first start gave the session a word from the list.
		name := strings.TrimSpace(readSessionFile(t, r.dir, 1, "name"))
		if !slices.Contains(chatgroups.SessionWords, name) {
			t.Fatalf("the new session's name is %q, want a word from the list", name)
		}
		// A bare start returns the session this thread owns, without an offer and without a
		// second group; a new one needs --new.
		code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Codex", "--harness-id", "thread-1")
		if code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("start: exit %d (out %q err %q), want session 1", code, out, errOut)
		}
		if got := strings.TrimSpace(readSessionFile(t, r.dir, 1, "name")); got != name {
			t.Fatalf("a second start changed the name from %q to %q", name, got)
		}
	})

	t.Run("declining makes one new session without asking again", func(t *testing.T) {
		r := newTakeoverRig(t)
		listedOffer(t, r)
		code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Codex", "--harness-id", "thread-2", "--new")
		if code != 0 || strings.TrimSpace(out) != "3" {
			t.Fatalf("start --new: exit %d (out %q err %q), want session 3", code, out, errOut)
		}
		if got := r.binding(t); !strings.HasPrefix(got, "thread-1 in ") {
			t.Fatalf("declining touched session 1: %q", got)
		}
	})

	t.Run("a declined start that fails says so", func(t *testing.T) {
		r := newTakeoverRig(t)
		os.WriteFile(filepath.Join(r.dir, "meow-off"), nil, 0600)
		code, out, _ := runTestCLI(t, r.dir, "start", "--harness", "Codex", "--harness-id", "thread-2", "--new")
		if code != 1 || strings.Contains(out, "REUSE") {
			t.Fatalf("start --new with the daemon off: exit %d (out %q), want 1", code, out)
		}
	})
}

func TestSessionResumeOfferGuard(t *testing.T) {
	// A new conversation owns no session yet, so a bare resume looks for one the way start does.
	t.Run("a bare resume from a new thread takes back the one stopped session", func(t *testing.T) {
		r := newTakeoverRig(t)
		code, out, errOut := runTestCLI(t, r.dir, "resume")
		if code != 0 || r.killed != 1 || r.started != 1 || r.paused() {
			t.Fatalf("exit %d killed %d started %d paused %v (out %q err %q)", code, r.killed, r.started, r.paused(), out, errOut)
		}
		if got, want := r.binding(t), "thread-2 in "+r.newHome; got != want {
			t.Fatalf("binding %q, want %q", got, want)
		}
	})
	t.Run("a bare resume from a new thread lists two stopped sessions", func(t *testing.T) {
		r := newTakeoverRig(t)
		r.addStoppedSession(t)
		code, out, errOut := runTestCLI(t, r.dir, "resume")
		if code != 3 || !strings.HasPrefix(out, "REUSE AVAILABLE\n") || r.killed != 0 || r.started != 0 {
			t.Fatalf("exit %d killed %d started %d (out %q err %q), want the list", code, r.killed, r.started, out, errOut)
		}
		if got := r.binding(t); !strings.HasPrefix(got, "thread-1 in ") {
			t.Fatalf("a list moved session 1 to %q", got)
		}
	})

	t.Run("accepting an offer moves the session it named", func(t *testing.T) {
		r := newTakeoverRig(t)
		offer := listedOffer(t, r)
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--offer", offer)
		if code != 0 || r.killed != 1 || r.started != 1 {
			t.Fatalf("exit %d killed %d started %d (out %q err %q)", code, r.killed, r.started, out, errOut)
		}
		if got, want := r.binding(t), "thread-2 in "+r.newHome; got != want {
			t.Fatalf("binding %q, want %q", got, want)
		}
	})

	t.Run("an accepted offer whose watcher fails says so", func(t *testing.T) {
		r := newTakeoverRig(t)
		offer := listedOffer(t, r)
		watching.DetachCmd = func(string, int) *exec.Cmd { return exec.Command(filepath.Join(r.dir, "no-such-binary")) }
		if code, _, errOut := runTestCLI(t, r.dir, "resume", "1", "--offer", offer); code == 0 || !strings.Contains(errOut, "no watcher runs") {
			t.Fatalf("exit %d (%q), want the watcher failure", code, errOut)
		}
	})

	t.Run("a malformed offer is refused", func(t *testing.T) {
		r := newTakeoverRig(t)
		for _, args := range [][]string{
			{"resume", "1", "--offer", "not-an-offer"},
			{"resume", "1", "--offer"},
			{"resume", "--offer", "abcdefabcdefabcd"},
		} {
			if code, out, _ := runTestCLI(t, r.dir, args...); code != 2 {
				t.Fatalf("%v: exit %d, want 2 (out %q)", args, code, out)
			}
		}
		if r.killed != 0 || r.started != 0 {
			t.Fatalf("a malformed offer killed %d and started %d", r.killed, r.started)
		}
	})

	// A stale offer is refused before any watcher stops and before anything is written.
	stale := func(t *testing.T, r *takeoverRig, offer string) {
		t.Helper()
		before := stateSnapshot(t, r.dir)
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--offer", offer)
		if code != 1 || r.killed != 0 || r.started != 0 {
			t.Fatalf("exit %d killed %d started %d (out %q err %q), want a refusal", code, r.killed, r.started, out, errOut)
		}
		if changed := stateChanges(before, stateSnapshot(t, r.dir)); len(changed) > 0 {
			t.Fatalf("a stale offer changed %v", changed)
		}
	}
	t.Run("a tampered offer is refused", func(t *testing.T) {
		r := newTakeoverRig(t)
		// One hex digit changes, so the offer keeps its shape and only its value is wrong.
		offer := []byte(listedOffer(t, r))
		if offer[0] == '0' {
			offer[0] = '1'
		} else {
			offer[0] = '0'
		}
		stale(t, r, string(offer))
	})
	t.Run("an offer for a session that changed its thread is refused", func(t *testing.T) {
		r := newTakeoverRig(t)
		offer := listedOffer(t, r)
		os.WriteFile(filepath.Join(r.dir, "sessions", "1", "harness-id"), []byte("thread-9\n"), 0600)
		stale(t, r, offer)
	})
	t.Run("an offer for a session that changed its group is refused", func(t *testing.T) {
		r := newTakeoverRig(t)
		offer := listedOffer(t, r)
		os.WriteFile(filepath.Join(r.dir, "sessions", "1", "group"), []byte("120363000000000099@g.us\n"), 0600)
		stale(t, r, offer)
	})
	t.Run("an offer for a session whose group walkie left since is refused", func(t *testing.T) {
		r := newTakeoverRig(t)
		offer := listedOffer(t, r)
		group := strings.TrimSpace(readSessionFile(t, r.dir, 1, "group"))
		statedir.WriteFile(filepath.Join(r.dir, "left-groups"), group+"\n")
		stale(t, r, offer)
	})
	t.Run("an offer whose owner came back is refused", func(t *testing.T) {
		r := newTakeoverRig(t)
		offer := listedOffer(t, r)
		t.Cleanup(holdThreadLock(t, r.oldHome, "thread-1"))
		stale(t, r, offer)
	})
	t.Run("an offer for a removed session is refused", func(t *testing.T) {
		r := newTakeoverRig(t)
		offer := listedOffer(t, r)
		r.endWatcher()
		os.RemoveAll(filepath.Join(r.dir, "sessions", "1"))
		stale(t, r, offer)
	})
	t.Run("an offer never moves a session that took the old number", func(t *testing.T) {
		r := newTakeoverRig(t)
		offer := listedOffer(t, r)
		r.endWatcher()
		os.RemoveAll(filepath.Join(r.dir, "sessions", "1"))
		// This thread now owns the new session 1, so a plain resume would only wake it.
		if code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Codex", "--harness-id", "thread-2", "--new"); code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("new session 1: exit %d (%q %q)", code, out, errOut)
		}
		stale(t, r, offer)
	})
}

// The pids of the harness process that started session 1 and of the one that takes it over.
// They sit far above any real pid, so only the fake process table knows them.
const oldOwnerPid, newOwnerPid, otherOwnerPid = 9000101, 9000201, 9000301

// harnessCommand is how each harness shows up in the process table.
func harnessCommand(harness string) string {
	return map[string]string{
		"Claude Code": "/Users/u/.local/bin/claude --dangerously-skip-permissions",
		"OMP":         "bun /opt/omp/bin/omp",
		"pi":          "node /opt/pi/bin/pi",
		"OpenCode":    "/opt/opencode/opencode.exe serve",
		"Agent":       "python3 agent.py",
		"Codex":       "codex --yolo",
	}[harness]
}

// harnessRig is session 1 of one harness, whose harness process has exited, with session 2
// of another harness that exited too. This test process now runs under a new process of the
// first harness. Watchers never really start: the detached start and the foreground exec are
// both written down.
type harnessRig struct {
	dir, harness string
	wa           *fakeWA
	procs        map[int]fakeProc
	old          fakeProc
	started      int
	execed       []string
	// openCode is what the OpenCode service says of each session id: live, gone, or anything
	// else for an answer nobody can read.
	openCode map[string]string
	// execErr is what the foreground watcher's exec returns.
	execErr error
}

// stubOpenCodeModel keeps a start off the network: an OpenCode start with no --model would
// otherwise ask the developer's own service for the model.
func stubOpenCodeModel(t *testing.T) {
	t.Helper()
	old := harnesskit.OpenCodeModelFor
	harnesskit.OpenCodeModelFor = func(string) (string, error) { return "", errors.New("stubbed in tests") }
	t.Cleanup(func() { harnesskit.OpenCodeModelFor = old })
}

func newHarnessRig(t *testing.T, harness string) *harnessRig {
	t.Helper()
	stubOpenCodeModel(t)
	// A real omp must never answer in a test. A rig that wants an answer sets its own.
	useFakeLease(t, "", errors.New("no omp in tests"))
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	// Claude's registry is an empty folder, so an old Claude session reads as stopped here.
	config := t.TempDir()
	os.MkdirAll(filepath.Join(config, "sessions"), 0700)
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	r := &harnessRig{dir: dir, harness: harness, wa: wa, procs: map[int]fakeProc{}, openCode: map[string]string{}}
	useFakeProcs(t, r.procs)
	oldState := harnesskit.OpenCodeSessionState
	harnesskit.OpenCodeSessionState = func(id string) (bool, string) {
		switch r.openCode[id] {
		case "live":
			return true, ""
		case "gone", "":
			return false, ""
		}
		return false, "cannot tell whether it stopped: the OpenCode service did not answer"
	}
	t.Cleanup(func() { harnesskit.OpenCodeSessionState = oldState })
	other := "Claude Code"
	if harness == other {
		other = "pi"
	}
	for _, s := range []struct {
		harness, id string
		pid         int
	}{{harness, "old-id", oldOwnerPid}, {other, "other-id", otherOwnerPid}} {
		r.runUnder(s.harness, s.pid)
		if code, out, errOut := runTestCLI(t, dir, "start", "--harness", s.harness, "--harness-id", s.id, "--new"); code != 0 {
			t.Fatalf("start %s: exit %d (%q %q)", s.harness, code, out, errOut)
		}
	}
	// Both old harness processes exit; this process now runs under the new one.
	r.old = r.procs[oldOwnerPid]
	delete(r.procs, oldOwnerPid)
	delete(r.procs, otherOwnerPid)
	r.runUnder(harness, newOwnerPid)
	oldCmd, oldExec := watching.DetachCmd, lifecycle.ResumeExec
	watching.DetachCmd = func(string, int) *exec.Cmd { r.started++; return exec.Command("true") }
	lifecycle.ResumeExec = func(argv []string) error {
		if r.execErr != nil {
			return r.execErr
		}
		r.execed = argv[1:]
		return nil
	}
	t.Cleanup(func() { watching.DetachCmd, lifecycle.ResumeExec = oldCmd, oldExec })
	return r
}

// runUnder makes this test process a child of a shell that a harness process started.
func (r *harnessRig) runUnder(harness string, pid int) {
	at := time.Date(2026, 10, 29, 8, 0, 0, 0, time.UTC).Add(time.Duration(pid%1000) * time.Minute)
	r.procs[os.Getpid()] = fakeProc{ppid: pid - 1, command: "/tmp/walkie.test", start: lstart(at)}
	r.procs[pid-1] = fakeProc{ppid: pid, command: "/bin/zsh -c walkie", start: lstart(at)}
	r.procs[pid] = fakeProc{ppid: 1, command: harnessCommand(harness), start: lstart(at)}
}

// addStopped gives the rig a second stopped session of its own harness, number 3, so a start
// lists both instead of taking session 1.
func (r *harnessRig) addStopped(t *testing.T) {
	t.Helper()
	r.runUnder(r.harness, 9000601)
	if code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", r.harness, "--harness-id", "old-2", "--new"); code != 0 || strings.TrimSpace(out) != "3" {
		t.Fatalf("second stopped session: exit %d (%q %q)", code, out, errOut)
	}
	delete(r.procs, 9000601)
	r.runUnder(r.harness, newOwnerPid)
}

// listOffer lists the rig's stopped sessions from a start and returns the offer for session 1.
func (r *harnessRig) listOffer(t *testing.T) string {
	t.Helper()
	r.addStopped(t)
	code, out, errOut := r.as(t, "start")
	offer := regexp.MustCompile(`(?m)^@1 .* offer ([0-9a-f]+)$`).FindStringSubmatch(out)
	if code != 3 || offer == nil {
		t.Fatalf("start: exit %d (out %q err %q), want a list with session 1", code, out, errOut)
	}
	return offer[1]
}

// as runs one walkie command as the new harness session.
func (r *harnessRig) as(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	return runTestCLI(t, r.dir, append(args, "--harness", r.harness, "--harness-id", "new-id")...)
}

// oldOwnerLive brings the old owner back: its process for most harnesses, its session in the
// OpenCode service for OpenCode.
func (r *harnessRig) oldOwnerLive() {
	if r.harness == "OpenCode" {
		r.openCode["old-id"] = "live"
		return
	}
	r.procs[oldOwnerPid] = r.old
}

// resumedCommand is how a harness shows up after it resumed a session by its id, empty for
// the generic Agent, which has no such command.
func resumedCommand(harness, id string) string {
	return map[string]string{
		"Claude Code": "/Users/u/.local/bin/claude --resume " + id,
		"OMP":         "bun /opt/omp/bin/omp --resume=" + id,
		"pi":          "node /opt/pi/bin/pi --session " + id,
	}[harness]
}

func (r *harnessRig) owner(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(readSessionFile(t, r.dir, 1, "harness-id"))
}

// A resume asks omp's lease only when other omp processes are the one thing in its way.
func TestResumeOMPAsksTheLease(t *testing.T) {
	const free, held = `{"held":[],"unknown":[]}`, `{"held":["old-id"],"unknown":[]}`
	otherOMP := fakeProc{ppid: 1, command: "bun /opt/omp/bin/omp --yolo"}
	cases := []struct {
		name   string
		extra  []fakeProc
		lease  string
		err    error
		refuse string // empty means the session moves
	}{
		{name: "free lease moves it past another omp", extra: []fakeProc{otherOMP}, lease: free},
		{name: "held lease keeps it", extra: []fakeProc{otherOMP}, lease: held, refuse: "is still alive"},
		{name: "a lease nobody can read keeps it", extra: []fakeProc{otherOMP}, err: errors.New("exit status 1"), refuse: "cannot tell whether"},
		{name: "a command line naming the id wins over a free lease", extra: []fakeProc{{ppid: 1, command: "bun /opt/omp/bin/omp --resume=old-id"}}, lease: free, refuse: "is still alive"},
		{name: "a live pi program keeps it with a free lease", extra: []fakeProc{{ppid: 1, command: "node /opt/pi/bin/pi"}}, lease: free, refuse: "cannot tell whether"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newHarnessRig(t, "OMP")
			useFakeLease(t, c.lease, c.err)
			for i, p := range c.extra {
				p.start = r.old.start
				r.procs[9000500+i] = p
			}
			before := r.owner(t)
			code, out, errOut := r.as(t, "resume", "1")
			if c.refuse == "" {
				if code != 0 || r.owner(t) != "new-id" {
					t.Fatalf("exit %d owner %q (out %q err %q), want the takeover", code, r.owner(t), out, errOut)
				}
				return
			}
			if code != 1 || !strings.Contains(errOut, c.refuse) || r.owner(t) != before {
				t.Fatalf("exit %d owner %q (out %q err %q), want a refusal saying %q", code, r.owner(t), out, errOut, c.refuse)
			}
		})
	}

	t.Run("harness pi never asks the lease", func(t *testing.T) {
		r := newHarnessRig(t, "pi")
		useFakeLease(t, free, nil)
		r.procs[9000510] = fakeProc{ppid: 1, command: "bun /opt/omp/bin/omp", start: r.old.start}
		if code, out, errOut := r.as(t, "resume", "1"); code != 1 || !strings.Contains(errOut, "cannot tell whether") {
			t.Fatalf("exit %d (out %q err %q), want cannot tell", code, out, errOut)
		}
	})

	t.Run("start still takes nothing on a free lease", func(t *testing.T) {
		r := newHarnessRig(t, "OMP")
		useFakeLease(t, free, nil)
		otherOMP.start = r.old.start
		r.procs[9000520] = otherOMP
		if code, out, errOut := r.as(t, "start"); code != 3 || !regexp.MustCompile(`(?m)^@1 .*cannot tell whether.* offer [0-9a-f]+$`).MatchString(out) || r.owner(t) != "old-id" {
			t.Fatalf("start: exit %d (out %q err %q), want session 1 listed as unknown", code, out, errOut)
		}
	})
}

// pi has no lease, so it must keep the refusal in whichever order ps lists the processes.
func TestIdRunningNamesPiNextToAnOmp(t *testing.T) {
	useFakeProcs(t, map[int]fakeProc{})
	omp := harnessrt.Process{PID: 9000530, PPID: 1, Command: "bun /opt/omp/bin/omp"}
	pi := harnessrt.Process{PID: 9000531, PPID: 1, Command: "node /opt/pi/bin/pi"}
	for _, list := range [][]harnessrt.Process{{omp, pi}, {pi, omp}} {
		harnessrt.OwnerProcesses = func() ([]harnessrt.Process, error) { return list, nil }
		if _, why := harnessrt.IdRunning("OMP", "old-id"); why != harnessrt.OtherProgramReason("pi") {
			t.Fatalf("harnessrt.IdRunning = %q, want the pi reason", why)
		}
	}
}

func TestSessionReuseSupportedHarnesses(t *testing.T) {
	for _, harness := range []string{"Claude Code", "OMP", "pi", "OpenCode", "Agent"} {
		t.Run(harness, func(t *testing.T) {
			t.Run("its only stopped session is taken back by start", func(t *testing.T) {
				r := newHarnessRig(t, harness)
				code, out, errOut := r.as(t, "start")
				if first, _, _ := strings.Cut(out, "\n"); code != 0 || first != "1" || r.owner(t) != "new-id" || !strings.Contains(out, "moved from") {
					t.Fatalf("start: exit %d owner %q (out %q err %q), want session 1 taken back", code, r.owner(t), out, errOut)
				}
				// The other harness's stopped session is never taken.
				if got := strings.TrimSpace(readSessionFile(t, r.dir, 2, "harness-id")); got != "other-id" {
					t.Fatalf("session 2 moved to %q", got)
				}
				if harness != "OpenCode" {
					var rec ownership.Record
					if err := json.Unmarshal([]byte(readSessionFile(t, r.dir, 1, "owner")), &rec); err != nil || rec.Pid != newOwnerPid {
						t.Fatalf("owner record %+v (%v), want pid %d", rec, err, newOwnerPid)
					}
				}
				// The agent runs its watcher next, so start itself starts none.
				if r.started != 0 || r.execed != nil {
					t.Fatalf("start ran %d detached watchers and exec %v", r.started, r.execed)
				}
			})

			t.Run("a listed stopped session is taken over with its offer", func(t *testing.T) {
				r := newHarnessRig(t, harness)
				store := delivery.NewStore(r.dir)
				for _, rec := range []delivery.Record{
					{Session: 1, Source: "item-a", Harness: harness, HarnessID: "old-id", Text: "done", State: delivery.AdmissionConfirmed, At: time.Now()},
					{Session: 1, Source: "item-u", Harness: harness, HarnessID: "old-id", Text: "maybe", State: delivery.AdmissionUncertain, Parked: true, At: time.Now()},
				} {
					if err := store.Save(rec); err != nil {
						t.Fatal(err)
					}
				}
				offer := r.listOffer(t)
				code, out, errOut := r.as(t, "resume", "1", "--offer", offer)
				if code != 0 || r.owner(t) != "new-id" || !strings.Contains(out, "moved from") {
					t.Fatalf("resume: exit %d owner %q (out %q err %q)", code, r.owner(t), out, errOut)
				}
				// OpenCode is checked in its service, so only the other harnesses keep a process.
				if harness != "OpenCode" {
					var rec ownership.Record
					if err := json.Unmarshal([]byte(readSessionFile(t, r.dir, 1, "owner")), &rec); err != nil || rec.Pid != newOwnerPid {
						t.Fatalf("owner record %+v (%v), want pid %d", rec, err, newOwnerPid)
					}
				}
				// Each harness gets back its own kind of watcher, and only one.
				if harness == "OpenCode" {
					if r.started != 1 || r.execed != nil {
						t.Fatalf("OpenCode: %d detached, exec %v, want one detached watcher", r.started, r.execed)
					}
				} else if r.started != 0 || strings.Join(r.execed, " ") != "watch 1 --resumed" {
					t.Fatalf("%s: %d detached, exec %v, want the foreground watcher", harness, r.started, r.execed)
				}
				for source, want := range map[string]delivery.Admission{"item-a": delivery.AdmissionConfirmed, "item-u": delivery.AdmissionUncertain} {
					if got, err := store.Load(1, source); err != nil || got.State != want {
						t.Fatalf("%s: %q (%v), want %q", source, got.State, err, want)
					}
				}
			})

			t.Run("a running old watcher is stopped first", func(t *testing.T) {
				r := newHarnessRig(t, harness)
				w := runOldWatcher(t, r.dir)
				if code, out, errOut := r.as(t, "resume", "1"); code != 0 || w.killed != 1 || r.owner(t) != "new-id" {
					t.Fatalf("exit %d killed %d owner %q (out %q err %q)", code, w.killed, r.owner(t), out, errOut)
				}
			})

			// Every refusal leaves the session exactly as it was.
			refused := func(t *testing.T, r *harnessRig, why string, args ...string) {
				t.Helper()
				before := stateSnapshot(t, r.dir)
				code, out, errOut := r.as(t, args...)
				if code != 1 || !strings.Contains(errOut, why) || r.started != 0 || r.execed != nil {
					t.Fatalf("%v: exit %d (out %q err %q), want a refusal saying %q", args, code, out, errOut, why)
				}
				if changed := stateChanges(before, stateSnapshot(t, r.dir)); len(changed) > 0 {
					t.Fatalf("a refusal changed %v", changed)
				}
			}
			// A session start may not take is listed with why, and start makes no session for it.
			noOffer := func(t *testing.T, r *harnessRig, why string) {
				t.Helper()
				code, out, errOut := r.as(t, "start")
				if code != 3 || !regexp.MustCompile(`(?m)^@1 .*`+why+`.* offer [0-9a-f]+$`).MatchString(out) || r.owner(t) != "old-id" {
					t.Fatalf("start: exit %d (out %q err %q), want session 1 listed saying %q", code, out, errOut, why)
				}
				if _, err := os.Stat(filepath.Join(r.dir, "sessions", "3")); err == nil {
					t.Fatal("a list made session 3")
				}
			}

			t.Run("a live owner keeps its session", func(t *testing.T) {
				r := newHarnessRig(t, harness)
				r.oldOwnerLive()
				refused(t, r, "is still alive", "resume", "1")
				noOffer(t, r, "is still alive")
			})

			t.Run("a padded copy of an id another session holds is never taken", func(t *testing.T) {
				r := newHarnessRig(t, harness)
				two := filepath.Join(r.dir, "sessions", "2")
				if err := os.MkdirAll(two, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(two, "harness-id"), []byte("new-id\n"), 0600); err != nil {
					t.Fatal(err)
				}
				before := stateSnapshot(t, r.dir)
				code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--harness", harness, "--harness-id", "new-id ")
				if code != 1 || !strings.Contains(errOut, "session #2 already holds") || r.started != 0 || r.execed != nil {
					t.Fatalf("exit %d (out %q err %q), want a refusal naming session #2", code, out, errOut)
				}
				if changed := stateChanges(before, stateSnapshot(t, r.dir)); len(changed) > 0 {
					t.Fatalf("a refusal changed %v", changed)
				}
			})

			t.Run("a session resumed under its id in a new process keeps its session", func(t *testing.T) {
				command := resumedCommand(harness, "old-id")
				if command == "" {
					t.Skip("this harness has no command that resumes a session by id")
				}
				r := newHarnessRig(t, harness)
				r.procs[9000401] = fakeProc{ppid: 1, command: command, start: r.old.start}
				refused(t, r, "is still alive", "resume", "1")
				noOffer(t, r, "is still alive")
			})

			t.Run("another omp or pi process makes the owner unknown", func(t *testing.T) {
				if harness != "OMP" && harness != "pi" {
					t.Skip("only omp and pi switch sessions inside a process with nothing that lists them")
				}
				// Any of these may have moved to the old session with /resume, whatever its command
				// line says.
				program := harnessCommand(harness)
				for _, extra := range []string{"", " -c", " -r", " --session old-i", " --session other-full-id", " --resume=other-full-id"} {
					name := "no flags"
					if extra != "" {
						name = strings.TrimSpace(extra)
					}
					t.Run(name, func(t *testing.T) {
						r := newHarnessRig(t, harness)
						r.procs[9000402] = fakeProc{ppid: 1, command: program + extra, start: r.old.start}
						refused(t, r, "cannot tell whether", "resume", "1")
						noOffer(t, r, "cannot tell whether")
					})
				}
			})

			t.Run("the caller's own resumed process does not block it", func(t *testing.T) {
				own := map[string]string{
					"OMP": "bun /opt/omp/bin/omp --resume=new-id",
					"pi":  "node /opt/pi/bin/pi --session new-id",
				}[harness]
				if own == "" {
					t.Skip("only omp and pi treat other processes as unknown")
				}
				r := newHarnessRig(t, harness)
				p := r.procs[newOwnerPid]
				p.command = own
				r.procs[newOwnerPid] = p
				if code, out, errOut := r.as(t, "resume", "1"); code != 0 || r.owner(t) != "new-id" {
					t.Fatalf("exit %d owner %q (out %q err %q), want the takeover", code, r.owner(t), out, errOut)
				}
			})

			t.Run("a prompt that mentions a fork flag does not hide a live owner", func(t *testing.T) {
				live := map[string][]string{
					"Claude Code": {
						`/Users/u/.local/bin/claude --resume old-id add a --fork-session flag`,
						// A flag with no value, or with its value after =, never eats the prompt.
						`/Users/u/.local/bin/claude --resume old-id --verbose add --fork-session flag`,
						`/Users/u/.local/bin/claude --resume=old-id add --fork-session flag`,
						`/Users/u/.local/bin/claude -r old-id -p add --fork-session flag`,
					},
					"pi": {`node /opt/pi/bin/pi --session old-id add a --fork flag`},
				}[harness]
				if live == nil {
					t.Skip("this harness has no fork flag")
				}
				for _, command := range live {
					// The name is the command line with each path cut to its last part.
					words := strings.Fields(command)
					for i, word := range words {
						words[i] = filepath.Base(word)
					}
					t.Run(strings.Join(words, " "), func(t *testing.T) {
						r := newHarnessRig(t, harness)
						r.procs[9000403] = fakeProc{ppid: 1, command: command, start: r.old.start}
						refused(t, r, "is still alive", "resume", "1")
					})
				}
			})

			t.Run("a child of the caller that resumes the old id keeps it alive", func(t *testing.T) {
				child := resumedCommand(harness, "old-id")
				if child == "" {
					t.Skip("this harness has no command that resumes a session by id")
				}
				r := newHarnessRig(t, harness)
				r.procs[9000406] = fakeProc{ppid: newOwnerPid, command: child, start: r.old.start}
				refused(t, r, "is still alive", "resume", "1")
			})

			t.Run("a fork of the old session is not its owner", func(t *testing.T) {
				fork := map[string]string{
					"Claude Code": "/Users/u/.local/bin/claude --resume old-id --fork-session",
					"pi":          "node /opt/pi/bin/pi --fork old-id",
				}[harness]
				if fork == "" {
					t.Skip("this harness has no fork command")
				}
				r := newHarnessRig(t, harness)
				p := r.procs[newOwnerPid]
				p.command = fork
				r.procs[newOwnerPid] = p
				if code, out, errOut := r.as(t, "resume", "1"); code != 0 || r.owner(t) != "new-id" {
					t.Fatalf("exit %d owner %q (out %q err %q), want the fork to take the session over", code, r.owner(t), out, errOut)
				}
			})

			t.Run("a Claude fork running elsewhere is not the old owner", func(t *testing.T) {
				if harness != "Claude Code" {
					t.Skip("only Claude Code forks a session by a flag")
				}
				for _, fork := range []string{
					"/Users/u/.local/bin/claude --resume old-id --fork-session",
					"node /opt/homebrew/bin/claude --resume old-id --fork-session",
					"/Users/u/.local/bin/claude -r old-id --model opus --fork-session",
				} {
					r := newHarnessRig(t, harness)
					r.procs[9000404] = fakeProc{ppid: 1, command: fork, start: r.old.start}
					if code, out, errOut := r.as(t, "resume", "1"); code != 0 || r.owner(t) != "new-id" {
						t.Fatalf("%s: exit %d owner %q (out %q err %q), want the takeover", fork, code, r.owner(t), out, errOut)
					}
				}
			})

			t.Run("a child of the caller's own process does not make the owner unknown", func(t *testing.T) {
				child := map[string]string{
					"OMP": "/opt/omp/bin/omp __omp_worker_embed",
					"pi":  "node /opt/pi/bin/pi --mode rpc",
				}[harness]
				if child == "" {
					t.Skip("only omp and pi treat other processes as unknown")
				}
				r := newHarnessRig(t, harness)
				r.procs[9000405] = fakeProc{ppid: newOwnerPid, command: child, start: r.old.start}
				if code, out, errOut := r.as(t, "resume", "1"); code != 0 || r.owner(t) != "new-id" {
					t.Fatalf("exit %d owner %q (out %q err %q), want the takeover", code, r.owner(t), out, errOut)
				}
			})

			t.Run("the owner that runs walkie again is the owner on record", func(t *testing.T) {
				if harness == "OpenCode" {
					t.Skip("OpenCode is checked in its service, not by process")
				}
				r := newHarnessRig(t, harness)
				// The old session came back in a new process and asked which session it watches.
				r.runUnder(harness, 9000501)
				if code, out, errOut := runTestCLI(t, r.dir, "watch-target", "--harness-id", "old-id"); code != 0 {
					t.Fatalf("watch-target: exit %d (%q %q)", code, out, errOut)
				}
				r.runUnder(harness, newOwnerPid)
				refused(t, r, "is still alive", "resume", "1")
				// A resume by its own id records it the same way.
				r = newHarnessRig(t, harness)
				r.runUnder(harness, 9000501)
				if code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--harness", harness, "--harness-id", "old-id"); code != 0 {
					t.Fatalf("own resume: exit %d (%q %q)", code, out, errOut)
				}
				r.runUnder(harness, newOwnerPid)
				r.execed = nil
				refused(t, r, "is still alive", "resume", "1")
			})

			t.Run("a caller whose own process cannot be found takes nothing over", func(t *testing.T) {
				if harness == "OpenCode" {
					t.Skip("OpenCode names its session from the plugin, not by process")
				}
				r := newHarnessRig(t, harness)
				offer := r.listOffer(t)
				delete(r.procs, newOwnerPid)
				refused(t, r, "cannot find", "resume", "1", "--offer", offer)
				refused(t, r, "cannot find", "resume", "1")
			})

			t.Run("a watcher that cannot start after a move says where the session is", func(t *testing.T) {
				r := newHarnessRig(t, harness)
				r.execErr = errors.New("exec refused")
				watching.DetachCmd = func(string, int) *exec.Cmd { return exec.Command(filepath.Join(r.dir, "no-such-binary")) }
				code, _, errOut := r.as(t, "resume", "1")
				if code == 0 || !strings.Contains(errOut, "bound to this session now") || !strings.Contains(errOut, "stays paused") {
					t.Fatalf("exit %d (%q), want the failure and where the session is", code, errOut)
				}
				if r.owner(t) != "new-id" {
					t.Fatalf("owner %q, want new-id", r.owner(t))
				}
			})

			t.Run("an owner nobody can check keeps its session", func(t *testing.T) {
				r := newHarnessRig(t, harness)
				os.Remove(filepath.Join(r.dir, "sessions", "1", "owner"))
				// An old Claude session falls back to Claude's registry, so that must be gone too,
				// and the OpenCode service gives no answer.
				t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
				r.openCode["old-id"] = "unknown"
				refused(t, r, "cannot tell whether", "resume", "1")
				noOffer(t, r, "cannot tell whether")
			})

			t.Run("a stale offer moves nothing", func(t *testing.T) {
				r := newHarnessRig(t, harness)
				offer := r.listOffer(t)
				// Another owner, stopped too, took the session meanwhile.
				os.WriteFile(filepath.Join(r.dir, "sessions", "1", "harness-id"), []byte("other-old\n"), 0600)
				refused(t, r, "not the session that was offered", "resume", "1", "--offer", offer)
			})

			t.Run("an offer whose owner record changed moves nothing", func(t *testing.T) {
				if harness == "OpenCode" {
					t.Skip("OpenCode keeps no owner record")
				}
				r := newHarnessRig(t, harness)
				offer := r.listOffer(t)
				// Another process, stopped too, owns the same id now.
				if err := os.WriteFile(filepath.Join(r.dir, "sessions", "1", "owner"), []byte(`{"pid":9000999,"start":1}`+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
				refused(t, r, "not the session that was offered", "resume", "1", "--offer", offer)
			})

			t.Run("a second takeover at the same time is refused", func(t *testing.T) {
				r := newHarnessRig(t, harness)
				f, err := os.OpenFile(filepath.Join(r.dir, "sessions", "1", "takeover.lock"), os.O_CREATE|os.O_RDWR, 0600)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
				refused(t, r, "another resume", "resume", "1")
			})

			t.Run("declining makes one new session", func(t *testing.T) {
				r := newHarnessRig(t, harness)
				if code, out, errOut := r.as(t, "start", "--new"); code != 0 || strings.TrimSpace(out) != "3" || r.owner(t) != "old-id" {
					t.Fatalf("start --new: exit %d owner %q (out %q err %q)", code, r.owner(t), out, errOut)
				}
			})
		})
	}

	t.Run("a Claude session Claude still lists keeps it, owner record or not", func(t *testing.T) {
		r := newHarnessRig(t, "Claude Code")
		// claude --continue resumed it in a process whose command line names no id.
		r.procs[9000601] = fakeProc{ppid: 1, command: "claude --continue", start: r.old.start}
		at, _ := time.ParseInLocation("Mon Jan _2 15:04:05 2006", r.old.start, time.Local)
		entry, _ := json.Marshal(map[string]any{"pid": 9000601, "sessionId": "old-id", "procStart": at.UTC().Format("Mon Jan _2 15:04:05 2006")})
		os.WriteFile(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions", "9000601.json"), entry, 0600)
		if code, _, errOut := r.as(t, "resume", "1"); code != 1 || !strings.Contains(errOut, "is still alive") {
			t.Fatalf("exit %d (%q), want the live owner kept", code, errOut)
		}
	})

	t.Run("a session that names no owner resumes as before", func(t *testing.T) {
		r := newHarnessRig(t, "Claude Code")
		os.Remove(filepath.Join(r.dir, "sessions", "1", "harness-id"))
		code, out, errOut := r.as(t, "resume", "1")
		if code != 0 || strings.Contains(out, "moved from") || r.owner(t) != "" {
			t.Fatalf("exit %d owner %q (out %q err %q), want a plain resume", code, r.owner(t), out, errOut)
		}
	})

	t.Run("an old Claude session follows Claude's registry", func(t *testing.T) {
		r := newHarnessRig(t, "Claude Code")
		// Started by an older walkie: no owner record, an idle watcher that ended.
		d := filepath.Join(r.dir, "sessions", "1")
		os.Remove(filepath.Join(d, "owner"))
		os.WriteFile(filepath.Join(d, "idle"), nil, 0600)
		// Claude lists its live sessions; while the old one is listed and running, it is kept.
		registry := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions")
		r.procs[oldOwnerPid] = r.old
		at, _ := time.ParseInLocation("Mon Jan _2 15:04:05 2006", r.old.start, time.Local)
		entry, _ := json.Marshal(map[string]any{"pid": oldOwnerPid, "sessionId": "old-id", "procStart": at.UTC().Format("Mon Jan _2 15:04:05 2006")})
		os.WriteFile(filepath.Join(registry, strconv.Itoa(oldOwnerPid)+".json"), entry, 0600)
		if code, _, errOut := r.as(t, "resume", "1"); code != 1 || !strings.Contains(errOut, "is still alive") {
			t.Fatalf("a listed live owner: exit %d (%q), want a refusal", code, errOut)
		}
		// Once Claude has exited, its entry is gone and the session moves.
		delete(r.procs, oldOwnerPid)
		os.Remove(filepath.Join(registry, strconv.Itoa(oldOwnerPid)+".json"))
		if code, out, errOut := r.as(t, "resume", "1"); code != 0 || r.owner(t) != "new-id" {
			t.Fatalf("an exited owner: exit %d owner %q (out %q err %q)", code, r.owner(t), out, errOut)
		}
	})
}

// fakeStopKiller makes stop see this test's waiter as session 1's watcher, and counts kills
// instead of sending them.
func fakeStopKiller(t *testing.T) *atomic.Int32 {
	t.Helper()
	kills := &atomic.Int32{}
	old := platform.PIDKillerFor
	platform.PIDKillerFor = func() platform.PIDKiller {
		return platform.PIDKiller{
			Command: func(int) string { return "walkie watch 1" },
			Kill:    func(int) error { kills.Add(1); return nil },
		}
	}
	t.Cleanup(func() { platform.PIDKillerFor = old })
	return kills
}

func TestStopKeepsAPausedModeWatcher(t *testing.T) {
	t.Run("Claude Code watcher pauses instead of dying", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		r.run(t)
		kills := fakeStopKiller(t)
		code, out, errOut := runTestCLI(t, r.dir, "stop", "1")
		want := fmt.Sprintf("session #1: watcher %d paused", os.Getpid())
		if code != 0 || strings.TrimSpace(out) != want {
			t.Fatalf("stop: exit %d, out %q (err %q), want %q", code, out, errOut, want)
		}
		if kills.Load() != 0 {
			t.Fatal("stop killed a watcher that should pause")
		}
		r.paused(t)
		if pid := statedir.ReadPID(r.path("watch.pid")); pid != os.Getpid() {
			t.Fatalf("watch.pid = %d after stop, want the waiter %d", pid, os.Getpid())
		}
	})
	t.Run("stop all pauses it too", func(t *testing.T) {
		r := newPausedWatchRig(t, "pi")
		r.run(t)
		kills := fakeStopKiller(t)
		if code, out, errOut := runTestCLI(t, r.dir, "stop", "all"); code != 0 || !strings.Contains(out, "paused") {
			t.Fatalf("stop all: exit %d, out %q (err %q)", code, out, errOut)
		}
		if kills.Load() != 0 {
			t.Fatal("stop all killed a watcher that should pause")
		}
		r.paused(t)
	})
	t.Run("close still ends a paused waiter", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		r.run(t)
		r.pause(t)
		kills := r.killEnds(t)
		if code, out, errOut := runTestCLI(t, r.dir, "close", "1"); code != 0 || kills.Load() != 1 {
			t.Fatalf("close: exit %d, kills %d (%q %q), want the waiter killed", code, kills.Load(), out, errOut)
		}
	})
	t.Run("an OpenCode watcher is still killed", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		statedir.WriteFile(r.path("harness"), "OpenCode\n")
		statedir.WriteFile(r.path("watch.pid"), strconv.Itoa(os.Getpid())+"\n")
		kills := fakeStopKiller(t)
		code, out, _ := runTestCLI(t, r.dir, "stop", "1")
		if code != 0 || !strings.Contains(out, "stopped") || kills.Load() != 1 {
			t.Fatalf("stop: exit %d, out %q, kills %d, want the watcher killed", code, out, kills.Load())
		}
	})
	t.Run("no live watcher reads as today", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		code, out, _ := runTestCLI(t, r.dir, "stop", "1")
		if code != 0 || strings.TrimSpace(out) != "session #1: no watcher running" {
			t.Fatalf("stop: exit %d, out %q, want no watcher running", code, out)
		}
	})
}

func TestPausedWaiterIsReservedAndNotWatching(t *testing.T) {
	r := newPausedWatchRig(t, "Claude Code")
	r.run(t)
	r.pause(t)
	// An idle pause has only the idle mark, which used to free the number after six hours.
	statedir.WriteFile(r.path("idle"), "")
	os.Remove(r.path("stop"))
	statedir.WriteFile(r.path("seen"), strconv.FormatInt(time.Now().Add(-7*time.Hour).Unix(), 10)+"\n")
	r.stillRunning(t)
	if !lifecycle.Reserved(&r.c.Env, 1) {
		t.Fatal("an idle-paused session with a live waiter is not reserved")
	}
	code, out, _ := runTestCLI(t, r.dir, "ls")
	if code != 0 || !strings.Contains(out, "@1 ·") || !strings.Contains(out, "· paused · waiting resume · watching no") {
		t.Fatalf("ls: exit %d, out %q, want the waiter shown as paused and not watching", code, out)
	}
	if got := watching.WatchedSessions(&r.c.Env); len(got) != 0 {
		t.Fatalf("WatchedSessions = %v, want a waiter not counted for sleep", got)
	}
	// A new start must not take the number while the waiter lives.
	if code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Claude Code", "--harness-id", "other-id", "--new"); code != 0 {
		t.Fatalf("start: exit %d (%q %q)", code, out, errOut)
	}
	if got := strings.TrimSpace(statedir.SessionFile(r.c.SessionDir(1), "harness-id")); got != "own-id" {
		t.Fatalf("session 1 now belongs to %q, want the waiter's own-id kept", got)
	}
}

// noResumeExec stops resume from turning the test into a watcher, and records each try.
func noResumeExec(t *testing.T) *atomic.Int32 {
	t.Helper()
	execs := &atomic.Int32{}
	old := lifecycle.ResumeExec
	lifecycle.ResumeExec = func([]string) error { execs.Add(1); return nil }
	t.Cleanup(func() { lifecycle.ResumeExec = old })
	return execs
}

func TestResumePausedWaiterTakesOver(t *testing.T) {
	for _, mark := range []string{"stop", "idle"} {
		t.Run(mark, func(t *testing.T) {
			r := newPausedWatchRig(t, "Claude Code")
			execs := noResumeExec(t)
			r.run(t)
			r.pause(t)
			if mark == "idle" {
				statedir.WriteFile(r.path("idle"), "")
				os.Remove(r.path("stop"))
			}
			code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--harness", "Claude Code", "--harness-id", "own-id", "--model", "Opus 5.5")
			if code != 0 || strings.TrimSpace(out) != "session #1: the paused watcher took over" {
				t.Fatalf("resume: exit %d, out %q (err %q), want the took-over line", code, out, errOut)
			}
			// The waiter keeps running, but the model the agent gave still counts.
			if got := strings.TrimSpace(readSessionFile(t, r.dir, 1, "model")); got != "Opus 5.5" {
				t.Fatalf("model %q, want the --model value", got)
			}
			if execs.Load() != 0 {
				t.Fatal("resume started a second watcher next to the waiter")
			}
			for _, m := range []string{"stop", "idle"} {
				if _, err := os.Stat(r.path(m)); err == nil {
					t.Fatalf("resume left the %s mark", m)
				}
			}
			waitFor(t, "the waiter to watch again", func() bool { return r.leased() && !clienv.PauseHeld(&r.c.Env, 1) })
		})
	}
}

// Another harness that only wakes a paused owner moves nothing, so its model is no claim about
// the agent that still runs the session.
func TestResumeFromAnotherHarnessKeepsTheOwnersModel(t *testing.T) {
	r := newPausedWatchRig(t, "Claude Code")
	noResumeExec(t)
	r.run(t)
	r.pause(t)
	statedir.WriteFile(r.path("model"), "Opus 5.5 · medium\n")
	code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--harness", "OMP", "--harness-id", "someone-else", "--model", "gpt-omp · high")
	if got := strings.TrimSpace(readSessionFile(t, r.dir, 1, "model")); got != "Opus 5.5 · medium" {
		t.Fatalf("model %q after a resume from OMP (exit %d, out %q, err %q), want the owner's model kept", got, code, out, errOut)
	}
}

func TestResumePausedWaiterKeepsOwnerChecks(t *testing.T) {
	t.Run("another live session of the harness is refused", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		execs := noResumeExec(t)
		// A second session of the same harness is a different process, so this caller runs under
		// one of its own while the recorded owner still lives.
		at := time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)
		useFakeProcs(t, map[int]fakeProc{
			os.Getpid():    {ppid: 9000601, command: "/tmp/walkie.test", start: lstart(at)},
			9000601:        {ppid: 9000602, command: "/bin/zsh -c walkie resume 1", start: lstart(at)},
			9000602:        {ppid: 1, command: harnessCommand("Claude Code"), start: lstart(at)},
			pausedOwnerPid: {ppid: 1, command: harnessCommand("Claude Code"), start: lstart(at)},
		})
		r.run(t)
		r.pause(t)
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--harness", "Claude Code", "--harness-id", "other-id")
		if code != 1 || !strings.Contains(errOut, "is still alive") || strings.Contains(out, "took over") {
			t.Fatalf("resume: exit %d, out %q, err %q, want the alive-owner refusal", code, out, errOut)
		}
		if execs.Load() != 0 || !clienv.Paused(&r.c.Env, 1) {
			t.Fatal("a refused resume changed the session")
		}
	})
	t.Run("no waiter resumes as today", func(t *testing.T) {
		r := newPausedWatchRig(t, "Claude Code")
		execs := noResumeExec(t)
		statedir.WriteFile(r.path("stop"), "")
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--harness", "Claude Code", "--harness-id", "own-id")
		if code != 0 || strings.Contains(out, "took over") || execs.Load() != 1 {
			t.Fatalf("resume: exit %d, out %q, err %q, execs %d, want the usual watcher start", code, out, errOut, execs.Load())
		}
	})
}

func TestStopEndsADetachedClaudeWatcher(t *testing.T) {
	r := newPausedWatchRig(t, "Claude Code")
	statedir.WriteFile(r.path("watch.pid"), strconv.Itoa(os.Getpid())+"\n")
	kills := &atomic.Int32{}
	old := platform.PIDKillerFor
	platform.PIDKillerFor = func() platform.PIDKiller {
		return platform.PIDKiller{
			Command: func(int) string { return "walkie watch 1 --detach-child" },
			Kill:    func(int) error { kills.Add(1); return nil },
		}
	}
	t.Cleanup(func() { platform.PIDKillerFor = old })
	code, out, _ := runTestCLI(t, r.dir, "stop", "1")
	if code != 0 || strings.Contains(out, "paused") || kills.Load() != 1 {
		t.Fatalf("stop: exit %d, out %q, kills %d, want a detached watcher stopped as before", code, out, kills.Load())
	}
}

// pinBranch names the branch the test repo is on, so the expected pin does not depend on what
// the machine's git calls its first branch.
func pinBranch(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "rev-parse", "--abbrev-ref", "HEAD").Output()
	if err != nil {
		t.Fatalf("git branch: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func TestStartPinsTheIntro(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "skills")
	t.Setenv("WALKIE_HARNESS", "OMP")

	code, out, errOut := runTestCLI(t, dir, "start", "--model", "beam-free · max")
	if code != 0 {
		t.Fatalf("start: exit %d (out %q err %q)", code, out, errOut)
	}
	if n := strings.TrimSpace(out); n != "1" {
		t.Fatalf("start printed %q, want the number alone", out)
	}
	group := strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
	// The pin carries the name word start saved, so the user can tell sessions apart by name.
	name := strings.TrimSpace(readSessionFile(t, dir, 1, "name"))
	if name == "" {
		t.Fatal("start saved no name word")
	}
	want := launcher.PinText(1, name, "OMP", "skills", "unknown", pinDirHere(t), pinBranch(t), "beam-free · max")
	if len(wa.sent) != 2 || wa.sent[0] != "text "+group+" "+want || !strings.HasPrefix(wa.sent[1], "pin "+group+" ") {
		t.Fatalf("start sent %q, want one pin body and its pin", wa.sent)
	}
	// The sent pin is checked on its own words too, so a wrong launcher.PinText cannot pass by itself.
	for _, line := range []string{"- *Session ID:* #1 " + name + "\n", "- *Model:* beam-free\n", "- *Dir:* ", "Send `?` for status, `/resume` to wake a paused session, or `/help` for every command."} {
		if !strings.Contains(wa.sent[0], line) {
			t.Fatalf("the sent pin %q lacks %q", wa.sent[0], line)
		}
	}
}

func TestStartRefusesABadModelValue(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "skills")

	for _, value := range []string{"", "   ", "a\nb", "a\tb", "a\u2028b"} {
		code, out, errOut := runTestCLI(t, dir, "start", "--model", value)
		if code != 2 || !strings.Contains(errOut, "usage: walkie start [--harness <name>] [--harness-id <id>] [--model <model>]") {
			t.Fatalf("model %q: exit %d (out %q err %q), want a usage error naming --model", value, code, out, errOut)
		}
	}
	if len(wa.sent) != 0 {
		t.Fatalf("a refused model sent %q", wa.sent)
	}
	if entries, err := os.ReadDir(filepath.Join(dir, "sessions")); err == nil && len(entries) != 0 {
		t.Fatalf("a refused model made %d session folders", len(entries))
	}
}

func TestStartResolvesTheOpenCodeModel(t *testing.T) {
	old := harnesskit.OpenCodeModelFor
	t.Cleanup(func() { harnesskit.OpenCodeModelFor = old })

	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "skills")

	harnesskit.OpenCodeModelFor = func(id string) (string, error) {
		if id != "ses_abc123" {
			t.Fatalf("asked for session %q", id)
		}
		return "beam-free · max", nil
	}
	if code, out, errOut := runTestCLI(t, dir, "start", "--harness", "OpenCode", "--harness-id", "ses_abc123", "--new"); code != 0 {
		t.Fatalf("start: exit %d (out %q err %q)", code, out, errOut)
	}
	group := strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
	want := launcher.PinText(1, strings.TrimSpace(readSessionFile(t, dir, 1, "name")), "OpenCode", "skills", "unknown", pinDirHere(t), pinBranch(t), "beam-free · max")
	if len(wa.sent) != 2 || wa.sent[0] != "text "+group+" "+want {
		t.Fatalf("OpenCode start sent %q, want %q", wa.sent, want)
	}

	harnesskit.OpenCodeModelFor = func(string) (string, error) { return "", errors.New("no service") }
	if code, out, errOut := runTestCLI(t, dir, "start", "--harness", "OpenCode", "--harness-id", "ses_def456", "--new"); code != 0 {
		t.Fatalf("start without a model: exit %d (out %q err %q)", code, out, errOut)
	}
	group = strings.TrimSpace(readSessionFile(t, dir, 2, "group"))
	want = launcher.PinText(2, strings.TrimSpace(readSessionFile(t, dir, 2, "name")), "OpenCode", "skills", "unknown", pinDirHere(t), pinBranch(t), "unknown")
	if len(wa.sent) != 4 || wa.sent[2] != "text "+group+" "+want {
		t.Fatalf("fallback start sent %q, want %q", wa.sent[2:], want)
	}
}

// A resume whose watcher never starts leaves a pause mark even on a session that had none, so a
// stamp written before the failure can never read as a running watcher.
func TestAResumeThatNeverStartsPausesAnUnmarkedSession(t *testing.T) {
	dir := pausedSessionNoDaemon(t)
	d := filepath.Join(dir, "sessions", "1")
	os.Remove(filepath.Join(d, "stop"))
	old := lifecycle.ResumeExec
	lifecycle.ResumeExec = func([]string) error { return errors.New("exec refused") }
	t.Cleanup(func() { lifecycle.ResumeExec = old })
	if code, _, errOut := runTestCLI(t, dir, "resume", "1"); code != 1 {
		t.Fatalf("resume: exit %d (%q), want 1", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(d, "stop")); err != nil {
		t.Fatal("a resume that never started left the session looking live")
	}
}

// A detach the watcher refuses changes nothing: the session had no mark, and the command the
// refusal names must work next.
func TestARefusedDetachLeavesAnUnmarkedSessionAlone(t *testing.T) {
	dir := pausedSessionNoDaemon(t)
	d := filepath.Join(dir, "sessions", "1")
	os.Remove(filepath.Join(d, "stop"))
	code, _, errOut := runTestCLI(t, dir, "resume", "1", "--detach")
	if code != 2 || !strings.Contains(errOut, "reads the printed reply") {
		t.Fatalf("resume --detach: exit %d (%q), want the detach refusal", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(d, "stop")); err == nil {
		t.Fatal("a refused detach paused the session")
	}
}

func TestWriteFileNeverEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lease")
	old := strings.Repeat("A", 1<<16)
	next := strings.Repeat("B", 1<<16)
	if err := statedir.WriteFile(path, old); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			data := old
			if i%2 == 0 {
				data = next
			}
			if err := statedir.WriteFile(path, data); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	defer func() { close(stop); wg.Wait() }()
	// A plain write leaves the file short in many of these reads, so 1000 still catch it.
	// 3000 ran over the 2 s test limit on a busy CI runner.
	for i := 0; i < 1000; i++ {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
		if string(got) != old && string(got) != next {
			t.Fatalf("read %d saw %d bytes, want the whole old or the whole new content", i, len(got))
		}
	}
}

func TestWriteFileKeepsMode0600AndLeavesNoTempFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state")
	// An old file with a loose mode must come out 0600 after a rewrite.
	if err := os.WriteFile(path, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := statedir.WriteFile(path, "new"); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0600 {
		t.Fatalf("mode %v, want 0600", st.Mode().Perm())
	}
	if got, _ := os.ReadFile(path); string(got) != "new" {
		t.Fatalf("content %q, want new", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("folder holds %d entries, want only the state file", len(entries))
	}
}

func TestWriteFileFailsInAMissingFolder(t *testing.T) {
	if err := statedir.WriteFile(filepath.Join(t.TempDir(), "gone", "state"), "x"); err == nil {
		t.Fatal("a write into a missing folder should fail")
	}
}

func TestAppendLineKeepsOtherWriters(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sent-ids")
	const rounds = 300
	// The daemon adds its lines with O_APPEND while the command adds its own.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			if err := delivery.RegisterSent(dir, "D"+strconv.Itoa(i)); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for i := 0; i < rounds; i++ {
		if err := statedir.AppendLine(path, "C"+strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	lines := strings.Fields(statedir.SessionFile(dir, "sent-ids"))
	if len(lines) != 2*rounds {
		t.Fatalf("file holds %d lines, want %d: a line from one writer was lost", len(lines), 2*rounds)
	}
}

func TestAppendLineNewlineOnlyWhenMissing(t *testing.T) {
	dir := t.TempDir()
	cases := []struct{ name, start, want string }{
		{"missing file", "", "X\n"},
		{"ends with newline", "A\n", "A\nX\n"},
		{"no final newline", "A", "A\nX\n"},
	}
	for _, c := range cases {
		path := filepath.Join(dir, strings.ReplaceAll(c.name, " ", "-"))
		if c.name != "missing file" {
			if err := os.WriteFile(path, []byte(c.start), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := statedir.AppendLine(path, "X"); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got, _ := os.ReadFile(path); string(got) != c.want {
			t.Fatalf("%s: file is %q, want %q", c.name, got, c.want)
		}
		if st, _ := os.Stat(path); st.Mode().Perm() != 0600 {
			t.Fatalf("%s: mode %v, want 0600", c.name, st.Mode().Perm())
		}
	}
}

// orphanIDs reads the ids in orphan-groups, or none when the file is missing.
func orphanIDs(dir string) []string {
	data, _ := os.ReadFile(filepath.Join(dir, "orphan-groups"))
	return strings.Fields(string(data))
}

// leaveWatch is a daemon that only answers park, the request lifecycle.FreeDead sends. At the moment it arrives it notes
// whether the session folder was already moved and what orphan-groups held, which is the same
// state a crash right after the rename would leave behind.
type leaveWatch struct {
	movedAway  bool
	orphansNow []string
	leaves     int
}

func serveLeaveOnly(t *testing.T, dir, session string, ok bool) *leaveWatch {
	t.Helper()
	ln, err := net.Listen("unix", filepath.Join(dir, "meow.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	seen := &leaveWatch{}
	var mu sync.Mutex
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			var req wire.Request
			if json.NewDecoder(conn).Decode(&req) == nil && req.Cmd == "park" {
				mu.Lock()
				seen.leaves++
				_, statErr := os.Stat(session)
				seen.movedAway = os.IsNotExist(statErr)
				seen.orphansNow = orphanIDs(dir)
				mu.Unlock()
				json.NewEncoder(conn).Encode(daemonapi.Response{OK: ok})
			}
			conn.Close()
		}
	}()
	return seen
}

func TestFreeDeadRecordsGroupBeforeRename(t *testing.T) {
	const gid = "dead-three@g.us"
	newDead := func(t *testing.T, group string) (dir, session string) {
		dir = t.TempDir()
		session = filepath.Join(dir, "sessions", "3")
		if err := os.MkdirAll(session, 0700); err != nil {
			t.Fatal(err)
		}
		if group != "" {
			os.WriteFile(filepath.Join(session, "group"), []byte(group+"\n"), 0600)
		}
		return dir, session
	}

	t.Run("after the rename and before the leave the id is in orphan-groups", func(t *testing.T) {
		dir, session := newDead(t, gid)
		seen := serveLeaveOnly(t, dir, session, true)
		if err := lifecycle.FreeDead(&newCLI(dir).Env, context.Background(), 3); err != nil {
			t.Fatal(err)
		}
		if seen.leaves != 1 || !seen.movedAway {
			t.Fatalf("leaves %d, folder moved %v", seen.leaves, seen.movedAway)
		}
		if len(seen.orphansNow) != 1 || seen.orphansNow[0] != gid {
			t.Fatalf("orphan-groups at the leave = %v, want [%s]", seen.orphansNow, gid)
		}
	})

	t.Run("a good leave takes the id out again", func(t *testing.T) {
		dir, session := newDead(t, gid)
		serveLeaveOnly(t, dir, session, true)
		if err := lifecycle.FreeDead(&newCLI(dir).Env, context.Background(), 3); err != nil {
			t.Fatal(err)
		}
		if got := orphanIDs(dir); len(got) != 0 {
			t.Fatalf("orphan-groups after a good leave = %v", got)
		}
	})

	t.Run("a refused leave keeps the id once", func(t *testing.T) {
		dir, session := newDead(t, gid)
		serveLeaveOnly(t, dir, session, false)
		if err := lifecycle.FreeDead(&newCLI(dir).Env, context.Background(), 3); err != nil {
			t.Fatal(err)
		}
		if got := orphanIDs(dir); len(got) != 1 || got[0] != gid {
			t.Fatalf("orphan-groups after a refused leave = %v, want [%s]", got, gid)
		}
	})

	t.Run("a park the daemon recorded but answered as failed takes the id out", func(t *testing.T) {
		dir, session := newDead(t, gid)
		// The daemon wrote the park and then failed to save the rest, so it answers an error.
		if err := addParked(dir, workspaces.ParkedGroup{ID: gid, Number: 1, Parked: time.Now()}); err != nil {
			t.Fatal(err)
		}
		serveLeaveOnly(t, dir, session, false)
		if err := lifecycle.FreeDead(&newCLI(dir).Env, context.Background(), 3); err != nil {
			t.Fatal(err)
		}
		if got := orphanIDs(dir); len(got) != 0 {
			t.Fatalf("orphan-groups holds a parked group: %v", got)
		}
	})

	t.Run("no daemon keeps the id", func(t *testing.T) {
		dir, _ := newDead(t, gid)
		if err := lifecycle.FreeDead(&newCLI(dir).Env, context.Background(), 3); err != nil {
			t.Fatal(err)
		}
		if got := orphanIDs(dir); len(got) != 1 || got[0] != gid {
			t.Fatalf("orphan-groups with no daemon = %v, want [%s]", got, gid)
		}
	})

	t.Run("a rename that fails leaves no id for a group still in use", func(t *testing.T) {
		dir, session := newDead(t, gid)
		// A full folder in the way makes the rename fail, so the session stays as it was.
		blocker := filepath.Join(dir, "sessions", fmt.Sprintf(".old-3-%d", os.Getpid()))
		os.MkdirAll(blocker, 0700)
		os.WriteFile(filepath.Join(blocker, "x"), []byte("x"), 0600)
		if err := lifecycle.FreeDead(&newCLI(dir).Env, context.Background(), 3); err == nil {
			t.Fatal("lifecycle.FreeDead worked with the rename blocked")
		}
		if _, err := os.Stat(session); err != nil {
			t.Fatalf("session folder gone: %v", err)
		}
		if got := orphanIDs(dir); len(got) != 0 {
			t.Fatalf("orphan-groups after a failed rename = %v", got)
		}
	})

	t.Run("a session with no group writes nothing", func(t *testing.T) {
		dir, session := newDead(t, "")
		seen := serveLeaveOnly(t, dir, session, true)
		if err := lifecycle.FreeDead(&newCLI(dir).Env, context.Background(), 3); err != nil {
			t.Fatal(err)
		}
		if seen.leaves != 0 || len(orphanIDs(dir)) != 0 {
			t.Fatalf("leaves %d, orphans %v", seen.leaves, orphanIDs(dir))
		}
	})
}

// setupDaemon is a fake daemon for the group setup after the group exists. It holds the group
// icon, the invite link and the pin open until all three have arrived, so a start that sends
// them one after another never gets an answer in time.
type setupDaemon struct {
	mu   sync.Mutex
	seen []string
	// waiting is the number of setup requests held open right now.
	waiting int
	all     chan struct{}
	// fail names the commands that answer with an error.
	fail map[string]bool
	// together is true when all three setup requests were open at the same moment.
	together bool
}

func (d *setupDaemon) reply(r wire.Request) daemonapi.Response {
	cmd := r.Cmd
	if cmd == "status" && r.Pin != "" {
		cmd = "pin"
	}
	d.mu.Lock()
	d.seen = append(d.seen, cmd)
	d.mu.Unlock()
	switch cmd {
	case "groupphoto", "invitelink", "pin":
		d.mu.Lock()
		d.waiting++
		if d.waiting == 3 {
			d.together = true
			close(d.all)
		}
		d.mu.Unlock()
		select {
		case <-d.all:
		case <-time.After(2 * time.Second):
			// Give up: a request that left before the others came was not parallel.
			d.mu.Lock()
			d.waiting--
			d.mu.Unlock()
		}
		if d.fail[cmd] {
			return daemonapi.Response{Error: cmd + " refused"}
		}
		if cmd == "invitelink" {
			return daemonapi.Response{OK: true, ID: "https://chat.whatsapp.com/X"}
		}
		return daemonapi.Response{OK: true}
	case "status":
		return daemonapi.Response{OK: true, Status: "linked", Parts: map[string]string{"group_create": "1"}}
	case "mkgroup", "workspacegroup":
		return daemonapi.Response{OK: true, ID: "42@g.us", Attempt: "gc_1"}
	}
	return daemonapi.Response{OK: true}
}

func TestStartSendsSetupInParallel(t *testing.T) {
	paths := []struct {
		name string
		// setup prepares the session folder and env, and returns the commands that must come
		// first, in order.
		setup func(t *testing.T, dir, sess string) []string
	}{
		{"new group", func(t *testing.T, dir, sess string) []string {
			return []string{"status", "mkgroup", "groupregistered"}
		}},
		{"group bound from the phone", func(t *testing.T, dir, sess string) []string {
			if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: "42@g.us", Launch: "tok"}); err != nil {
				t.Fatal(err)
			}
			t.Setenv("WALKIE_GROUP", "42@g.us")
			t.Setenv("WALKIE_LAUNCH", "tok")
			return []string{"status", "adoptgroup"}
		}},
		{"workspace group", func(t *testing.T, dir, sess string) []string {
			if err := os.WriteFile(filepath.Join(sess, workspaces.File), []byte("ws-one\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return []string{"status", "workspacegroup"}
		}},
	}
	failures := []struct {
		name string
		fail map[string]bool
		want []string
	}{
		{"nothing fails", nil, nil},
		{"photo fails", map[string]bool{"groupphoto": true}, []string{"no group icon: groupphoto refused"}},
		{"link fails", map[string]bool{"invitelink": true}, []string{"no invite link: invitelink refused"}},
		{"pin fails", map[string]bool{"pin": true}, []string{"status pin failed: pin refused"}},
		{"all three fail, in the old order", map[string]bool{"groupphoto": true, "invitelink": true, "pin": true},
			[]string{"no group icon: groupphoto refused", "no invite link: invitelink refused", "status pin failed: pin refused"}},
	}
	for _, p := range paths {
		for _, f := range failures {
			t.Run(p.name+"/"+f.name, func(t *testing.T) {
				clearHarnessEnv(t)
				t.Setenv("WALKIE_GROUP", "")
				t.Setenv("WALKIE_LAUNCH", "")
				d := &setupDaemon{all: make(chan struct{}), fail: f.fail}
				dir := servePlain(t, &plainDaemon{answer: d.reply})
				sess := filepath.Join(dir, "sessions", "1")
				if err := os.MkdirAll(sess, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(sess, "project"), []byte("work-repo\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				first := p.setup(t, dir, sess)
				var errOut strings.Builder
				c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: &errOut}}
				if err := lifecycle.MakeGroup(&c.Env, context.Background(), 1, "work", sess, harnessrt.Identity{Name: "Codex"}, ""); err != nil {
					t.Fatal(err)
				}
				if !d.together {
					t.Fatalf("photo, link and pin did not arrive together: %v", d.seen)
				}
				// The line that says what started comes under the pin, so it is asked for last.
				if len(d.seen) != len(first)+4 || d.seen[len(d.seen)-1] != "sessionstarted" {
					t.Fatalf("daemon saw %v, want %v, the three setup requests, then sessionstarted", d.seen, first)
				}
				for i, cmd := range first {
					if d.seen[i] != cmd {
						t.Fatalf("daemon saw %v, want %v first and in that order", d.seen, first)
					}
				}
				// The error lines keep the old order: photo, link, pin.
				var got []string
				for _, line := range strings.Split(strings.TrimSpace(errOut.String()), "\n") {
					if line != "" {
						got = append(got, strings.TrimPrefix(line, "session #1: "))
					}
				}
				if strings.Join(got, "|") != strings.Join(f.want, "|") {
					t.Fatalf("stderr lines %q, want %q", got, f.want)
				}
				_, err := os.Stat(filepath.Join(sess, "link"))
				if linked := err == nil; linked == f.fail["invitelink"] {
					t.Fatalf("link file present = %v with invitelink failing = %v", linked, f.fail["invitelink"])
				}
			})
		}
	}
}

// A start must use a free parked group before it asks WhatsApp for a new one.
func TestStartTakesParkedGroupBeforeCreate(t *testing.T) {
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	old := makeGroup(t, s, "#9 old")
	if r := s.handle(wire.Request{Cmd: "park", To: old}); !r.OK {
		t.Fatalf("park: %+v", r)
	}
	made := len(wa.madeNames)

	n := startSession(t, dir, "work")
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "group")); n != "1" || got != old {
		t.Fatalf("session %q talks in %q, want session 1 in the parked group %s", n, got, old)
	}
	if len(wa.madeNames) != made {
		t.Fatalf("the start made a group while one was parked: %v", wa.madeNames[made:])
	}
	if len(parkedIDs(t, dir)) != 0 || len(claimIDs(t, dir)) != 0 {
		t.Fatalf("after the start: parked %v claims %v, want both empty", parkedIDs(t, dir), claimIDs(t, dir))
	}
	set, _, err := clienv.GroupsIn(s.dir)
	if err != nil || !set[old] {
		t.Fatalf("the taken group is not one of walkie's groups: %v %v", set, err)
	}
	// The group shows the new session's name, not the parked one.
	if last := wa.renamed[len(wa.renamed)-1]; !strings.HasPrefix(last, old+" ") || strings.Contains(last, "walkie free ") {
		t.Fatalf("last rename %q, want the session's name on %s", last, old)
	}
	if got := orphanIDs(dir); len(got) != 0 {
		t.Fatalf("orphan-groups after the start: %v", got)
	}

	// With nothing parked the next start creates, as before.
	startSession(t, dir, "more")
	if len(wa.madeNames) != made+1 {
		t.Fatalf("the second start made %d groups, want 1", len(wa.madeNames)-made)
	}
}

// ownerDoor is one way a caller names a harness id to walkie: the omp extension's
// watch-target, the Claude Code Stop hook, and resume. Each returns what it printed.
type ownerDoor struct {
	name string
	run  func(t *testing.T, r *harnessRig, id string) (int, string)
}

var ownerDoors = []ownerDoor{
	{"watch-target", func(t *testing.T, r *harnessRig, id string) (int, string) {
		code, out, _ := runTestCLI(t, r.dir, "watch-target", "--harness-id", id)
		return code, out
	}},
	{"Stop hook", func(t *testing.T, r *harnessRig, id string) (int, string) {
		return runWatchGuard(t, r.dir, fmt.Sprintf(`{"session_id":%q,"hook_event_name":"Stop","stop_hook_active":true}`, id))
	}},
	{"resume", func(t *testing.T, r *harnessRig, id string) (int, string) {
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--harness", r.harness, "--harness-id", id)
		return code, out + errOut
	}},
}

// ownerFiles is everything that says which process runs session n.
func ownerFiles(t *testing.T, dir string, n int) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, name := range []string{"harness-id", "harness-pid", "pane", "owner"} {
		files[name] = readSessionFile(t, dir, n, name)
	}
	return files
}

// recordedPid is the pid a session's harness-pid file names, 0 for none.
func recordedPid(t *testing.T, dir string, n int, name string) int {
	t.Helper()
	var rec ownership.Record
	json.Unmarshal([]byte(readSessionFile(t, dir, n, name)), &rec)
	return rec.Pid
}

// A session's record moves only to the process that runs it now. The id a caller gives is
// input anyone can type, so while another live process is on record no door moves it.
func TestALiveOwnerKeepsItsRecord(t *testing.T) {
	const second = 9000501
	cases := []struct {
		name  string
		setup func(r *harnessRig)
		// held means the record must stay as it was and the caller is not the owner.
		held bool
		// want is the pid the record names after a move.
		want int
	}{
		{name: "a live owner under another process keeps it", held: true, setup: func(r *harnessRig) {
			r.oldOwnerLive()
			r.runUnder(r.harness, second)
		}},
		{name: "a caller whose own process cannot be found moves nothing", held: true, setup: func(r *harnessRig) {
			r.oldOwnerLive()
			r.runUnder(r.harness, second)
			delete(r.procs, second)
		}},
		{name: "a gone owner's record moves to the caller", want: second, setup: func(r *harnessRig) {
			r.runUnder(r.harness, second)
		}},
		{name: "a pid that runs under another start time is a gone owner", want: second, setup: func(r *harnessRig) {
			p := r.old
			p.start = lstart(time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC))
			r.procs[oldOwnerPid] = p
			r.runUnder(r.harness, second)
		}},
		{name: "a pid that runs but whose start time cannot be read is not held", want: second, setup: func(r *harnessRig) {
			// The test's own parent runs for real, but the fake table cannot say when it started.
			statedir.WriteFile(filepath.Join(r.dir, "sessions", "1", "harness-pid"), fmt.Sprintf(`{"pid":%d,"start":1}`+"\n", os.Getppid()))
			r.runUnder(r.harness, second)
		}},
		{name: "a session with no harness-pid file moves as before", want: second, setup: func(r *harnessRig) {
			r.oldOwnerLive()
			os.Remove(filepath.Join(r.dir, "sessions", "1", "harness-pid"))
			r.runUnder(r.harness, second)
		}},
		{name: "the owner's own process keeps its record", want: oldOwnerPid, setup: func(r *harnessRig) {
			r.runUnder(r.harness, oldOwnerPid)
		}},
	}
	for _, harness := range []string{"Claude Code", "OMP", "pi", "Agent"} {
		for _, door := range ownerDoors {
			for _, tc := range cases {
				t.Run(harness+"/"+door.name+"/"+tc.name, func(t *testing.T) {
					paneEnv(t, nil)
					r := newHarnessRig(t, harness)
					tc.setup(r)
					before := ownerFiles(t, r.dir, 1)
					code, out := door.run(t, r, "old-id")
					after := ownerFiles(t, r.dir, 1)
					if tc.held {
						if !maps.Equal(before, after) {
							t.Fatalf("the record moved from %v to %v (exit %d, %q), want it kept", before, after, code, out)
						}
						// A watcher for the wrong agent starts from what watch-target prints.
						if door.name == "watch-target" && out != "" {
							t.Fatalf("watch-target printed %q, want nothing for a session another process holds", out)
						}
						return
					}
					if got := recordedPid(t, r.dir, 1, "harness-pid"); got != tc.want {
						t.Fatalf("harness-pid names %d (exit %d, %q), want %d", got, code, out, tc.want)
					}
					if got := recordedPid(t, r.dir, 1, "owner"); got != tc.want {
						t.Fatalf("owner names %d (exit %d, %q), want %d", got, code, out, tc.want)
					}
					if after["harness-id"] != "old-id\n" {
						t.Fatalf("harness-id became %q, want old-id", after["harness-id"])
					}
					if door.name == "watch-target" && out != "1\n" {
						t.Fatalf("watch-target printed %q, want the session to watch", out)
					}
				})
			}
		}
	}
}

// An empty id and an id two sessions hold name no session, so no door moves anything, even
// with the recorded owner gone.
func TestAnIDThatNamesNoOneSessionMovesNoOwner(t *testing.T) {
	const second = 9000501
	for _, door := range ownerDoors {
		t.Run(door.name+"/empty id", func(t *testing.T) {
			paneEnv(t, nil)
			r := newHarnessRig(t, "OMP")
			r.runUnder("OMP", second)
			before := ownerFiles(t, r.dir, 1)
			code, out := door.run(t, r, "")
			if after := ownerFiles(t, r.dir, 1); !maps.Equal(before, after) {
				t.Fatalf("the record moved from %v to %v (exit %d, %q)", before, after, code, out)
			}
			if door.name == "watch-target" && out != "" {
				t.Fatalf("watch-target printed %q, want nothing", out)
			}
		})
		if door.name == "resume" {
			// resume names its session by number, not by id.
			continue
		}
		t.Run(door.name+"/an id two sessions hold", func(t *testing.T) {
			paneEnv(t, nil)
			r := newHarnessRig(t, "OMP")
			statedir.WriteFile(filepath.Join(r.dir, "sessions", "2", "harness-id"), "old-id\n")
			r.runUnder("OMP", second)
			before := ownerFiles(t, r.dir, 1)
			code, out := door.run(t, r, "old-id")
			if after := ownerFiles(t, r.dir, 1); !maps.Equal(before, after) {
				t.Fatalf("the record moved from %v to %v (exit %d, %q)", before, after, code, out)
			}
			if door.name == "watch-target" && out != "" {
				t.Fatalf("watch-target printed %q, want nothing", out)
			}
		})
	}
}

// OpenCode serves every session from one process, so walkie cannot check its owner by process.
// Its harness process record follows the id as it always did, and it keeps no owner file.
func TestAHarnessWalkieCannotCheckKeepsTodaysRecordMove(t *testing.T) {
	const second = 9000501
	for _, door := range ownerDoors {
		t.Run(door.name, func(t *testing.T) {
			paneEnv(t, nil)
			r := newHarnessRig(t, "OpenCode")
			r.procs[oldOwnerPid] = r.old
			r.openCode["old-id"] = "live"
			r.runUnder("OpenCode", second)
			code, out := door.run(t, r, "old-id")
			if got := recordedPid(t, r.dir, 1, "harness-pid"); got != second {
				t.Fatalf("harness-pid names %d (exit %d, %q), want %d as before", got, code, out, second)
			}
			if got := readSessionFile(t, r.dir, 1, "owner"); got != "" {
				t.Fatalf("owner = %q, want none for OpenCode", got)
			}
		})
	}
}

// One agent process may own two sessions on purpose: walkie start --new makes a second one in
// its folder. Both record the same harness id and process, and each must still resume.
func TestOneProcessWithTwoSessionsResumesEach(t *testing.T) {
	for _, harness := range []string{"Claude Code", "OMP"} {
		t.Run(harness, func(t *testing.T) {
			paneEnv(t, nil)
			r := newHarnessRig(t, harness)
			var made []string
			for range 2 {
				code, out, errOut := r.as(t, "start", "--new")
				if code != 0 {
					t.Fatalf("start --new: exit %d (%q %q)", code, out, errOut)
				}
				made = append(made, strings.TrimSpace(out))
			}
			for _, n := range made {
				r.execed = nil
				code, out, errOut := r.as(t, "resume", n)
				if code != 0 || len(r.execed) < 2 || r.execed[1] != n {
					t.Fatalf("resume %s: exit %d execed %v (out %q err %q), want its watcher started", n, code, r.execed, out, errOut)
				}
			}
		})
	}
	t.Run("Agent with no harness id", func(t *testing.T) {
		paneEnv(t, nil)
		r := newHarnessRig(t, "Agent")
		var made []string
		for range 2 {
			code, out, errOut := runTestCLI(t, r.dir, "start", "--harness", "Agent", "--new")
			if code != 0 {
				t.Fatalf("start --new: exit %d (%q %q)", code, out, errOut)
			}
			made = append(made, strings.TrimSpace(out))
		}
		for _, n := range made {
			r.execed = nil
			code, out, errOut := runTestCLI(t, r.dir, "resume", n, "--harness", "Agent")
			if code != 0 || len(r.execed) < 2 || r.execed[1] != n {
				t.Fatalf("resume %s: exit %d execed %v (out %q err %q), want its watcher started", n, code, r.execed, out, errOut)
			}
		}
	})
}

// A resume sent from WhatsApp makes the daemon run walkie resume <n> with the session's own id
// as its own child, so no harness process is above it. The owner is alive and its paused
// watcher waits, so the resume must wake that watcher and leave the record alone.
func TestTheDaemonsResumeWakesAPausedOwner(t *testing.T) {
	for _, harness := range []string{"Claude Code", "OMP", "pi"} {
		for _, pane := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/pane %v", harness, pane), func(t *testing.T) {
				paneEnv(t, nil)
				r := newHarnessRig(t, harness)
				r.oldOwnerLive()
				// This test process now runs below the daemon, not below any harness.
				for pid := range r.procs {
					if pid != oldOwnerPid {
						delete(r.procs, pid)
					}
				}
				at := time.Date(2026, 10, 29, 8, 0, 0, 0, time.UTC)
				r.procs[os.Getpid()] = fakeProc{ppid: 9000701, command: "/tmp/walkie.test", start: lstart(at)}
				r.procs[9000701] = fakeProc{ppid: 1, command: "/Users/u/.local/bin/walkie daemon /state", start: lstart(at)}
				d := filepath.Join(r.dir, "sessions", "1")
				statedir.WriteFile(filepath.Join(d, "stop"), "")
				if pane {
					statedir.WriteFile(filepath.Join(d, "pane"), `{"backend":"tmux","pane":"%5"}`+"\n")
				}
				holdPauseLock(t, d)
				before := ownerFiles(t, r.dir, 1)
				code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--harness", harness, "--harness-id", "old-id")
				if code != 0 || out != "session #1: the paused watcher took over\n" {
					t.Fatalf("exit %d (out %q err %q), want the paused watcher to take over", code, out, errOut)
				}
				if _, err := os.Stat(filepath.Join(d, "stop")); !os.IsNotExist(err) {
					t.Fatalf("the stop mark stayed: %v", err)
				}
				if after := ownerFiles(t, r.dir, 1); !maps.Equal(before, after) {
					t.Fatalf("the record moved from %v to %v", before, after)
				}
			})
		}
	}
}

// A Stop hook that names the session's id from another process, while the owner on record still
// runs, is not that session's turn ending. It gets no reminder and writes nothing. The owner's
// own Stop hook prints as before.
func TestAStopHookFromAnotherProcessPrintsNothing(t *testing.T) {
	const second = 9000501
	for _, active := range []bool{false, true} {
		for _, own := range []bool{false, true} {
			t.Run(fmt.Sprintf("own %v/stop_hook_active %v", own, active), func(t *testing.T) {
				paneEnv(t, nil)
				r := newHarnessRig(t, "Claude Code")
				r.oldOwnerLive()
				caller := second
				if own {
					caller = oldOwnerPid
				}
				r.runUnder("Claude Code", caller)
				before := ownerFiles(t, r.dir, 1)
				_, out := runWatchGuard(t, r.dir, fmt.Sprintf(`{"session_id":"old-id","hook_event_name":"Stop","stop_hook_active":%v}`, active))
				if after := ownerFiles(t, r.dir, 1); !own && !maps.Equal(before, after) {
					t.Fatalf("the record moved from %v to %v", before, after)
				}
				// Only the owner's own turn end with the hook not yet active is told to watch.
				if want := own && !active; (out != "") != want {
					t.Fatalf("printed %q, want output %v", out, want)
				}
			})
		}
	}
}

// walkie up runs start first. On a session this agent already holds, the model it gives is the
// live one, so a wrong model from the first start is fixed by running up again. Both starts save
// the effort the harness runs, whatever the agent wrote.
func TestStartAgainSavesItsModel(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	start := func(extra ...string) {
		t.Helper()
		args := append([]string{"start", "--harness", "Claude Code", "--harness-id", effortConversation}, extra...)
		if code, out, errOut := runTestCLI(t, dir, args...); code != 0 || strings.TrimSpace(out) != "1" {
			t.Fatalf("start %q: exit %d (%q %q), want session 1", extra, code, out, errOut)
		}
	}
	model := func() string { return strings.TrimSpace(readSessionFile(t, dir, 1, "model")) }
	claudeRuns(t, effortConversation, "high")
	start("--model", "Opus 5.5 · low")
	if got := model(); got != "Opus 5.5 · high" {
		t.Fatalf("model %q after the first start, want Opus 5.5 · high", got)
	}
	claudeRuns(t, effortConversation, "xhigh")
	start("--model", "Opus 5.6 · medium")
	if got := model(); got != "Opus 5.6 · xhigh" {
		t.Fatalf("model %q after a start with a new --model, want Opus 5.6 · xhigh", got)
	}
	start()
	if got := model(); got != "Opus 5.6 · xhigh" {
		t.Fatalf("model %q after a start with no --model, want it kept", got)
	}
}

// The record of a Codex session is in the Codex home it started in, so the start looks there.
func TestStartSavesTheEffortInItsCodexHome(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	codexRuns(t, home, effortConversation, "high")
	if code, out, errOut := runTestCLI(t, dir, "start", "--harness", "Codex", "--harness-id", effortConversation, "--model", "gpt-6.1-sol · low"); code != 0 {
		t.Fatalf("start: exit %d (%q %q)", code, out, errOut)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "model")); got != "gpt-6.1-sol · high" {
		t.Fatalf("model %q, want gpt-6.1-sol · high", got)
	}
}

// useFakeLease makes the lease check read this answer instead of running omp.
func useFakeLease(t *testing.T, out string, err error) {
	t.Helper()
	old := harnesskit.OmpLeaseOutput
	harnesskit.OmpLeaseOutput = func(string) (string, error) { return out, err }
	t.Cleanup(func() { harnesskit.OmpLeaseOutput = old })
}
