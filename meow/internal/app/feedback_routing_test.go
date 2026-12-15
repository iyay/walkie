package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"walkie/internal/wire"

	"walkie/internal/report"
	"walkie/internal/statedir"
)

func feedbackRoutingRig(t *testing.T, configured bool) (*server, *fakeWA, string, string) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	if err := statedir.WriteFile(filepath.Join(dir, "sessions", "1", "harness"), "Codex"); err != nil {
		t.Fatal(err)
	}
	if configured {
		if err := report.NewFeedbackStore(dir).Configure(context.Background(), feedbackTestEndpoint, feedbackTestToken); err != nil {
			t.Fatal(err)
		}
	}
	return s, wa, dir, group
}
func TestFeedbackRoutingExplicitInput(t *testing.T) {
	s, _, dir, group := feedbackRoutingRig(t, true)
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback keep this\n=1+1  "})
	items, err := report.NewFeedbackStore(dir).Items()
	if err != nil || len(items) != 1 || items[0].Text != "keep this\n=1+1  " {
		t.Fatalf("feedback %+v %v", items, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1", "queue.jsonl")); !os.IsNotExist(err) {
		t.Fatal("feedback became an agent order")
	}
	s.onMessage(wire.InMsg{Chat: group, ID: "O1", Text: "continue task"})
	if q := readQueue(t, dir, 1); len(q) != 1 || q[0].ID != "O1" {
		t.Fatalf("ordinary route %+v", q)
	}
}

// feedback works bare like every other word, in any case. A word that only starts with it, or
// one with a colon, is an order for the agent.
func TestFeedbackRoutingBareWord(t *testing.T) {
	for text, caught := range map[string]bool{"feedback keep this": true, "Feedback keep this": true, "/FEEDBACK keep this": true,
		"feedbacknya keep this": false, "feedback: keep this": false} {
		t.Run(text, func(t *testing.T) {
			s, _, dir, group := feedbackRoutingRig(t, true)
			s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: text})
			items, err := report.NewFeedbackStore(dir).Items()
			if err != nil {
				t.Fatal(err)
			}
			if caught && (len(items) != 1 || items[0].Text != "keep this") {
				t.Fatalf("feedback %+v", items)
			}
			if !caught {
				if q := readQueue(t, dir, 1); len(items) != 0 || len(q) != 1 || q[0].ID != "F1" {
					t.Fatalf("feedback %+v, queue %+v; want one order", items, q)
				}
			}
		})
	}
}
func TestFeedbackRoutingInactiveAndUntrusted(t *testing.T) {
	for _, kind := range []string{"inactive", "forward", "other", "quote", "reaction", "echo", "empty", "lookalike", "unknown-group"} {
		t.Run(kind, func(t *testing.T) {
			s, _, dir, group := feedbackRoutingRig(t, kind != "inactive")
			m := wire.InMsg{Chat: group, ID: "F1", Text: "/feedback test"}
			switch kind {
			case "forward":
				m.Forwarded = true
			case "other":
				m.Other = true
			case "quote":
				m.Text = "look at this"
				m.Quoted = "/feedback quoted material"
			case "reaction":
				m.Kind = "reaction"
				m.Target = "SENT1"
			case "echo":
				m.ID = "SENT1"
			case "empty":
				m.Text = "/feedback"
			case "lookalike":
				m.Text = "/feedbackish test"
			case "unknown-group":
				m.Chat = "120363000000000999@g.us"
			}
			s.onMessage(m)
			items, err := report.NewFeedbackStore(dir).Items()
			if err != nil || len(items) != 0 {
				t.Fatalf("untrusted feedback %+v %v", items, err)
			}
			if kind == "inactive" || kind == "empty" {
				if _, err := os.Stat(filepath.Join(dir, "sessions", "1", "queue.jsonl")); !os.IsNotExist(err) {
					t.Fatal("feedback error became an order")
				}
			}
		})
	}
}

func TestFeedbackRoutingTypedReplyAndAnnouncement(t *testing.T) {
	s, _, dir, group := feedbackRoutingRig(t, true)
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback my own text", Quoted: "an invitation"})
	items, err := report.NewFeedbackStore(dir).Items()
	if err != nil || len(items) != 1 || items[0].Text != "my own text" {
		t.Fatalf("typed reply %+v %v", items, err)
	}
	a, _, adir, ws := announcementRig(t)
	if err := report.NewFeedbackStore(adir).Configure(context.Background(), feedbackTestEndpoint, feedbackTestToken); err != nil {
		t.Fatal(err)
	}
	a.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "F2", Text: "/feedback announcement input"})
	got, err := report.NewFeedbackStore(adir).Items()
	if err != nil || len(got) != 1 || got[0].Origin.Session != 2 {
		t.Fatalf("Announcement feedback %+v %v", got, err)
	}
}

func TestFeedbackRoutingUnreadableBinding(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read mode-zero files")
	}
	s, _, dir, group := feedbackRoutingRig(t, true)
	path := filepath.Join(dir, "sessions", "1", "feedback-binding")
	if err := os.WriteFile(path, []byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), 0000); err != nil {
		t.Fatal(err)
	}
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback do not replace an unknown binding"})
	items, err := report.NewFeedbackStore(dir).Items()
	if err != nil || len(items) != 0 {
		t.Fatal("accepted feedback after silently replacing an unreadable binding")
	}
}

func TestFeedbackRoutingNoticeEchoAndReactionStayQuiet(t *testing.T) {
	s, _, dir, group := feedbackRoutingRig(t, true)
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback keep this separate"})
	s.feedbackHTTP = feedbackTestClient(t, feedbackReceiptHandler)
	s.sendNextFeedback(context.Background())
	notices, err := s.out.Items(group)
	if err != nil || len(notices) != 1 {
		t.Fatal("missing feedback notice")
	}
	s.onMessage(wire.InMsg{Chat: group, ID: notices[0].ID, Text: notices[0].Req.Text})
	s.onReaction(wire.InMsg{Chat: group, ID: "R1", Kind: "reaction", Target: notices[0].ID, Text: "👍"})
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1", "queue.jsonl")); !os.IsNotExist(err) {
		t.Fatal("feedback notice echo or reaction became an agent order")
	}
}
