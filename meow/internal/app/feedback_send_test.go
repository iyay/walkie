package app

import (
	"context"
	"fmt"
	"go.mau.fi/whatsmeow"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func TestFeedbackSendPendingQuestionOrPermission(t *testing.T) {
	for _, kind := range []string{"question", "permission"} {
		t.Run(kind, func(t *testing.T) {
			s, wa, _, group := feedbackRoutingRig(t, true)
			if kind == "question" {
				r := s.handle(wire.Request{Cmd: "send", To: group, Text: "Which option?", Parts: map[string]string{"progress": "move", "ask": "1", "close": "ask"}})
				if !r.OK {
					t.Fatal(r.Error)
				}
			} else {
				s.perms.Open[permission.PermKey{N: 1, ID: "P1"}] = make(chan string, 1)
			}
			recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "work"}})
			// A separate question still pending when a task ends must suppress the invitation.
			r := s.handle(wire.Request{Cmd: "send", To: group, Text: "finished", Parts: map[string]string{"progress": "move", "close": "done", "feedback-invite": "1"}})
			before := len(wa.sent)
			if r.AfterAnswer != nil {
				r.AfterAnswer()
			}
			if len(wa.sent) != before {
				t.Fatalf("interrupted pending %s: %q", kind, wa.sent)
			}
		})
	}
}

func TestFeedbackSendDeferredBinding(t *testing.T) {
	for _, rebound := range []bool{false, true} {
		t.Run(fmt.Sprint(rebound), func(t *testing.T) {
			s, wa, dir, group := feedbackRoutingRig(t, true)
			recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "work"}})
			s.limit = delivery.NewLimiter(1, 20, 60)
			s.limit.Allow(time.Now(), group)
			r := s.handle(wire.Request{Cmd: "send", To: group, Text: "finished", Parts: map[string]string{"progress": "move", "close": "done", "feedback-invite": "1"}})
			if !r.OK || r.Status != "queued" || len(wa.sent) != 0 {
				t.Fatalf("not deferred: %+v %q", r, wa.sent)
			}
			if rebound {
				statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "feedback-binding"), "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
			}
			s.limit = delivery.NewLimiter(60, 20, 60)
			it, _, _, _ := s.pickNext(time.Now())
			if it == nil {
				t.Fatal("no queued answer")
			}
			after := s.sendPicked(*it, nil, "", time.Now())
			if after != nil {
				after()
			}
			want := 2
			if rebound {
				want = 1
			}
			if len(wa.sent) != want {
				t.Fatalf("deferred binding sent %q", wa.sent)
			}
		})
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

func TestFeedbackSendOneFollowupAtBoundary(t *testing.T) {
	s, wa, dir, _, g := onboardingRig(t, false)
	if err := report.NewFeedbackStore(dir).Configure(context.Background(), feedbackTestEndpoint, feedbackTestToken); err != nil {
		t.Fatal(err)
	}
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "done", Parts: map[string]string{"progress": "move", "close": "done", "feedback-invite": "1", "tip": "quick-start"}})
	if r.AfterAnswer != nil {
		r.AfterAnswer()
	}
	if len(wa.sent) != 2 || !strings.Contains(wa.sent[1], g+" Was anything") {
		t.Fatalf("followups: %q", wa.sent)
	}
}

func TestFeedbackSendUncertainInviteDoesNotRepeat(t *testing.T) {
	s, wa, _, group := feedbackRoutingRig(t, true)
	for i := 0; i < 2; i++ {
		recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: fmt.Sprintf("O%d", i), Text: "work"}})
		r := s.handle(wire.Request{Cmd: "send", To: group, Text: "done", Parts: map[string]string{"progress": "move", "close": "done", "feedback-invite": "1"}})
		before := len(wa.sent)
		wa.sendErr = context.DeadlineExceeded
		if r.AfterAnswer != nil {
			r.AfterAnswer()
		}
		wa.sendErr = nil
		if i == 1 && len(wa.sent) != before {
			t.Fatal("uncertain invitation repeated")
		}
	}
}

