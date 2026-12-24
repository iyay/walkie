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
