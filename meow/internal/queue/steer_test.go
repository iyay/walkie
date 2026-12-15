package queue

import (
	"context"
	"testing"

	"walkie/internal/wire"
)

// Only a plain text whose first word is the steer word is a steer, and the agent gets only the
// text after the word.
func TestSteerOrderReadsTheWord(t *testing.T) {
	for _, tc := range []struct {
		name, in, text string
		ok             bool
	}{
		{"slash", "/steer stop and run the tests", "stop and run the tests", true},
		{"bare", "steer stop", "stop", true},
		{"colon", "steer: stop", "stop", true},
		{"colon with no space", "steer:stop", "stop", true},
		{"mixed case", "STeer Stop now", "Stop now", true},
		{"next line", "steer\nstop and\nrun the tests", "stop and\nrun the tests", true},
		{"colon then next line", "steer:\nstop", "stop", true},
		{"extra spaces", "   steer    stop  ", "stop", true},
		{"empty", "steer", "", true},
		{"empty with colon and spaces", " /steer:  \n ", "", true},
		{"a longer word", "steering wheel", "", false},
		{"word later", "please steer this", "", false},
		{"empty message", "", "", false},
		{"unicode after", "steer berhenti dulu ya 🙏", "berhenti dulu ya 🙏", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, ok := SteerOrder(wire.InMsg{Text: tc.in})
			if ok != tc.ok || text != tc.text {
				t.Fatalf("SteerOrder(%q) = %q, %v; want %q, %v", tc.in, text, ok, tc.text, tc.ok)
			}
		})
	}
}

// A steer with media or a forward is a normal order. A swipe-reply is still a steer.
func TestSteerOrderSkipsMediaAndForwards(t *testing.T) {
	fetch := func(context.Context) ([]byte, error) { return nil, nil }
	for name, m := range map[string]wire.InMsg{
		"photo":   {Text: "steer stop", Image: fetch},
		"voice":   {Text: "steer stop", Voice: fetch},
		"file":    {Text: "steer stop", Attachment: &wire.Attachment{}},
		"forward": {Text: "steer stop", Forwarded: true},
	} {
		if _, ok := SteerOrder(m); ok {
			t.Fatalf("%s: read as a steer", name)
		}
	}
	if text, ok := SteerOrder(wire.InMsg{Text: "steer stop", Quoted: "Q1"}); !ok || text != "stop" {
		t.Fatalf("swipe-reply = %q, %v; want a steer", text, ok)
	}
}
