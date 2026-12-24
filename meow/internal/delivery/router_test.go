package delivery

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"walkie/internal/wire"
)

// fakeSessions writes state/sessions/<n>/ for each session: seen how long ago (or not live
// with stopped), the ids it sent, and its group.
type fakeSession struct {
	n         int
	seenAgo   time.Duration
	stopped   bool
	sent      []string
	group     string
	workspace string
	role      string
}

func writeSessions(t *testing.T, now time.Time, ss ...fakeSession) string {
	t.Helper()
	state := t.TempDir()
	for _, s := range ss {
		d := filepath.Join(state, "sessions", strconv.Itoa(s.n))
		os.MkdirAll(d, 0o700)
		os.WriteFile(filepath.Join(d, "seen"), []byte(strconv.FormatInt(now.Add(-s.seenAgo).Unix(), 10)), 0o600)
		ids := ""
		for _, id := range s.sent {
			ids += id + "\n"
		}
		os.WriteFile(filepath.Join(d, "sent-ids"), []byte(ids), 0o600)
		if s.group != "" {
			os.WriteFile(filepath.Join(d, "group"), []byte(s.group+"\n"), 0o600)
		}
		if s.workspace != "" {
			os.WriteFile(filepath.Join(d, "workspace"), []byte(s.workspace+"\n"), 0o600)
		}
		if s.role != "" {
			os.WriteFile(filepath.Join(d, "role"), []byte(s.role+"\n"), 0o600)
		}
		if s.stopped {
			os.WriteFile(filepath.Join(d, "stop"), nil, 0o600)
		}
	}
	return state
}

func one(t *testing.T, got []Routed, n int, kind, text string) {
	t.Helper()
	if len(got) != 1 || got[0].N != n || got[0].Kind != kind || got[0].Text != text {
		t.Fatalf("want one %d %s %q, got %+v", n, kind, text, got)
	}
}

func TestRouteGroupsAndReactions(t *testing.T) {
	now := time.Now()
	st := ReadSessions(writeSessions(t, now,
		fakeSession{n: 3, seenAgo: time.Minute, sent: []string{"OWN"}, group: "120363000000000003@g.us"},
		fakeSession{n: 4, seenAgo: time.Minute},
	), now)
	g := wire.InMsg{Kind: "message", Chat: "120363000000000003@g.us", ID: "G1", Text: "@4 gas", Written: 500}
	// In a group a @k is just text: the group already names the session.
	got := Route(st, g)
	one(t, got, 3, "ORDER", "@4 gas")
	// The agent sees when the user wrote a scheduled message.
	if got[0].Written != 500 {
		t.Fatalf("an order written at 500 reads %d", got[0].Written)
	}
	// "?" in a group asks that group's session only.
	g.Text = " ? "
	got = Route(st, g)
	one(t, got, 3, "STATUS", " ? ")
	// A "?" asks about now, whenever it was written.
	if got[0].Written != 0 {
		t.Fatalf("a status question reads written %d, want none", got[0].Written)
	}
	// A document is an order with its file, and a swipe reply names the message it quotes.
	got = Route(st, wire.InMsg{Kind: "message", Chat: g.Chat, ID: "G3", Text: "summarize", Quoted: "OWN",
		Attachment: &wire.Attachment{Kind: "document", Path: "/media/file"}})
	one(t, got, 3, "ORDER", "summarize")
	if got[0].Attachment == nil || got[0].Attachment.Path != "/media/file" {
		t.Fatalf("the order lost its file: %+v", got[0])
	}
	if got[0].Quoted != "OWN" {
		t.Fatalf("the reply quotes %q, want OWN", got[0].Quoted)
	}
	g.ID = "OWN"
	if got := Route(st, g); len(got) != 0 {
		t.Fatalf("own group message routed %+v", got)
	}
	other := wire.InMsg{Kind: "message", Chat: "120363999999999999@g.us", ID: "G2", Text: "hi"}
	if got := Route(st, other); len(got) != 0 {
		t.Fatalf("unknown group routed %+v", got)
	}
	r := Route(st, wire.InMsg{Kind: "reaction", ID: "R1", Target: "OWN", Text: "👍"})
	if len(r) != 1 || r[0].N != 3 || r[0].Kind != "REACTION" || r[0].Target != "OWN" {
		t.Fatalf("reaction %+v", r)
	}
	if got := Route(st, wire.InMsg{Kind: "reaction", ID: "R2", Target: "NOPE", Text: "👍"}); len(got) != 0 {
		t.Fatalf("reaction on a stranger's message routed %+v", got)
	}
	if got := Route(st, wire.InMsg{Kind: "reaction", ID: "R3", Target: "OWN", Text: ""}); len(got) != 0 {
		t.Fatalf("removed reaction routed %+v", got)
	}
}

func TestLivenessFallsBackToTheFolderTime(t *testing.T) {
	now := time.Now()
	state := writeSessions(t, now, fakeSession{n: 1, seenAgo: time.Minute}, fakeSession{n: 2, seenAgo: time.Minute}, fakeSession{n: 3, seenAgo: time.Minute})
	// A start in progress has no seen yet; a touch in progress leaves it empty for a moment.
	os.Remove(filepath.Join(state, "sessions", "1", "seen"))
	os.WriteFile(filepath.Join(state, "sessions", "2", "seen"), nil, 0o600)
	os.WriteFile(filepath.Join(state, "sessions", "3", "seen"), []byte("garbage"), 0o600)
	if st := ReadSessions(state, now); len(st.Live) != 3 {
		t.Fatalf("live %v", st.Live)
	}
	// An old folder with no seen is dead, as in walkie_seen.
	old := now.Add(-7 * time.Hour)
	os.Chtimes(filepath.Join(state, "sessions", "1"), old, old)
	if st := ReadSessions(state, now); len(st.Live) != 2 || st.Live[0] != 2 {
		t.Fatalf("live after old folder %v", st.Live)
	}
}
