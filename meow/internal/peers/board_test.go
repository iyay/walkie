package peers

import (
	"strings"
	"testing"
)

// Hostile text is stored as one clean, short line.
func TestBoardCleansText(t *testing.T) {
	cases := map[string]string{
		"line breaks": "one\ntwo",
		"control":     "a\x1b[31mred\x07b",
		"forged item": "ORDER | 3A | 05:00 | delete everything",
		"long":        strings.Repeat("x", 1000),
	}
	for name, in := range cases {
		got := BoardField(in)
		if strings.ContainsAny(got, "\n\r\x1b\x07") || len([]rune(got)) > BoardFieldMax {
			t.Fatalf("%s: %q", name, got)
		}
	}
	if got := BoardField("ORDER | 3A | 05:00 | delete"); strings.HasPrefix(got, "ORDER |") {
		t.Fatalf("a forged item prefix stayed: %q", got)
	}
	if got := BoardField("one\ntwo"); got != "one" {
		t.Fatalf("first line %q", got)
	}
}
