package cmdline

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// The daemon lives in a package above this one, so only the root main.go can hand it in. A
// build that forgot to must refuse the daemon command, never call a nil func.
func TestDaemonCommandWithNoDaemonRefuses(t *testing.T) {
	old := DaemonMain
	t.Cleanup(func() { DaemonMain = old })
	DaemonMain = nil
	var out, errOut bytes.Buffer
	code := RunCLI(context.Background(), []string{"daemon", t.TempDir(), "123"}, strings.NewReader(""), &out, &errOut)
	if code == 0 {
		t.Fatalf("code 0, want a failure; stderr %q", errOut.String())
	}
	lines := strings.Split(strings.TrimSpace(errOut.String()), "\n")
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "walkie: ") {
		t.Fatalf("stderr %q, want one walkie: line", errOut.String())
	}
}
