package delivery

import (
	"fmt"
	"strings"
	"time"

	"walkie/internal/wire"
)

// JIDUser returns the account part of a WhatsApp id, without the device number.
// "111:5@s.whatsapp.net" and "111@s.whatsapp.net" are the same account.
// An id with a second @ or an agent part is refused: whatsmeow reads those differently, and
// the filter must see exactly the id the sender will use.
func JIDUser(jid string) (string, string, bool) {
	if strings.Count(jid, "@") != 1 {
		return "", "", false
	}
	at := strings.Index(jid, "@")
	if at == 0 || at == len(jid)-1 {
		return "", "", false
	}
	u, server := jid[:at], jid[at+1:]
	if i := strings.Index(u, ":"); i >= 0 {
		u = u[:i]
	}
	if u == "" || strings.ContainsAny(u, ".@") {
		return "", "", false
	}
	return u, server, true
}

// DigitsOnly is how WhatsApp reads a phone number: "+62 812-3" and "628123" are the same.
func DigitsOnly(phone string) string {
	var b strings.Builder
	for _, c := range phone {
		if c >= '0' && c <= '9' {
			b.WriteRune(c)
		}
	}
	return b.String()
}

// AllowedTarget is the only gate before a send: a group walkie made. The self chat,
// other people and broadcasts are all refused.
func AllowedTarget(jid string, groups map[string]bool) bool {
	_, server, ok := JIDUser(jid)
	return ok && server == "g.us" && groups[jid]
}

// KeepIncoming decides which messages may be written to the inbox: only those in a group
// walkie made. Every other chat, the self chat included, is dropped in memory, so it
// never lands on disk.
func KeepIncoming(chat string, groups map[string]bool) bool {
	return AllowedTarget(chat, groups)
}

// Limiter keeps outgoing sends under a per-hour and a per-minute cap, counted over all sessions,
// and under an hourly share for each group. All counts live in memory only.
type Limiter struct {
	PerHour, perMinute, PerGroupHour int
	Sent                             []time.Time
	// ByGroup holds the send times of each group JID. An Announcement counts as a group.
	ByGroup map[string][]time.Time
}

func NewLimiter(perHour, perMinute, perGroupHour int) *Limiter {
	return &Limiter{PerHour: perHour, perMinute: perMinute, PerGroupHour: perGroupHour, ByGroup: map[string][]time.Time{}}
}

// Allow takes a slot in every count when all of them have room. A refused send takes none,
// and says which cap it hit. A send holds its slot for 60 minutes (60 seconds for the minute cap).
func (l *Limiter) Allow(now time.Time, group string) (bool, string) {
	// Go's monotonic reading stands still while the machine sleeps, and Sub uses it when both
	// times have one. Dropping it here keeps every slot in wall time, so slept hours count.
	now = now.Round(0)
	l.Sent = withinLastHour(l.Sent, now)
	// Groups with no send in the last hour are dropped, so the map does not grow for ever.
	for g, times := range l.ByGroup {
		if kept := withinLastHour(times, now); len(kept) > 0 {
			l.ByGroup[g] = kept
		} else {
			delete(l.ByGroup, g)
		}
	}
	if len(l.Sent) >= l.PerHour {
		return false, fmt.Sprintf("%d per hour", l.PerHour)
	}
	lastMinute := 0
	for _, t := range l.Sent {
		if InWindow(now, t, time.Minute) {
			lastMinute++
		}
	}
	if lastMinute >= l.perMinute {
		return false, fmt.Sprintf("%d per minute", l.perMinute)
	}
	if len(l.ByGroup[group]) >= l.PerGroupHour {
		return false, fmt.Sprintf("%d per hour for this group", l.PerGroupHour)
	}
	l.Sent = append(l.Sent, now)
	l.ByGroup[group] = append(l.ByGroup[group], now)
	return true, ""
}

// InWindow says whether a slot taken at t still counts at now, for a window of d. A slot after
// now was stamped before the clock was set back: it counts as gone, or it would hold the cap
// for longer than its window.
func InWindow(now, t time.Time, d time.Duration) bool {
	age := now.Sub(t)
	return age >= 0 && age < d
}

