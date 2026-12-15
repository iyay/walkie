package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"walkie/internal/buildinfo"
	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/installer"
	"walkie/internal/outbound"
	"walkie/internal/report"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

func (s *server) feedbackNoticeValid(r wire.Request) bool {
	if r.Parts["feedback-binding"] == "" {
		return true
	}
	user, _ := s.wa.Self()
	if user != r.Parts["feedback-account"] || !s.ours() {
		return false
	}
	n, err := strconv.Atoi(r.Parts["feedback-session"])
	if err != nil || n < 1 || n > statedir.MaxSession {
		return false
	}
	d := statedir.SessionDir(s.dir, n)
	if strings.TrimSpace(statedir.SessionFile(d, "feedback-binding")) != r.Parts["feedback-binding"] {
		return false
	}
	st := delivery.ReadSessions(s.dir, time.Now())
	groups, _, err := clienv.GroupsIn(s.dir)
	if err != nil || parkedNow(s.dir)[r.To] || (!delivery.AllowedTarget(r.To, groups) && st.Channel[r.To] == 0) {
		return false
	}
	routed := delivery.Route(st, wire.InMsg{Kind: "message", Chat: r.To, Text: "feedback notice"})
	return len(routed) == 1 && routed[0].N == n
}
func feedbackRequest(origin report.FeedbackOrigin, text string) wire.Request {
	return wire.Request{Cmd: "send", To: origin.Chat, Text: text, Parts: map[string]string{"feedback-account": origin.Account, "feedback-session": strconv.Itoa(origin.Session), "feedback-binding": origin.Binding}}
}
func (s *server) feedbackNotice(origin report.FeedbackOrigin, text string) bool {
	return s.queueFeedbackNotice(feedbackRequest(origin, text), origin)
}
func (s *server) queueFeedbackNotice(r wire.Request, origin report.FeedbackOrigin) bool {
	if !s.feedbackNoticeValid(r) {
		return false
	}
	id := s.wa.NewID()
	if err := delivery.RegisterSent(statedir.SessionDir(s.dir, origin.Session), id); err != nil {
		return false
	}
	if err := statedir.AppendLine(filepath.Join(statedir.SessionDir(s.dir, origin.Session), "quiet-ids"), id); err != nil {
		return false
	}
	if _, err := s.out.Add(delivery.OutboxItem{ID: id, Kind: delivery.OutboxText, Req: r, Queued: time.Now()}); err != nil {
		return false
	}
	s.wakeOutbox()
	return true
}

// The caller holds s.mu and routing has already checked group ownership and sender.
func (s *server) acceptFeedback(st delivery.SessionState, m wire.InMsg) bool {
	if m.Forwarded || m.Kind == "reaction" || m.Target != "" || m.Image != nil || m.Voice != nil || m.Attachment != nil {
		return false
	}
	routes := delivery.Route(st, m)
	if len(routes) != 1 || routes[0].Kind != "ORDER" {
		return false
	}
	// The word works with or without its slash and in any case. It must end at a space or the
	// end, so "feedbacknya" or "feedback:" stay orders for the agent.
	text := strings.TrimPrefix(strings.TrimLeftFunc(m.Text, unicode.IsSpace), "/")
	if len(text) < len("feedback") || !strings.EqualFold(text[:len("feedback")], "feedback") {
		return false
	}
	if rest := text[len("feedback"):]; rest != "" && !unicode.IsSpace([]rune(rest)[0]) {
		return false
	}
	n := routes[0].N
	d := statedir.SessionDir(s.dir, n)
	binding, err := outbound.FeedbackBinding(d)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: feedback binding unavailable")
		return true
	}
	account, _ := s.wa.Self()
	origin := report.FeedbackOrigin{Account: account, Chat: m.Chat, Session: n, Binding: binding}
	body := strings.TrimLeftFunc(text[len("feedback"):], unicode.IsSpace)
	if strings.TrimSpace(body) == "" {
		s.feedbackNotice(origin, "Usage: /feedback <your thoughts>. Only that text, version and harness are sent to the maintainer.")
		return true
	}
	store := report.NewFeedbackStore(s.dir)
	if _, err := store.Config(); err != nil {
		s.feedbackNotice(origin, "Feedback is not active on this installation; ask the maintainer for setup.")
		return true
	}
	harness := installer.CanonicalHarness(strings.TrimSpace(statedir.SessionFile(d, "harness")))
	if harness == "" {
		harness = "Agent"
	}
	item, err := store.Accept(context.Background(), origin, m.ID, body, harness, buildinfo.Version)
	if err != nil {
		s.feedbackNotice(origin, "Feedback could not be accepted: "+err.Error())
		return true
	}
	delivery.NoteOnboardingUse(s.dir, account, "feedback")
	if item.Notified == "" {
		if item.State == "pending" {
			s.feedbackAccepted(item)
		} else {
			s.feedbackStatusNotice(item)
		}
	}
	select {
	case s.feedbackWake <- struct{}{}:
	default:
	}
	return true
}

