package app

import (
	"strings"
	"testing"
)

// An agent that writes \n inside a double-quoted shell string hands walkie a backslash and an
// n. Those become real line breaks, so the group sees the short first line and the bullets.
func TestSendTurnsALiteralNewlineIntoABreak(t *testing.T) {
	_, wa, dir, group := sendTestSession(t)
	code, out, errOut := runTestCLI(t, dir, "send", "1", `first.\n\n- one\n- two`)
	if code != 0 {
		t.Fatalf("send: exit %d (out %q err %q)", code, out, errOut)
	}
	want := "text " + group + " *Claude Code:*\n\nfirst.\n\n- one\n- two"
	if len(wa.sent) != 1 || wa.sent[0] != want {
		t.Fatalf("sent %q, want %q", wa.sent, want)
	}
	if !strings.Contains(errOut, `note: turned literal \n into line breaks`) {
		t.Fatalf("stderr %q, want the note", errOut)
	}
	// A text with a real break is left as it is, and no note is printed.
	wa.sent = nil
	code, out, errOut = runTestCLI(t, dir, "send", "1", "--done", "a\nb\\nc")
	if code != 0 || len(wa.sent) != 1 || !strings.HasSuffix(wa.sent[0], "a\nb\\nc") || strings.Contains(errOut, "note:") {
		t.Fatalf("a real break: exit %d (%q), sent %q, err %q", code, out, wa.sent, errOut)
	}
}
