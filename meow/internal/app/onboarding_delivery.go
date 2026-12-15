package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/outbound"
	"walkie/internal/report"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/wsops"
)

// The caller already holds s.mu. Consume now so concurrent answers cannot claim the
// same binding; slow Announcement work runs only after the answer has been returned.
func (s *server) prepareOnboarding(ctx context.Context, r wire.Request, to string, n int, closing []orderbook.OpenOrder) func() {
	if !orderbook.AgentText(r) || n == 0 || (r.Parts["close"] == "" && r.Parts["ask"] != "1") {
		return nil
	}
	if len(closing) == 0 {
		closing, _ = s.orders.Closable(s.dir, n)
	}
	qualified := false
	for _, o := range closing {
		// A bound Announcement can deliver an order that is answered in the session group.
		if o.ID != "" && o.Kind == "" {
			qualified = true
			break
		}
	}
	if !qualified {
		return nil
	}
	user, _ := s.wa.Self()
	feature := r.Parts["tip"]
	caps := outbound.OnboardingCaps(s.dir, user, n, feature)
	op, err := delivery.ReserveOnboarding(ctx, s.dir, user, to, true, feature, caps)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: onboarding:", err)
		return nil
	}
	if op.Tip == "" {
		return nil
	}
	if feature != "" || r.Parts["tip-language"] != "" || r.Parts["tip-text"] != "" {
		if _, err := delivery.OnboardingText(feature, r.Parts["tip-language"], r.Parts["tip-text"]); err != nil {
			return nil
		}
	}
	language := r.Parts["tip-language"]
	if language != "" && feature != op.Tip {
		return nil
	}
	text, err := delivery.OnboardingText(op.Tip, language, r.Parts["tip-text"])
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: onboarding:", err)
		return nil
	}
	return func() {
		// The directory read is a slow WhatsApp call, so it runs with the daemon lock let go
		// and under its own deadline; a tip must never hold up another request.
		lookupCtx, cancelLookup := context.WithTimeout(context.Background(), onboardingLookupTimeout)
		target, community, err := wsops.OnboardingTarget(lookupCtx, s.wa, s.dir, n)
		cancelLookup()
		if err != nil {
			return
		}
		var after func()
		func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			current, _ := s.wa.Self()
			d := statedir.SessionDir(s.dir, n)
			if current != user || strings.TrimSpace(statedir.SessionFile(d, "group")) != to {
				return
			}
			if op.Tip == "feedback" {
				if _, err := report.NewFeedbackStore(s.dir).Config(); err != nil {
					return
				}
			}
			if !outbound.OnboardingStillVerified(s.dir, n, target, community) {
				return
			}
			// A fresh context: the lookup had its own, so a slow one leaves the send its time.
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if s.mustWait(time.Now(), target) {
				return
			}
			id := s.wa.NewID()
			// Quiet ids keep replies and reaction echoes from becoming agent orders.
			if err := delivery.RegisterSent(d, id); err != nil {
				return
			}
			if err := statedir.AppendLine(filepath.Join(d, "quiet-ids"), id); err != nil {
				return
			}
			secret, err := chatgroups.AnnouncementSecret()
			if err != nil {
				return
			}
			if _, err = s.wa.SendTextSecret(ctx, target, text, id, secret); err != nil {
				return
			}
			after = s.afterSend(target, id, wire.Request{Unread: true})
		}()
		if after != nil {
			after()
		}
	}
}

// onboardingLookupTimeout bounds the Announcement directory read, which runs outside s.mu. A
// test moves it, so a slow lookup costs no real seconds.
var onboardingLookupTimeout = 5 * time.Second
