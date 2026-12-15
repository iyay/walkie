package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/outbound"
)

func TestReviewSwitch(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	startSession(t, dir, "one")
	startSession(t, dir, "two")
	status := func(n string) string {
		t.Helper()
		code, out, errOut := runTestCLI(t, dir, "review", n, "status")
		if code != 0 {
			t.Fatalf("status %s: exit %d (%q)", n, code, errOut)
		}
		return strings.TrimSpace(out)
	}
	if got := status("1"); got != "on" {
		t.Fatalf("a new session reads %q, want on", got)
	}
	if code, out, _ := runTestCLI(t, dir, "review", "1", "off"); code != 0 || strings.TrimSpace(out) != "off" {
		t.Fatalf("off: exit %d %q", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1", outbound.ReviewOffFile)); err != nil {
		t.Fatalf("off left no marker: %v", err)
	}
	if status("1") != "off" || status("2") != "on" || outbound.ReviewAllowed(dir, 1) || !outbound.ReviewAllowed(dir, 2) {
		t.Fatalf("after off: #1 %q #2 %q", status("1"), status("2"))
	}
	if code, out, _ := runTestCLI(t, dir, "review", "1", "on"); code != 0 || strings.TrimSpace(out) != "on" || !outbound.ReviewAllowed(dir, 1) {
		t.Fatalf("on: exit %d %q", code, out)
	}
	runTestCLI(t, dir, "review", "2", "off")
	for _, args := range [][]string{
		{"review"}, {"review", "2"}, {"review", "2", "on", "x"},
		{"review", "0", "on"}, {"review", "abc", "on"}, {"review", "9", "on"},
		{"review", "2", "loud"}, {"review", "on", "2"},
	} {
		if code, _, _ := runTestCLI(t, dir, args...); code == 0 {
			t.Fatalf("%q passed", args)
		}
	}
	if got := status("2"); got != "off" {
		t.Fatalf("bad input changed #2 to %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "9")); err == nil {
		t.Fatal("an unknown session got a folder")
	}
}
