package delivery

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRegisterSentKeepsTheNewestIDsForTheRouter(t *testing.T) {
	state := t.TempDir()
	d := filepath.Join(state, "sessions", "3")
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	lines := func() []string {
		data, err := os.ReadFile(filepath.Join(d, "sent-ids"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(data))
	}

	// A first id, then several in one call, are added in order.
	if err := RegisterSent(d, "A1"); err != nil {
		t.Fatal(err)
	}
	if err := RegisterSent(d, "A2", "A3"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(lines(), " "); got != "A1 A2 A3" {
		t.Fatalf("sent-ids %q", got)
	}
	// The router reads the file and knows the id as this session's own.
	if n := ReadSessions(state, time.Now()).Owner["A2"]; n != 3 {
		t.Fatalf("router owner of A2 is %d", n)
	}

	// A folder that does not exist is an error.
	missing := filepath.Join(state, "sessions", "9")
	if err := RegisterSent(missing, "B1"); err == nil {
		t.Fatal("a missing folder took an id")
	}

	// Past the cap the file is cut to the newest ids. The file is filled to one short of the
	// cap in one write, since one synced call per id would make this test slow.
	full := make([]string, 0, sentIDsMax)
	for i := 1; i < sentIDsMax; i++ {
		full = append(full, "A"+strconv.Itoa(i))
	}
	if err := os.WriteFile(filepath.Join(d, "sent-ids"), []byte(strings.Join(full, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// A call that reaches the cap exactly keeps every line.
	if err := RegisterSent(d, "A"+strconv.Itoa(sentIDsMax)); err != nil {
		t.Fatal(err)
	}
	if got := len(lines()); got != sentIDsMax {
		t.Fatalf("at the cap the file has %d lines", got)
	}
	if err := RegisterSent(d, "LAST"); err != nil {
		t.Fatal(err)
	}
	got := lines()
	if len(got) != sentIDsKeep || got[len(got)-1] != "LAST" || got[0] != "A"+strconv.Itoa(sentIDsMax-sentIDsKeep+2) {
		t.Fatalf("after the cap: %d lines, first %q, last %q", len(got), got[0], got[len(got)-1])
	}
}