// withinLastHour keeps the times that are less than an hour old. A send exactly an hour old
// has freed its slot.
func withinLastHour(times []time.Time, now time.Time) []time.Time {
	kept := times[:0]
	for _, t := range times {
		if InWindow(now, t, time.Hour) {
			kept = append(kept, t)
		}
	}
	return kept
}

// Free says whether a send to group could go now, the way Allow decides, but takes no slot.
func (l *Limiter) Free(now time.Time, group string) bool {
	now = now.Round(0)
	minute, hour := 0, 0
	for _, t := range l.Sent {
		if InWindow(now, t, time.Hour) {
			hour++
		}
		if InWindow(now, t, time.Minute) {
			minute++
		}
	}
	return hour < l.PerHour && minute < l.perMinute && !l.ShareFull(now, group)
}

// Used is how many slots of the last hour are taken: over the whole number, and by one group.
func (l *Limiter) Used(now time.Time, group string) (hour, inGroup int) {
	for _, t := range l.Sent {
		if InWindow(now, t, time.Hour) {
			hour++
		}
	}
	for _, t := range l.ByGroup[group] {
		if InWindow(now, t, time.Hour) {
			inGroup++
		}
	}
	return hour, inGroup
}

// Oldest is when the oldest send of the last hour went, over the whole number or for one group
// when group is set. Its slot frees first.
func (l *Limiter) Oldest(now time.Time, group string) time.Time {
	times := l.Sent
	if group != "" {
		times = l.ByGroup[group]
	}
	for _, t := range times {
		if InWindow(now, t, time.Hour) {
			return t
		}
	}
	return now
}

// ShareFull says whether a group's own hourly share is used up now. It takes no slot.
func (l *Limiter) ShareFull(now time.Time, group string) bool {
	used := 0
	for _, t := range l.ByGroup[group] {
		if InWindow(now, t, time.Hour) {
			used++
		}
	}
	return used >= l.PerGroupHour
}

// NextSlot guesses when a waiting send can go out. ahead is how many sends wait in all
// groups, this one included. aheadInGroup is how many wait in its own group, this one
// included. The user only sees it as "about HH:MM", so a small error is fine.
func (l *Limiter) NextSlot(now time.Time, group string, ahead, aheadInGroup int) time.Time {
	at := now
	for _, t := range []time.Time{
		slotAfter(l.Sent, now, l.PerHour, ahead, time.Hour),
		slotAfter(l.Sent, now, l.perMinute, ahead, time.Minute),
		slotAfter(l.ByGroup[group], now, l.PerGroupHour, aheadInGroup, time.Hour),
	} {
		if t.After(at) {
			at = t
		}
	}
	return at
}

// slotAfter is when the k-th next send fits under one cap. Each slot frees one window after
// the send that holds it, so the send that waits longest takes the oldest slot.
func slotAfter(times []time.Time, now time.Time, cap, k int, window time.Duration) time.Time {
	if cap <= 0 {
		// A cap of zero never lets a send out. A day ahead says "not soon" without lying about a time.
		return now.Add(24 * time.Hour)
	}
	var live []time.Time
	for _, t := range times {
		if InWindow(now, t, window) {
			live = append(live, t)
		}
	}
	over := len(live) + k - cap
	if over <= 0 {
		return now
	}
	// Past the slots held now, each further cap's worth of sends waits one more window.
	rounds, idx := (over-1)/cap, (over-1)%cap
	base := now
	if idx < len(live) {
		base = live[idx]
	}
	return base.Add(window * time.Duration(rounds+1))
}

// GiveBack returns the slot a file took in queueFileIfWaiting, when the file is refused
// before WhatsApp has it. It frees that one send time and no other, so a refused file never
// uses up a slot a later send needs. The caller holds the daemon's request lock.
func (l *Limiter) GiveBack(r wire.Request) {
	if r.SlotAt.IsZero() {
		return
	}
	drop := func(times []time.Time) []time.Time {
		for i := len(times) - 1; i >= 0; i-- {
			if times[i].Equal(r.SlotAt) {
				return append(times[:i:i], times[i+1:]...)
			}
		}
		return times
	}
	l.Sent = drop(l.Sent)
	l.ByGroup[r.To] = drop(l.ByGroup[r.To])
}
