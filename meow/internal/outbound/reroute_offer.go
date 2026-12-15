package outbound

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// ErrNoLiveSession says no Codex session is alive to take a held reply.
var ErrNoLiveSession = errors.New("no Codex session is alive to take it; it stays held until one is")

// RerouteOfferTo records a new offer, sends its notice to the newest-seen candidate's group,
// and binds the notice to the offer. It says which session was asked.
func RerouteOfferTo(c *clienv.Env, rs *delivery.RerouteStore, it delivery.RerouteItem, candidates []delivery.RerouteCandidate) (delivery.RerouteOffer, int, error) {
	offer, err := rs.Offer(it.ID, candidates)
	if err != nil {
		return delivery.RerouteOffer{}, 0, fmt.Errorf("cannot record the offer: %w", err)
	}
	to, err := RerouteNotify(c, rs, it, offer)
	return offer, to, err
}

// RerouteNotify sends an offer's notice to the newest-seen candidate that has a group, where
// the user most likely is, and binds the notice to the offer. It says which session was asked.
func RerouteNotify(c *clienv.Env, rs *delivery.RerouteStore, it delivery.RerouteItem, offer delivery.RerouteOffer) (int, error) {
	to := 0
	for _, cand := range offer.Candidates {
		if clienv.SessionGroup(c, cand.Session) != "" && CandidateLive(c, cand) {
			to = cand.Session
			break
		}
	}
	if to == 0 {
		return 0, errors.New("no offered session has a WhatsApp group to ask in")
	}
	text := rerouteNoticeText(it, offer)
	notice, err := sendGroupText(c, to, text)
	if err != nil {
		return to, fmt.Errorf("the notice to session #%d failed: %w", to, err)
	}
	// The choice waits on the user, so walkie pushes it when that session allows pushes. The
	// session stays the one picked above: a session with pushes off is still the right place.
	PushSession(c, SendOptions{N: to, Notify: true, Ask: true, Text: text}, c.SessionDir(to), "")
	return to, rs.BindNotice(it.ID, offer.ID, notice)
}

// CandidateLive says whether an offered session can still take the reply right now: its walkie
// session was not stopped and its Codex thread's writer is alive. It is the same rule the list of
// live sessions uses, so an offer and a resend agree on who is live.
func CandidateLive(c *clienv.Env, cand delivery.RerouteCandidate) bool {
	if _, err := os.Stat(filepath.Join(c.SessionDir(cand.Session), "stop")); err == nil {
		return false
	}
	alive, err := RerouteAlive(cand.Home, cand.Thread)
	return err == nil && alive
}

// rerouteNoticeText asks the user where a held reply should go. It names the item and the
// offer so the agent can call walkie reroute, and shows only a short part of the reply.
func rerouteNoticeText(it delivery.RerouteItem, offer delivery.RerouteOffer) string {
	var names []string
	for _, cand := range offer.Candidates {
		names = append(names, fmt.Sprintf("@%d %s", cand.Session, cand.Label))
	}
	return fmt.Sprintf("*walkie:* session #%d stopped, so a reply for it is held.\n\n- reply: %s\n- item %s, offer %s\n- live sessions: %s\n\nReply here with where it should go, for example: move this to @%d",
		it.Origin.Session, delivery.RerouteSummary(it.Payload.Text, 200), it.ID, offer.ID, strings.Join(names, ", "), offer.Candidates[0].Session)
}

// sendGroupText sends one message to a session's group and gives back its WhatsApp id, so a
// reply quoting it can be tied to what it asked.
func sendGroupText(c *clienv.Env, n int, text string) (string, error) {
	group := clienv.SessionGroup(c, n)
	if group == "" {
		return "", fmt.Errorf("session #%d has no group", n)
	}
	resp, why := c.AskText(wire.Request{Cmd: "send", To: group, Text: text})
	if !resp.OK && resp.ID != "" {
		// WhatsApp may have the message already; keeping its id means a reply quoting it still
		// finds the offer, and no watcher restart sends the question a second time.
		Warnf(c, "walkie: the notice may have gone out (%s); it is kept as sent\n", strings.TrimSpace(why))
	} else if !resp.OK || resp.ID == "" {
		return "", errors.New(strings.TrimSpace(why))
	}
	statedir.AppendLine(filepath.Join(c.SessionDir(n), "sent-ids"), resp.ID)
	return resp.ID, nil
}
