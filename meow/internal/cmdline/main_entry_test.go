package cmdline

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The binary used to keep a second entry for the old walkie-meow name. Whatever the file is
// called now, it must run the walkie CLI, so a renamed binary never talks an old protocol.
func TestAnyBinaryNameRunsTheWalkieCLI(t *testing.T) {
	for _, name := range []string{"walkie-meow", "walkie-x", "/opt/bin/other-name"} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestEntryChildProcess$", "--", name)
			cmd.Env = append(os.Environ(), "WALKIE_ENTRY_CHILD=1")
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 2 {
				t.Fatalf("exit: %v, output %s", err, out)
			}
			if !strings.HasPrefix(string(out), "usage: walkie <command>") {
				t.Fatalf("not the walkie usage: %s", out)
			}
		})
	}
}

// TestEntryChildProcess runs the CLI the way main does, under the name the parent test passes,
// with no arguments.
func TestEntryChildProcess(t *testing.T) {
	if os.Getenv("WALKIE_ENTRY_CHILD") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" && i+1 < len(os.Args) {
			os.Args = []string{os.Args[i+1]}
			os.Exit(RunCLI(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
			return
		}
	}
	t.Fatal("missing binary name")
}
