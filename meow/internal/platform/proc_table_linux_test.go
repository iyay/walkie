package platform

import (
	"fmt"
	"strings"
	"testing"
)

// statLine builds a /proc/<pid>/stat line. The fields after the name run from state (3)
// to the start time (22), and the rest is filler.
func statLine(pid int, comm string, ppid int, startTicks int64) string {
	fields := make([]string, 0, 24)
	fields = append(fields, "S", fmt.Sprint(ppid))
	// Fields 5 to 21 are numbers this parser does not read.
	for i := 5; i <= 21; i++ {
		fields = append(fields, "0")
	}
	fields = append(fields, fmt.Sprint(startTicks), "1000", "2000")
	return fmt.Sprintf("%d (%s) %s", pid, comm, strings.Join(fields, " "))
}

// The name sits between brackets and may hold spaces and brackets of its own, so the fields
// after it are read from the last closing bracket.
func TestParseProcStat(t *testing.T) {
	for name, comm := range map[string]string{
		"a plain name":                    "bash",
		"a name with spaces and brackets": "a) b (c",
	} {
		t.Run(name, func(t *testing.T) {
			ppid, ticks, got, ok := parseProcStat(statLine(77, comm, 12, 987654))
			if !ok || ppid != 12 || ticks != 987654 || got != comm {
				t.Fatalf("got ppid=%d ticks=%d comm=%q ok=%v", ppid, ticks, got, ok)
			}
		})
	}
}
