package app

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"walkie/internal/delivery"
	"walkie/internal/permission"
	"walkie/internal/report"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

func TestFeedbackSendDeliveredInvitation(t *testing.T) {
	s, wa, dir, group := feedbackRoutingRig(t, true)
	if err := recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "work"}}); err != nil {
		t.Fatal(err)
	}
	r := s.handle(wire.Request{Cmd: "send", To: group, Text: "finished", Parts: map[string]string{"progress": "move", "close": "done", "feedback-invite": "1", "feedback-language": "id", "feedback-text": "Ada yang bikin ribet? Kirim /feedback diikuti ceritanya. Boleh skip."}})
	if !r.OK {
		t.Fatal(r.Error)
	}
	if len(wa.sent) != 1 {
		t.Fatalf("invited before callback: %q", wa.sent)
	}
	if r.AfterAnswer != nil {
		r.AfterAnswer()
	}
	if len(wa.sent) != 2 || !strings.Contains(wa.sent[1], group+" Ada yang bikin ribet?") {
		t.Fatalf("no localized invitation: %q", wa.sent)
	}
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O2", Text: "more work"}})
	r = s.handle(wire.Request{Cmd: "send", To: group, Text: "finished again", Parts: map[string]string{"progress": "move", "close": "done", "feedback-invite": "1"}})
	if r.AfterAnswer != nil {
		r.AfterAnswer()
	}
	if len(wa.sent) != 3 {
		t.Fatalf("cooldown repeated: %q", wa.sent)
	}
	s.onMessage(wire.InMsg{Chat: group, ID: "F1", Text: "/feedback still available"})
	items, err := report.NewFeedbackStore(dir).Items()
	if err != nil || len(items) != 1 {
		t.Fatalf("cooldown blocked manual feedback: %+v %v", items, err)
	}
}

func TestFeedbackSendCLI(t *testing.T) {
	s, wa, dir, _ := feedbackRoutingRig(t, true)
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "work"}})
	serveTest(t, s, dir)
	code, out, errOut := runTestCLI(t, dir, "send", "1", "--done", "--feedback-invite", "--feedback-language", "id", "--feedback-text", "Ada feedback? Kirim /feedback ceritanya. Boleh skip.", "Selesai.")
	if code != 0 || len(wa.sent) != 2 || !strings.Contains(wa.sent[1], "Ada feedback?") {
		t.Fatalf("CLI invite %d %q %q %q", code, out, errOut, wa.sent)
	}
	for _, args := range [][]string{{"--feedback-invite"}, {"--done", "--feedback-language", "../../id", "--feedback-text", "hello"}, {"--done", "--feedback-invite", "--feedback-language", "id", "--feedback-text", ""}} {
		code, _, _ := runTestCLI(t, dir, append(append([]string{"send", "1"}, args...), "answer")...)
		if code != 2 {
			t.Fatalf("invalid flags accepted: %q", args)
		}
	}
}

func TestFeedbackSendSkips(t *testing.T) {
	for _, kind := range []string{"off", "progress", "ask", "reaction", "notice", "no-order", "unconfigured", "uncertain", "stale-callback", "permission-after-answer", "invalid-localization"} {
		t.Run(kind, func(t *testing.T) {
			s, wa, dir, group := feedbackRoutingRig(t, kind != "unconfigured")
			order := delivery.Routed{Kind: "ORDER", ID: "O1", Text: "work"}
			if kind == "reaction" {
				order.Kind = "REACTION"
			}
			if kind != "no-order" {
				recordReadOrders(t, s, 1, []delivery.Routed{order})
			}
			parts := map[string]string{"progress": "move", "close": "done", "feedback-invite": "1"}
			switch kind {
			case "off":
				delete(parts, "feedback-invite")
			case "progress":
				delete(parts, "close")
			case "ask":
				parts["ask"] = "1"
				parts["close"] = "ask"
			case "notice":
				delete(parts, "progress")
			case "invalid-localization":
				parts["feedback-language"] = "../../id"
				parts["feedback-text"] = "hello"
			case "uncertain":
				wa.sendErr = context.DeadlineExceeded
			}
			r := s.handle(wire.Request{Cmd: "send", To: group, Text: "answer", Parts: parts})
			if kind == "stale-callback" {
				statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "feedback-binding"), "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
			}
			if kind == "permission-after-answer" {
				s.perms.Open[permission.PermKey{N: 1, ID: "P1"}] = make(chan string, 1)
			}
			before := len(wa.sent)
			if r.AfterAnswer != nil {
				r.AfterAnswer()
			}
			if len(wa.sent) != before {
				t.Fatalf("unexpected invitation %s: %q", kind, wa.sent)
			}
		})
	}
}
