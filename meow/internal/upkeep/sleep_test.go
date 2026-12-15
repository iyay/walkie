package upkeep

import "testing"

func TestSleepPreventionNeverSignalsAStranger(t *testing.T) {
	// A stale pid whose command line is not an inhibitor is left alone.
	for command, want := range map[string]bool{
		"/usr/bin/caffeinate -i -w 42":               true,
		"/usr/bin/systemd-inhibit --what=idle:sleep": true,
		"/usr/bin/sleep 300":                         false,
		"/bin/zsh -c caffeinate-ish":                 false,
		"":                                           false,
	} {
		if got := isInhibitorCommand(command); got != want {
			t.Fatalf("%q: %v, want %v", command, got, want)
		}
	}
}
