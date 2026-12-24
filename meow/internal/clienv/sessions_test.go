package clienv

import (
	"testing"
)

func TestLifecycleWatcherMatchIsExact(t *testing.T) {
	// The old script is not a watcher any more. The number is a whole word: session 10's
	// watcher is never session 1's.
	for command, want := range map[string]bool{
		"zsh /x/scripts/walkie-watch.sh 1":             false,
		"walkie-watch.sh 1":                            false,
		"/usr/local/bin/walkie watch 1":                true,
		"walkie watch 1 --detach":                      true,
		"walkie watch 1 --resumed":                     true,
		"/usr/local/bin/walkie watch 1 --detach-child": true,
		"walkie watch 10":                              false,
		"walkie-watch.sh 10":                           false,
		"walkie watch":                                 false,
		"/usr/bin/sleep 300":                           false,
	} {
		if got := IsWatcherCommand(command, 1); got != want {
			t.Fatalf("%q: %v, want %v", command, got, want)
		}
	}
}
