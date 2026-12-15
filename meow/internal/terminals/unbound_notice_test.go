package terminals

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestUnboundNoticeErrorLines(t *testing.T) {
	long := "Error: " + strings.Repeat("é", 300)
	cases := []struct {
		name   string
		screen string
		want   []string
	}{
		{"empty screen", "", nil},
		{"no error", "welcome to pi\n~/skills (main)\n", nil},
		{"each word in any case", "an ERROR here\nbuild Failed\nfile NOT FOUND\nplease LOGIN\nno Api Key\nAccess Denied\n",
			[]string{"an ERROR here", "build Failed", "file NOT FOUND"}},
		{"styled pi screen", "\x1b[31m Error: No API key found for the selected model.\x1b[0m\n Use /login to log into a provider.\n─────\n 0.0%/0 (auto)\n",
			[]string{"Error: No API key found for the selected model.", "Use /login to log into a provider."}},
		{"long line is cut", long + "\n", []string{string([]rune(long)[:UnboundLineMax])}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := UnboundErrorLines(c.screen)
			if strings.Join(got, "|") != strings.Join(c.want, "|") {
				t.Fatalf("lines = %q, want %q", got, c.want)
			}
			for _, l := range got {
				if utf8.RuneCountInString(l) > UnboundLineMax {
					t.Fatalf("line has %d characters, more than %d", utf8.RuneCountInString(l), UnboundLineMax)
				}
			}
		})
	}
}

func TestUnboundNoticeText(t *testing.T) {
	cases := []struct {
		name    string
		facts   UnboundFacts
		want    []string
		notWant []string
	}{
		{"error lines are quoted", UnboundFacts{Harness: "pi", Terminal: "rex", Readable: true,
			Screen: "Error: No API key found\nsecret token abc123\n", Choices: "*Harness*\n`claude`"},
			[]string{"The pi agent has not joined after 3 minutes.", "Its rex terminal shows:\n> Error: No API key found", "*Harness*\n`claude`"},
			[]string{"abc123"}},
		{"readable screen with no error", UnboundFacts{Harness: "pi", Terminal: "tmux", Readable: true, Screen: "all fine\n", Choices: "pick"},
			[]string{"Its tmux terminal shows no error. Check it there.", "pick"}, []string{"all fine"}},
		{"unreadable pane", UnboundFacts{Harness: "OMP", Terminal: "herdr", Choices: "pick"},
			[]string{"walkie cannot read its herdr terminal. Check it there."}, nil},
		{"gone terminal", UnboundFacts{Harness: "pi", Terminal: "rex", Gone: true, Choices: "pick"},
			[]string{"Its rex terminal is closed, so the agent stopped before it could join."}, []string{"Check it there"}},
		{"one harness", UnboundFacts{Harness: "pi", Terminal: "rex", Readable: true, Screen: "Error: no key\n", OneHarness: true, Choices: "pick"},
			[]string{"No other harness is installed here, so this group goes back to the archive.",
				"Fix it in that terminal, then unarchive this group and send /start."}, []string{"pick"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := UnboundNotice(c.facts)
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("notice lacks %q:\n%s", w, got)
				}
			}
			for _, w := range c.notWant {
				if strings.Contains(got, w) {
					t.Errorf("notice holds %q:\n%s", w, got)
				}
			}
		})
	}
}
