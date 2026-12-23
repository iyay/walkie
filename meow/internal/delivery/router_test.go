package delivery

import (
	"context"
	"encoding/json"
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

func selfMsg(text string) wire.InMsg {
	return wire.InMsg{Kind: "message", Chat: "62800000001@s.whatsapp.net", ID: "M1", Text: text}
}

func one(t *testing.T, got []Routed, n int, kind, text string) {
	t.Helper()
	if len(got) != 1 || got[0].N != n || got[0].Kind != kind || got[0].Text != text {
		t.Fatalf("want one %d %s %q, got %+v", n, kind, text, got)
	}
}

func TestRouteLiveness(t *testing.T) {
	now := time.Now()
	st := ReadSessions(writeSessions(t, now,
		fakeSession{n: 1, seenAgo: time.Minute},
		fakeSession{n: 2, seenAgo: 7 * time.Hour}, // too long ago
		fakeSession{n: 3, seenAgo: time.Minute, stopped: true},
		fakeSession{n: 12, seenAgo: time.Minute},
	), now)
	if len(st.Live) != 2 || st.Live[0] != 1 || st.Live[1] != 12 {
		t.Fatalf("live %v", st.Live)
	}
}

func TestRouteDropsSelfChat(t *testing.T) {
	now := time.Now()
	two := ReadSessions(writeSessions(t, now,
		fakeSession{n: 2, seenAgo: time.Minute, sent: []string{"S2"}, group: "120363000000000002@g.us"},
		fakeSession{n: 12, seenAgo: time.Minute, sent: []string{"S12"}},
	), now)
	solo := ReadSessions(writeSessions(t, now, fakeSession{n: 7, seenAgo: time.Minute}), now)
	// The self chat is no longer a channel: no text, @k, #k, "?", swipe-reply or hint in it
	// reaches any session, even when only one session is live.
	for _, st := range []SessionState{two, solo} {
		for _, text := range []string{"halo", "@12 lanjut", "#2 cek", " ? ", "hint off", "[claude @2 · x]\nhi"} {
			for _, quoted := range []string{"", "S12"} {
				m := selfMsg(text)
				m.Quoted = quoted
				if got := Route(st, m); len(got) != 0 {
					t.Fatalf("self chat %q (quote %q) routed %+v", text, quoted, got)
				}
			}
		}
	}
	pic := selfMsg("[image /m/a.jpg] @12 liat")
	pic.Image = func(context.Context) ([]byte, error) { return nil, nil }
	if got := Route(two, pic); len(got) != 0 {
		t.Fatalf("self chat photo routed %+v", got)
	}
}

func TestRouteGroupsAndReactions(t *testing.T) {
	now := time.Now()
	st := ReadSessions(writeSessions(t, now,
		fakeSession{n: 3, seenAgo: time.Minute, sent: []string{"OWN"}, group: "120363000000000003@g.us"},
		fakeSession{n: 4, seenAgo: time.Minute},
	), now)
	g := wire.InMsg{Kind: "message", Chat: "120363000000000003@g.us", ID: "G1", Text: "@4 gas"}
	// In a group a @k is just text: the group already names the session.
	one(t, Route(st, g), 3, "ORDER", "@4 gas")
	// "?" in a group asks that group's session only.
	g.Text = " ? "
	one(t, Route(st, g), 3, "STATUS", " ? ")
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

func TestRouteGroupMedia(t *testing.T) {
	now := time.Now()
	st := ReadSessions(writeSessions(t, now, fakeSession{n: 1, seenAgo: time.Minute, group: "G1@g.us"}, fakeSession{n: 2, seenAgo: time.Minute}), now)
	photo := func(text string) wire.InMsg {
		m := wire.InMsg{Kind: "message", Chat: "G1@g.us", ID: "P1", Text: text}
		m.Image = func(context.Context) ([]byte, error) { return nil, nil }
		return m
	}
	one(t, Route(st, photo("[image /m/a.jpg] ?")), 1, "STATUS", "[image /m/a.jpg] ?")
	// In a group a @k in the caption is just text.
	one(t, Route(st, photo("[image /m/a.jpg] @2 liat")), 1, "ORDER", "[image /m/a.jpg] @2 liat")
}

func TestForwardedRouting(t *testing.T) {
	now := time.Now()
	st := ReadSessions(writeSessions(t, now, fakeSession{n: 1, seenAgo: time.Minute, sent: []string{"S1"}, group: "G1@g.us"}, fakeSession{n: 2, seenAgo: time.Minute}), now)
	for _, body := range []string{"@2 run", "#2 run", "?", "hint off", "[codex @1 · work] hello"} {
		raw, _ := json.Marshal(map[string]any{"kind": "message", "chat": "G1@g.us", "id": "F1", "text": body, "forwarded": true})
		var m wire.InMsg
		json.Unmarshal(raw, &m)
		got := Route(st, m)
		one(t, got, 1, "REFERENCE", body)
		b, _ := json.Marshal(got[0])
		var fields map[string]any
		json.Unmarshal(b, &fields)
		if fields["forwarded"] != true {
			t.Fatalf("provenance lost: %s", b)
		}
		m.Chat = "62800000001@s.whatsapp.net"
		if got := Route(st, m); len(got) != 0 {
			t.Fatalf("forwarded self chat %q routed %+v", body, got)
		}
	}
}

func TestRouteInboundAttachmentCaptions(t *testing.T) {
	now := time.Now()
	st := ReadSessions(writeSessions(t, now, fakeSession{n: 1, seenAgo: time.Minute, group: "G1@g.us"}, fakeSession{n: 2, seenAgo: time.Minute}), now)
	for _, kind := range []string{"video", "document"} {
		text := "[" + kind + " /media/file] @2 summarize"
		m := wire.InMsg{Kind: "message", Chat: "G1@g.us", ID: "A1", Text: text, Attachment: &wire.Attachment{Kind: kind, Path: "/media/file"}}
		one(t, Route(st, m), 1, "ORDER", text)
		m.Forwarded = true
		one(t, Route(st, m), 1, "REFERENCE", text)
	}
}

func TestRouteKeepsTheQuotedMessage(t *testing.T) {
	// A swipe-reply names the message it quotes, so the agent can tell which question an
	// answer is for.
	now := time.Now()
	st := ReadSessions(writeSessions(t, now, fakeSession{n: 2, seenAgo: time.Minute, sent: []string{"Q1"}, group: "120363000000000002@g.us"}), now)
	got := Route(st, wire.InMsg{Chat: "120363000000000002@g.us", ID: "M1", Text: "👍", Quoted: "Q1"})
	if len(got) != 1 || got[0].Kind != "ORDER" || got[0].Quoted != "Q1" {
		t.Fatalf("routed %+v, want one ORDER quoting Q1", got)
	}
}

// The agent sees when the user wrote a scheduled message. A "?" asks about now, whenever it was
// written, so it says nothing of that.
func TestRouteKeepsWhenAScheduledMessageWasWritten(t *testing.T) {
	t.Parallel()
	const group = "120363000000000001@g.us"
	st := SessionState{Group: map[string]int{group: 1}}
	for _, tc := range []struct {
		text      string
		forwarded bool
		kind      string
		want      int64
	}{
		{"lanjut", false, "ORDER", 500},
		{"lanjut", true, "REFERENCE", 500},
		{"?", false, "STATUS", 0},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			got := Route(st, wire.InMsg{Kind: "message", Chat: group, ID: "M1", Text: tc.text, Time: 900, Written: 500, Forwarded: tc.forwarded})
			one(t, got, 1, tc.kind, tc.text)
			if got[0].Written != tc.want || got[0].Time != 900 {
				t.Errorf("written %d at %d, want %d at 900", got[0].Written, got[0].Time, tc.want)
			}
		})
	}
}
