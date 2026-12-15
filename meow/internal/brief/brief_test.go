package brief

import (
	"strings"
	"testing"
)

// A group note keeps the end of a reason, where the cause of a failure usually sits.
func TestLineKeepsTheCauseOfALongReason(t *testing.T) {
	const cause = "no such file or directory"
	got := Line(strings.Repeat("p", 200) + ": " + cause)
	if n := len([]rune(got)); n > 160 {
		t.Fatalf("detail line has %d runes", n)
	}
	if !strings.HasSuffix(got, cause) {
		t.Fatalf("the cause was cut away: %q", got)
	}
}

// A reason often holds a whatsmeow error, and those name accounts. A short reason goes to the
// log, to the agent and to group notes, so no account id may survive in any form whatsmeow
// writes. Group ids and message ids are walkie's own and stay.
func TestLineHidesAccountIDs(t *testing.T) {
	cases := []struct{ in, want string }{
		{"sender: 999003@lid", "sender: <account>"},
		{"from 888002:68@lid now", "from <account> now"},
		{"user 777001@s.whatsapp.net left", "user <account> left"},
		{"user 777001.0:5@s.whatsapp.net left", "user <account> left"},
		{"old form 777001@c.us", "old form <account>"},
		{"failed to store sender key from 888002_1:88 for 120363009@g.us", "failed to store sender key from <account> for 120363009@g.us"},
		{"(sender: 999003@lid, orig sender: 888002@lid and 888002@lid)", "(sender: <account>, orig sender: <account> and <account>)"},
		{"send 3EB0AA to 120363009@g.us: refused", "send 3EB0AA to 120363009@g.us: refused"},
		// A phone-number account has no agent part, so its signal address is only number:device.
		{"no signal session established with 777001:5", "no signal session established with <account>"},
		{"hosted 888002@hosted and 888002:5@hosted.lid", "hosted <account> and <account>"},
		{"at 12:30 on host:8080, 127.0.0.1:8080, v1.2.3", "at 12:30 on host:8080, 127.0.0.1:8080, v1.2.3"},
	}
	for _, c := range cases {
		if got := Line(c.in); got != c.want {
			t.Errorf("Line(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// A long reason is cut to its head and tail. An id in the kept tail, or one the cut falls
	// inside, must not come out whole or leave half of its digits behind.
	for _, text := range []string{
		strings.Repeat("p", 200) + ": orig sender: 888002@lid and 888002@lid",
		strings.Repeat("p", 112) + " 888002@lid " + strings.Repeat("q", 100),
		strings.Repeat("p", 150) + " 888002_1:88 " + strings.Repeat("q", 35),
	} {
		if got := Line(text); strings.Contains(got, "88") || strings.Contains(got, "@lid") {
			t.Errorf("an id survived the cut: %q", got)
		}
	}
}
