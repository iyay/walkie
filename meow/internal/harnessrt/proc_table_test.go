package harnessrt

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/terminals"
)

// psRow reads one process the way ps prints it: parent, start time and command line.
func psRow(t *testing.T, pid int) (ppid int, start int64, args string) {
	t.Helper()
	out, err := exec.Command("/bin/ps", "-o", "ppid=,lstart=,args=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		t.Fatalf("ps for pid %d: %v", pid, err)
	}
	fields := strings.Fields(string(out))
	if len(fields) < 7 {
		t.Fatalf("ps row for pid %d is too short: %q", pid, out)
	}
	ppid, err = strconv.Atoi(fields[0])
	if err != nil {
		t.Fatal(err)
	}
	start, ok := ownership.StartUnix(strings.Join(fields[1:6], " "), time.Local)
	if !ok {
		t.Fatalf("cannot read the ps start time %q", strings.Join(fields[1:6], " "))
	}
	return ppid, start, strings.Join(fields[6:], " ")
}

func TestReadProcTableMatchesPS(t *testing.T) {
	table, err := platform.ReadProcTable()
	if err != nil {
		t.Fatal(err)
	}
	for _, pid := range []int{os.Getpid(), os.Getppid()} {
		wantPPID, wantStart, wantArgs := psRow(t, pid)
		got, ok := table[pid]
		if !ok {
			t.Fatalf("pid %d is not in the table of %d processes", pid, len(table))
		}
		if got.PID != pid || got.PPID != wantPPID {
			t.Errorf("pid %d reads as pid %d, parent %d; ps says parent %d", pid, got.PID, got.PPID, wantPPID)
		}
		// Old owner records hold the Unix seconds that came from ps, so these must be equal.
		if got.Start != wantStart {
			t.Errorf("pid %d start = %d, ps start = %d", pid, got.Start, wantStart)
		}
		if strings.Join(strings.Fields(got.Args), " ") != wantArgs {
			t.Errorf("pid %d args = %q, ps args = %q", pid, got.Args, wantArgs)
		}
	}
}

// A ps that leaves a mark when it runs. The owner walk must never run it.
func TestFindOwnerForksNoPS(t *testing.T) {
	_, wantStart, _ := psRow(t, os.Getppid())
	dir := t.TempDir()
	mark := filepath.Join(dir, "ps-ran")
	script := "#!/bin/sh\ntouch " + mark + "\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// The test binary runs under go test, which is neither a shell nor walkie: the nearest owner.
	rec, err := ownership.Find("Agent")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Pid != os.Getppid() || rec.Start != wantStart {
		t.Errorf("owner = %+v, want pid %d started at %d", rec, os.Getppid(), wantStart)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("ownership.Find ran ps")
	}
	d := t.TempDir()
	RecordOwner(d, "Agent")
	if _, err := os.Stat(filepath.Join(d, "owner")); err != nil {
		t.Errorf("harnessrt.RecordOwner wrote no owner file: %v", err)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("harnessrt.RecordOwner ran ps")
	}
	if !terminals.RecordHarnessPID(d, "Agent") {
		t.Fatal("terminals.RecordHarnessPID found no owner")
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("terminals.RecordHarnessPID ran ps")
	}
}