// Words and marks the user sees. A new item gets the writing hand and no text; the thanks
// comes once the collector has the item.
const (
	feedbackWritingEmoji = "✍️"
	feedbackThanksEmoji  = "🙏🏻"
	feedbackThanksText   = "Your feedback has been sent. Thank you."
)

// feedbackAccepted marks the user's /feedback message. It sends no text. The saved state keeps
// a message seen again from getting the mark a second time.
func (s *server) feedbackAccepted(item report.FeedbackItem) {
	if item.MessageID == "" || !s.feedbackNoticeValid(feedbackRequest(item.Origin, "")) {
		return
	}
	s.react(item.Origin.Chat, item.MessageID, feedbackWritingEmoji)
	report.FeedbackNotified(s.dir, item.ID, item.State+":"+item.Error)
}
func (s *server) feedbackStatusNotice(item report.FeedbackItem) {
	key := item.State + ":" + item.Error
	if item.Notified == key {
		return
	}
	r := feedbackRequest(item.Origin, "")
	switch item.State {
	case "sent":
		r.Text = feedbackThanksText
		// The outbox reads the record again to quote the message and to react.
		r.Parts["feedback-sent"] = item.ID
	case "failed":
		r.Text = "Feedback " + item.ID + " could not be sent (" + item.Error + "). Ask the maintainer to correct setup, then retry this ID."
	default:
		return
	}
	if !s.queueFeedbackNotice(r, item.Origin) {
		return
	}
	// The outbox now owns the notice; retries must not queue it again.
	report.FeedbackNotified(s.dir, item.ID, key)
}
func (s *server) sendNextFeedback(ctx context.Context) bool {
	store := report.NewFeedbackStore(s.dir)
	items, err := store.Items()
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: feedback state is unavailable")
		return false
	}
	for _, item := range items {
		if item.State != "pending" || time.Now().Before(item.Next) {
			continue
		}
		cfg, err := store.Credential(item)
		result := report.FeedbackResult{Code: "credential_unavailable"}
		if err == nil {
			result = s.feedbackHTTP.Send(ctx, item, cfg)
		}
		if ctx.Err() != nil {
			return false
		}
		updated, err := store.Update(ctx, item.ID, func(rec *report.FeedbackItem) error {
			// A manual retry may replace the credential while the old request finishes.
			if rec.State == "sent" || rec.Credential != item.Credential {
				return nil
			}
			rec.Error = result.Code
			rec.State = "pending"
			rec.Next = time.Now().Add(outboxRetryGap)
			if result.OK {
				rec.State = "sent"
				rec.Error = ""
			} else if !result.Retryable {
				rec.State = "failed"
			}
			return nil
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "walkie: feedback result could not be saved")
			return false
		}
		s.mu.Lock()
		s.feedbackStatusNotice(updated)
		s.mu.Unlock()
		return true
	}
	return false
}
func (s *server) runFeedback() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-s.quit:
			cancel()
		case <-ctx.Done():
		}
	}()
	ticker := time.NewTicker(outboxRetryGap)
	defer ticker.Stop()
	for {
		for ctx.Err() == nil && s.sendNextFeedback(ctx) {
		}
		select {
		case <-s.feedbackWake:
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}
