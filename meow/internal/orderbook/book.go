package orderbook

import (
	"slices"
	"sync"
	"time"

	"walkie/internal/delivery"
)

// OrderBook keeps the open orders of every session and the one queue reactions wait in.
type OrderBook struct {
	Mu   sync.Mutex // guards every open-orders file and Own; never held across a WhatsApp call
	Once sync.Once
	Jobs chan ReactJob
	Sent []time.Time // when each reaction of the last hour went out; only the worker touches it
	// Moves holds when each move reaction of the last hour was queued. Mu guards it.
	Moves []time.Time
	// Dropped holds messages whose 💭 the cap kept back. Taking off a 💭 that never went out
	// would only waste a reaction. Only the worker touches it.
	Dropped map[string]bool
	// Own holds the message ids of reactions walkie just sent. Their echo looks the same as a
	// reaction the user put on with this account, so without this one would start a loop.
	Own map[string]time.Time
	// Noticed holds when each group last heard that reactions hit their cap, so it hears it at
	// most once an hour. Only the worker touches it.
	Noticed map[string]time.Time
	// PerHour is the hourly send limit, copied once when the server starts. The reaction caps
	// follow it. A copy keeps the reaction worker off the limiter, which other code may swap.
	PerHour int
}

// ReactJob is one reaction to send. A move job was already counted against the move budget,
// so the worker lets it past the other caps.
type ReactJob struct {
	Chat, Target, Emoji string
	Move                bool
}

// NewestThinking works out where the 💭 goes once add joins the open items in chat, so only
// the newest message holds it. It returns every open item with its new mark and the reactions
// to send. A new order takes the 💭; a reaction never does, since the user may have reacted on
// a message far up the chat. The caller holds Mu.
func (b *OrderBook) NewestThinking(chat string, have, add []OpenOrder, now time.Time) ([]OpenOrder, []ReactJob) {
	var old []OpenOrder
	for _, o := range have {
		if o.Chat == chat {
			old = append(old, o)
		}
	}
	target := ""
	for i := len(add) - 1; i >= 0; i-- {
		if add[i].IsOrder() {
			target = add[i].Message()
			break
		}
	}
	thinking := func(t string, move bool) ReactJob {
		return ReactJob{Chat: chat, Target: t, Emoji: ThinkingEmoji, Move: move}
	}
	switch {
	case len(old) == 0 && target == "":
		// Only reactions, and nothing else open: each shows its own 💭, as before.
		var jobs []ReactJob
		for _, o := range add {
			jobs = append(jobs, thinking(o.Message(), false))
		}
		return slices.Concat(have, add), jobs
	case len(old) == 0:
		// Nothing was open: one 💭 on the newest order, and the rest of the batch points there.
		return slices.Concat(have, withMarks(add, chat, target)), []ReactJob{thinking(target, false)}
	case target == "":
		// Reactions while items are open: they join the 💭 where it already is.
		return slices.Concat(have, withMarks(add, chat, old[len(old)-1].MarkMsg())), nil
	}
	var gone []string
	holds := false
	seen := map[string]bool{}
	for _, o := range old {
		m := o.MarkMsg()
		switch {
		case m == NoMark:
		case m == target:
			holds = true
		case !seen[m]:
			seen[m] = true
			gone = append(gone, m)
		}
	}
	cost := len(gone)
	if !holds {
		cost++
	}
	if !b.TakeMoves(now, cost) {
		// No room to move this hour: each new item shows its own 💭 and old marks stay.
		var jobs []ReactJob
		for _, o := range add {
			jobs = append(jobs, thinking(o.Message(), false))
		}
		return slices.Concat(have, add), jobs
	}
	var jobs []ReactJob
	for _, m := range gone {
		jobs = append(jobs, ReactJob{Chat: chat, Target: m, Emoji: NoEmoji, Move: true})
	}
	if !holds {
		jobs = append(jobs, thinking(target, true))
	}
	return withMarks(slices.Concat(have, add), chat, target), jobs
}

// TakeMoves spends cost reactions of the hour's move budget, or none when they do not all fit.
// The budget is the hourly send limit, counted apart from the other reaction caps, so an agent
// that sends a lot never leaves a new order without its 💭 or an answer without its ✅.
// The caller holds Mu.
func (b *OrderBook) TakeMoves(now time.Time, cost int) bool {
	// Wall time, so the hour counts the time a machine slept (see limiter.Allow).
	now = now.Round(0)
	var recent []time.Time
	for _, t := range b.Moves {
		if delivery.InWindow(now, t, time.Hour) {
			recent = append(recent, t)
		}
	}
	if len(recent)+cost > b.PerHour {
		b.Moves = recent
		return false
	}
	for i := 0; i < cost; i++ {
		recent = append(recent, now)
	}
	b.Moves = recent
	return true
}
