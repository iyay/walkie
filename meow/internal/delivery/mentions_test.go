package delivery

import "testing"

// A mention of a session's group must read as that session's number, and nothing else in the
// text may change.
func TestMentionNamesSessionGroup(t *testing.T) {
	st := SessionState{Group: map[string]int{"1203@g.us": 6, "1204@g.us": 7, "1205@g.us": 8}, Name: map[int]string{8: "lucida"}}
	cases := []struct{ name, in, want string }{
		{"session group", "kabarin @1203@g.us kalo udah land", "kabarin #6 kalo udah land"},
		{"named session group", "kabarin @1205@g.us kalo udah land", "kabarin #8 lucida kalo udah land"},
		{"named and old together", "@1205@g.us sama @1203@g.us", "#8 lucida sama #6"},
		{"group no session owns", "lihat @9999@g.us dulu", "lihat @9999@g.us dulu"},
		{"person mention", "tanya @6281234@s.whatsapp.net dan @6281234", "tanya @6281234@s.whatsapp.net dan @6281234"},
		{"two mentions", "@1203@g.us sama @1204@g.us", "#6 sama #7"},
		{"punctuation after", "kabarin @1203@g.us, terus @1204@g.us.", "kabarin #6, terus #7."},
		{"no mention", "biasa aja", "biasa aja"},
		{"empty", "", ""},
	}
	for _, c := range cases {
		if got := NamedMentions(st, c.in); got != c.want {
			t.Errorf("%s: NamedMentions(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}