func TestFeedbackSendQuestionReplyClearsPending(t *testing.T) {
	s, wa, _, g := feedbackRoutingRig(t, true)
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "Which option?", Parts: map[string]string{"progress": "move", "ask": "1", "close": "ask"}})
	if !r.OK || !s.perms.FeedbackInterrupted(s.dir, wa.user) {
		t.Fatal("question not pending")
	}
	s.onMessage(wire.InMsg{Chat: g, ID: "A1", Text: "Option A"})
	if s.perms.FeedbackInterrupted(s.dir, wa.user) {
		t.Fatal("answer left question pending")
	}
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "A1", Text: "Option A"}})
	r = s.handle(wire.Request{Cmd: "send", To: g, Text: "done", Parts: map[string]string{"progress": "move", "close": "done", "feedback-invite": "1"}})
	if r.AfterAnswer != nil {
		r.AfterAnswer()
	}
	if len(wa.sent) != 3 {
		t.Fatalf("completion after reply: %q", wa.sent)
	}
}

func TestFeedbackSendReactionAnswersPendingQuestion(t *testing.T) {
	s, wa, _, g := feedbackRoutingRig(t, true)
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "work"}})
	q := s.handle(wire.Request{Cmd: "send", To: g, Text: "Proceed?", Parts: map[string]string{"progress": "move", "ask": "1"}})
	s.onReaction(wire.InMsg{Chat: g, ID: "R0", Target: "unrelated", Text: "👍"})
	if !s.perms.FeedbackInterrupted(s.dir, wa.user) {
		t.Fatal("unrelated reaction cleared question")
	}
	s.onReaction(wire.InMsg{Chat: g, ID: "R1", Target: q.ID, Text: "👍"})
	if s.perms.FeedbackInterrupted(s.dir, wa.user) {
		t.Fatal("exact-target answer left question pending")
	}
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "REACTION", ID: "R1", Target: q.ID, Text: "👍"}})
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "done", Parts: map[string]string{"progress": "move", "close": "done", "feedback-invite": "1"}})
	if r.AfterAnswer != nil {
		r.AfterAnswer()
	}
	if len(wa.sent) != 3 {
		t.Fatalf("answered question suppressed invite: %q", wa.sent)
	}
}

func TestFeedbackSendUncertainQuestionRemainsPending(t *testing.T) {
	s, wa, dir, g := feedbackRoutingRig(t, true)
	wa.hang = true
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	q := s.sendMessage(ctx, wire.Request{Cmd: "send", To: g, Text: "Which option?", Parts: map[string]string{"progress": "move", "ask": "1", "close": "ask"}}, delivery.ReadSessions(dir, time.Now()), g, "Q1", 1, nil, false)
	wa.hang = false
	if q.OK || q.ID == "" {
		t.Fatalf("expected ambiguous receipt: %+v", q)
	}
	if !s.perms.FeedbackInterrupted(s.dir, wa.user) {
		t.Fatal("uncertain question lost pending state")
	}
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O2", Text: "other task already in flight"}})
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "done", Parts: map[string]string{"progress": "move", "close": "done", "feedback-invite": "1"}})
	before := len(wa.sent)
	if r.AfterAnswer != nil {
		r.AfterAnswer()
	}
	if len(wa.sent) != before {
		t.Fatalf("interrupted uncertain question: %q", wa.sent)
	}
}

func TestFeedbackSendRejectedQuestionDoesNotRemainPending(t *testing.T) {
	s, wa, _, g := feedbackRoutingRig(t, true)
	wa.sendErr = &whatsmeow.IQError{Code: 403}
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "Which option?", Parts: map[string]string{"progress": "move", "ask": "1"}})
	if r.OK {
		t.Fatal("rejected question succeeded")
	}
	if s.perms.FeedbackInterrupted(s.dir, wa.user) {
		t.Fatal("definite rejection left question pending")
	}
}
