package harnessrt

import (
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/ownership"
	"walkie/internal/platform"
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
	// The parent walk that spares the caller's own children reads this list.
	list, err := listProcesses()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list, func(p Process) bool { return p.PID == os.Getpid() })
	if i < 0 || list[i].PPID != os.Getppid() || list[i].Command == "" {
		t.Fatalf("this process (%d) is wrong or missing in the list of %d", os.Getpid(), len(list))
	}
}
