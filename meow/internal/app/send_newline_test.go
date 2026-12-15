package app

import (
	"io"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/outbound"
	"walkie/internal/wire"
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
}

// newlineCases are the inputs the plan names. turned says whether the note must print.
var newlineCases = []struct {
	name, in, want string
	turned         bool
}{
	{"literal only", `a\nb`, "a\nb", true},
	{"blank line", `a\n\nb`, "a\n\nb", true},
	{"carriage return", `a\r\nb`, "a\nb", true},
	{"real break keeps the literal", "a\nb\\nc", "a\nb\\nc", false},
	{"no newline", "plain text", "plain text", false},
	{"lone backslash", `a\b`, `a\b`, false},
	{"two backslashes", `a\\nb`, `a\` + "\n" + `b`, true},
	{"only a newline", `\n`, "", true},
}

// Each text is turned only when it holds no real break, and the note says so only then.
func TestSendNewlineRules(t *testing.T) {
	for _, tc := range newlineCases {
		t.Run(tc.name, func(t *testing.T) {
			if got, turned := outbound.LiteralBreaks(tc.in); got != tc.want || turned != tc.turned {
				t.Fatalf("outbound.LiteralBreaks(%q) = %q, %v, want %q, %v", tc.in, got, turned, tc.want, tc.turned)
			}
		})
	}
}

// The push text follows the same list as the message, note included.
func TestSendNewlineRulesForThePushText(t *testing.T) {
	for _, tc := range newlineCases {
		t.Run(tc.name, func(t *testing.T) {
			var errOut strings.Builder
			c := &cli{Env: clienv.Env{Dir: t.TempDir(), Out: io.Discard, Err: &errOut}}
			opt, code := outbound.ParseSend(&c.Env, []string{"1", "hello", tc.in})
			if code != 0 || opt.Note != tc.want {
				t.Fatalf("push text %q (code %d), want %q", opt.Note, code, tc.want)
			}
			if noted := strings.Contains(errOut.String(), "note:"); noted != tc.turned {
				t.Fatalf("note printed %v, want %v (stderr %q)", noted, tc.turned, errOut.String())
			}
		})
	}
}

// A text of only \n is empty once turned, so it is refused like an empty text.
func TestSendRefusesALiteralNewlineAlone(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	code, _, errOut := runTestCLI(t, dir, "send", "1", `\n`)
	if code != 2 || !strings.Contains(errOut, "usage: walkie send") || len(wa.sent) != 0 {
		t.Fatalf("exit %d, err %q, sent %q, want the empty-text refusal", code, errOut, wa.sent)
	}
}

// The length limit counts the text after the change, since that is what goes out.
func TestSendChecksTheLengthAfterTheChange(t *testing.T) {
	_, wa, dir, _ := sendTestSession(t)
	// Each \n is two characters before the change and one after.
	text := strings.Repeat(`a\n`, wire.MaxText/2)
	code, out, errOut := runTestCLI(t, dir, "send", "1", text)
	if code != 0 || len(wa.sent) != 1 {
		t.Fatalf("exit %d (out %q err %q), want the turned text sent", code, out, errOut)
	}
}
