package clienv

import (
	"testing"
	"time"
)

func TestFileAskWaitsLongerThanOtherRequests(t *testing.T) {
	for _, cmd := range []string{"senddoc", "sendimage"} {
		if got := askTimeout(cmd); got < 3*time.Minute {
			t.Errorf("%s: the CLI waits %v, want at least 3 minutes", cmd, got)
		}
	}
	if got := askTimeout("send"); got != 60*time.Second {
		t.Errorf("send: the CLI waits %v, want 60s", got)
	}
}
