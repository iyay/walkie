package outbound

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
)

// rerouteOfferAgain asks again with the Codex sessions that are alive now, the origin
// included when its thread came back, so a held reply is never stuck on an old list.
func rerouteOfferAgain(c *clienv.Env, rs *delivery.RerouteStore, it delivery.RerouteItem) (delivery.RerouteOffer, int, error) {
	candidates := liveCodexSessions(c, 0)
	if len(candidates) == 0 {
		return delivery.RerouteOffer{}, 0, ErrNoLiveSession
	}
	return RerouteOfferTo(c, rs, it, candidates)
}

// rerouteKeepAsking keeps a held reply answerable: an item with no offer, or whose offered
// sessions all stopped, is offered again to the sessions alive now; an offer whose notice never
// went out is sent again. An offer that still has a live candidate and a notice is left alone,
// so a watcher that restarts never repeats the question.
func rerouteKeepAsking(c *clienv.Env, rs *delivery.RerouteStore, it delivery.RerouteItem) error {
	active := it.ActiveOffers()
	if len(active) == 0 {
		_, _, err := rerouteOfferAgain(c, rs, it)
		return err
	}
	offer := active[len(active)-1]
	anyAlive := false
	for _, cand := range offer.Candidates {
		if CandidateLive(c, cand) {
			anyAlive = true
			break
		}
	}
	if !anyAlive {
		if len(liveCodexSessions(c, 0)) == 0 {
			return nil
		}
		_, _, err := rerouteOfferAgain(c, rs, it)
		return err
	}
	if offer.Notice == "" {
		_, err := RerouteNotify(c, rs, it, offer)
		return err
	}
	return nil
}

// liveCodexSessions are the other Codex sessions whose thread is alive right now, newest seen
// first, each as it is at this moment.
func liveCodexSessions(c *clienv.Env, except int) []delivery.RerouteCandidate {
	type seen struct {
		cand delivery.RerouteCandidate
		last int64
	}
	var found []seen
	for m := 1; m <= statedir.MaxSession; m++ {
		if m == except || !c.SessionExists(m) {
			continue
		}
		d := c.SessionDir(m)
		if _, err := os.Stat(filepath.Join(d, "stop")); err == nil {
			continue
		}
		b, ok := harnessrt.CodexBindingFor(c, m)
		if !ok {
			continue
		}
		alive, err := RerouteAlive(b.Home, b.Thread)
		if err != nil {
			Warnf(c, "cannot check session #%d's Codex thread: %v\n", m, err)
		}
		if err != nil || !alive {
			continue
		}
		label := strings.TrimSpace(statedir.SessionFile(d, "label"))
		found = append(found, seen{delivery.RerouteCandidate{Session: m, Label: label, Thread: b.Thread, Home: b.Home}, delivery.LastSeen(d).Unix()})
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].last > found[j].last })
	out := make([]delivery.RerouteCandidate, len(found))
	for i, f := range found {
		out[i] = f.cand
	}
	return out
}
