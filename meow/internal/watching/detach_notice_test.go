package watching

import (
	"strings"
	"testing"

	"walkie/internal/clienv"
)

func TestWatchDetachChildCommandIsTheWatcherCommand(t *testing.T) {
	cmd := DetachCmd("/opt/bin/walkie", 7)
	if strings.Join(cmd.Args, " ") != "/opt/bin/walkie watch 7 --detach-child" {
		t.Fatalf("child command %q", cmd.Args)
	}
	if !clienv.IsWatcherCommand(strings.Join(cmd.Args, " "), 7) || clienv.IsWatcherCommand(strings.Join(cmd.Args, " "), 1) {
		t.Fatalf("the child's command line must be matched as session 7's watcher, and only 7's")
	}
}
