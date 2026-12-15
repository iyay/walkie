package harnesskit

import (
	"strings"
	"testing"
	"unicode/utf8"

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

func TestFailureMessageBShortTextIsExact(t *testing.T) {
	msg := FailureMessage("Codex", false, &HarnessError{Kind: "auth", Text: "bad key"}, "")
	want := "*walkie:* Codex turn failed: auth.\n\n- error: bad key\n\nReply here to try again."
	if msg != want {
		t.Fatalf("got %q, want %q", msg, want)
	}
}

func TestFailureMessageBTabsAndSpacesBecomeOneSpace(t *testing.T) {
	msg := FailureMessage("Codex", false, &HarnessError{Kind: "error", Text: "  a\t\tb \r\n\n  c   d  "}, "")
	if !strings.Contains(msg, "\n- error: a b c d\n") {
		t.Fatalf("text was not cleaned: %q", msg)
	}
}

func TestFailureMessageBWithoutTextHasNoErrorLine(t *testing.T) {
	for _, text := range []string{"", " \t\n "} {
		msg := FailureMessage("OMP", false, &HarnessError{Kind: "network", Text: text}, "")
		want := "*walkie:* OMP turn failed: network.\n\nReply here to try again."
		if msg != want {
			t.Fatalf("text %q: got %q, want %q", text, msg, want)
		}
	}
}

func TestFailureMessageBCutsMultiByteTextByRunes(t *testing.T) {
	msg := FailureMessage("Codex", false, &HarnessError{Kind: "error", Text: strings.Repeat("é世", 200)}, "")
	line := strings.Split(msg, "\n")[2]
	if n := utf8.RuneCountInString(line); n != wire.MaxLine {
		t.Fatalf("error line is %d runes, want %d", n, wire.MaxLine)
	}
	if !utf8.ValidString(msg) {
		t.Fatalf("cut split a character: %q", msg)
	}
}

func TestFailureMessageBCutsALongHarnessNameOnTheFirstLine(t *testing.T) {
	msg := FailureMessage(strings.Repeat("h", 300), false, &HarnessError{Kind: "error", Text: "boom"}, "")
	for _, line := range strings.Split(msg, "\n") {
		if n := utf8.RuneCountInString(line); n > wire.MaxLine {
			t.Fatalf("line of %d runes: %q", n, line)
		}
	}
	if !strings.HasPrefix(msg, "*walkie:* hhh") {
		t.Fatalf("first line lost its marker: %q", msg)
	}
}

func TestFailureMessageBWithNilRecordIsEmpty(t *testing.T) {
	if msg := FailureMessage("Codex", false, nil, "codex resume x"); msg != "" {
		t.Fatalf("got %q, want empty", msg)
	}
}

func TestFailureMessageAWithoutErrorHasNoLastErrorLine(t *testing.T) {
	msg := FailureMessage("Claude Code", true, nil, "claude --resume abc")
	want := "*walkie:* Claude Code stopped.\n\n- start it again: claude --resume abc"
	if msg != want {
		t.Fatalf("got %q, want %q", msg, want)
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

func TestFailureMessageAWithoutResumeHasNoStartLine(t *testing.T) {
	msg := FailureMessage("OpenCode", true, &HarnessError{Kind: "auth"}, "")
	want := "*walkie:* OpenCode stopped.\n\n- last error: auth"
	if msg != want {
		t.Fatalf("got %q, want %q", msg, want)
	}
	if bare := FailureMessage("OpenCode", true, nil, ""); bare != "*walkie:* OpenCode stopped." {
		t.Fatalf("bare A is %q", bare)
	}
}

func TestFailureMessageAResumeLineIsWhatExitPrints(t *testing.T) {
	cases := map[string]string{
		"Claude Code": "claude",
		"Codex":       "codex",
		"OMP":         "omp",
		"pi":          "pi",
		"OpenCode":    "opencode",
	}
	for name, program := range cases {
		got := HarnessResumeCommand(name, "sess-1")
		if want := ResumeFor(program, "sess-1"); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
		msg := FailureMessage(name, true, nil, got)
		if !strings.HasSuffix(msg, "\n- start it again: "+got) {
			t.Errorf("%s: message %q lacks the resume line", name, msg)
		}
	}
}

func TestFailureMessageAResumeCommandIsEmptyWhenUnknown(t *testing.T) {
	for _, c := range [][2]string{{"Agent", "x"}, {"", "x"}, {"Claude Code", ""}, {"Mystery", "x"}} {
		if got := HarnessResumeCommand(c[0], c[1]); got != "" {
			t.Errorf("harness %q id %q: got %q, want empty", c[0], c[1], got)
		}
	}
}

func TestFailureMessageACutsALongStartAgainLine(t *testing.T) {
	resume := HarnessResumeCommand("Claude Code", strings.Repeat("a", 128))
	msg := FailureMessage("Claude Code", true, nil, resume)
	for _, line := range strings.Split(msg, "\n") {
		if n := utf8.RuneCountInString(line); n > wire.MaxLine {
			t.Fatalf("line of %d runes, want at most %d: %q", n, wire.MaxLine, line)
		}
	}
	last := msg[strings.LastIndex(msg, "\n")+1:]
	if !strings.HasPrefix(last, "- start it again: claude") {
		t.Fatalf("start-again line lost its head: %q", last)
	}
}
