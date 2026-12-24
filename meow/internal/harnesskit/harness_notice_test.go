package harnesskit

import (
	"strings"
	"testing"

	"walkie/internal/wire"
)

func TestFailureMessageBCutsLongMultiLineText(t *testing.T) {
	text := "first line of the failure\nsecond line\n" + strings.Repeat("x", 500)
	msg := FailureMessage("Codex", false, &HarnessError{Kind: "usage_limit", Text: text}, "")
	lines := strings.Split(msg, "\n")
	if len(lines) != 5 {
		t.Fatalf("want 5 lines, got %d: %q", len(lines), msg)
	}
	if lines[0] != "*walkie:* Codex turn failed: usage_limit." || lines[1] != "" || lines[3] != "" {
		t.Fatalf("shape is wrong: %q", msg)
	}
	if lines[4] != "Reply here to try again." {
		t.Fatalf("last line is %q", lines[4])
	}
	want := "- error: first line of the failure second line " + strings.Repeat("x", wire.MaxLine-len("- error: first line of the failure second line "))
	if lines[2] != want {
		t.Fatalf("error line is %q, want %q", lines[2], want)
	}
	if strings.Contains(lines[0], "first line") {
		t.Fatalf("error text leaked to the first line: %q", lines[0])
	}
}

func TestFailureMessageAWithErrorNamesItsKindNotItsText(t *testing.T) {
	rec := &HarnessError{Kind: "rate_limit", Text: "secret details"}
	msg := FailureMessage("Claude Code", true, rec, "claude --resume abc")
	want := "*walkie:* Claude Code stopped.\n\n- last error: rate_limit\n- start it again: claude --resume abc"
	if msg != want {
		t.Fatalf("got %q, want %q", msg, want)
	}
}
