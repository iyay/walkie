package lifecycle

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// A word stays taken while its session still holds its number, and comes free only when
// lifecycle.Dead(n) says the session is gone. A session with no name file holds no word.
func TestSessionNamePickSkipsWordsOfSessionsThatHoldTheirNumber(t *testing.T) {
	quiet := strconv.FormatInt(time.Now().Add(-7*time.Hour).Unix(), 10) + "\n"
	ownerRecord := map[string]string{
		"harness":    "OMP\n",
		"harness-id": "own-id\n",
		"owner":      `{"pid":9800802,"start":1000}` + "\n",
		"seen":       quiet,
	}
	cases := []struct {
		name  string
		files map[string]string
		procs map[int]fakeProc
		named bool // whether session 1 has a name file holding lyra
		held  bool // whether lyra must stay out of the pick
	}{
		{name: "live", named: true, held: true},
		{name: "paused with a stop file", files: map[string]string{"stop": "", "group": "g-1@g.us\n"}, named: true, held: true},
		{
			name:  "quiet past six hours",
			files: ownerRecord,
			procs: map[int]fakeProc{9800802: {ppid: 1, command: "omp", start: lstart(time.Unix(1000, 0))}},
			named: true,
			held:  true,
		},
		{name: "dead by cli.dead", files: ownerRecord, named: true, held: false},
		{name: "no name file", held: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			c := &clienv.Env{Dir: dir}
			d := c.SessionDir(1)
			if err := os.MkdirAll(d, 0700); err != nil {
				t.Fatal(err)
			}
			clienv.TouchSeen(d)
			for name, body := range tc.files {
				statedir.WriteFile(filepath.Join(d, name), body)
			}
			if tc.named {
				statedir.WriteFile(filepath.Join(d, "name"), "lyra\n")
			}
			useFakeProcs(t, tc.procs)
			// A named session holds its word exactly when it still holds its number.
			if got := Dead(c, 1); tc.named && got == tc.held {
				t.Fatalf("lifecycle.Dead(1) is %v; the case is set up wrong", got)
			}

			// With lyra and orion to choose from, a held lyra leaves only orion.
			if got := PickName(c, []string{"lyra", "orion"}); tc.held && got != "orion" {
				t.Fatalf("picked %q while session 1 holds lyra, want orion", got)
			}
			// With lyra alone, a free lyra is the pick, and a held one leaves nothing.
			want := "lyra"
			if tc.held {
				want = ""
			}
			if got := PickName(c, []string{"lyra"}); got != want {
				t.Fatalf("picked %q from lyra alone, want %q", got, want)
			}
		})
	}
}

// fakeProc is one process in a fake process table: its parent, its command line and when it
// started, as ps prints it. An empty start means ps cannot say.
type fakeProc struct {
	ppid           int
	command, start string
}

// useFakeProcs makes the owner checks read this table instead of the real one. A test kills a
// process by deleting it. The pids are far above any real pid, so a real check finds none.
func useFakeProcs(t *testing.T, procs map[int]fakeProc) {
	t.Helper()
	oldTree, oldStart, oldList := ownership.Tree, ownership.StartTime, harnessrt.OwnerProcesses
	harnessrt.OwnerProcesses = func() ([]harnessrt.Process, error) {
		var list []harnessrt.Process
		for pid, p := range procs {
			list = append(list, harnessrt.Process{PID: pid, PPID: p.ppid, Command: p.command})
		}
		return list, nil
	}
	ownership.Tree = func() platform.ProcessTree {
		return platform.ProcessTree{
			Look: func(pid int) (int, string, bool) {
				p, ok := procs[pid]
				return p.ppid, p.command, ok
			},
			Kill: func(int) error { return errors.New("a test never signals") },
		}
	}
	ownership.StartTime = func(pid int) (string, bool) {
		p, ok := procs[pid]
		if !ok || p.start == "" {
			return "", false
		}
		return p.start, true
	}
	t.Cleanup(func() { ownership.Tree, ownership.StartTime, harnessrt.OwnerProcesses = oldTree, oldStart, oldList })
}

// lstart is how ps prints a start time on this machine.
func lstart(at time.Time) string { return at.In(time.Local).Format("Mon Jan _2 15:04:05 2006") }
