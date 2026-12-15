package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/outbound"
	"walkie/internal/report"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

func reserveFeedbackInvite(ctx context.Context, dir, account string, now time.Time) (bool, error) {
	if account == "" {
		return false, fmt.Errorf("feedback invitation needs an account")
	}
	store := report.NewFeedbackStore(dir)
	unlock, err := store.Lock(ctx)
	if err != nil {
		return false, err
	}
	defer unlock()
	path := filepath.Join(store.Root, "invite-"+report.FeedbackHash(account)+".json")
	var last time.Time
	if err := report.FeedbackRead(path, &last); err != nil && !os.IsNotExist(err) {
		return false, err
	}
	if !last.IsZero() && now.Before(last.Add(7*24*time.Hour)) {
		return false, nil
	}
	data, err := json.Marshal(now)
	if err != nil {
		return false, err
	}
	// Reserve before WhatsApp: an uncertain send must never become another invitation.
	if err := statedir.WriteFileSynced(path, data); err != nil {
		return false, err
	}
	return true, nil
}

// Called under s.mu, after the final answer has a confirmed WhatsApp receipt.
func (s *server) prepareFeedbackInvite(ctx context.Context, r wire.Request, to string, n int, closing []orderbook.OpenOrder) func() {
	if !orderbook.AgentText(r) || n == 0 || r.Parts["close"] != "done" || r.Parts["ask"] == "1" || r.Parts["feedback-invite"] != "1" {
		return nil
	}
	qualified := false
	for _, o := range closing {
		if o.ID != "" && o.Kind == "" {
			qualified = true
			break
		}
	}
	account, _ := s.wa.Self()
	if !qualified || s.perms.FeedbackInterrupted(s.dir, account) {
		return nil
	}
	if _, err := report.NewFeedbackStore(s.dir).Config(); err != nil {
		return nil
	}
	text, err := outbound.FeedbackInviteText(r.Parts["feedback-language"], r.Parts["feedback-text"])
	if err != nil {
		return nil
	}
	account, _ = s.wa.Self()
	if r.Parts["invite-account"] != account {
		return nil
	}
	binding, err := outbound.FeedbackBinding(statedir.SessionDir(s.dir, n))
	if err != nil || binding != r.Parts["invite-binding"] {
		return nil
	}
	notice := wire.Request{Cmd: "send", To: to, Parts: map[string]string{"feedback-account": account, "feedback-session": strconv.Itoa(n), "feedback-binding": binding}}
	if !s.feedbackNoticeValid(notice) {
		return nil
	}
	ok, err := reserveFeedbackInvite(ctx, s.dir, account, time.Now())
	if err != nil || !ok {
		return nil
	}
	return func() {
		s.mu.Lock()
		var after func()
		defer func() {
			s.mu.Unlock()
			if after != nil {
				after()
			}
		}()
		account, _ := s.wa.Self()
		if !s.feedbackNoticeValid(notice) || s.perms.FeedbackInterrupted(s.dir, account) {
			return
		}
		if _, err := report.NewFeedbackStore(s.dir).Config(); err != nil {
			return
		}
		if s.mustWait(time.Now(), to) {
			return
		}
		d := statedir.SessionDir(s.dir, n)
		id := s.wa.NewID()
		if err := delivery.RegisterSent(d, id); err != nil {
			return
		}
		if err := statedir.AppendLine(filepath.Join(d, "quiet-ids"), id); err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if delivery.ReadSessions(s.dir, time.Now()).Announcement[to] != 0 {
			secret, err := chatgroups.AnnouncementSecret()
			if err != nil {
				return
			}
			_, err = s.wa.SendTextSecret(ctx, to, text, id, secret)
			if err != nil {
				return
			}
		} else {
			if _, err := s.wa.SendTextID(ctx, to, text, id); err != nil {
				return
			}
		}
		after = s.afterSend(to, id, wire.Request{Unread: true})
	}
}
