package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/wire"

	"walkie/internal/chatgroups"
	"walkie/internal/daemonapi"
	"walkie/internal/wsops"
)

// rateLimitBuckets names how many creates came in the hour and in the day before a 429. The
// usage report carries these names, so the real WhatsApp limit can be read from them later.
func rateLimitBuckets(creates []chatgroups.CreateRecord, now time.Time) (hour, day string) {
	hour = []string{"create_429_hour_0", "create_429_hour_1", "create_429_hour_2", "create_429_hour_3plus"}[min(len(chatgroups.InsideWindow(creates, now, chatgroups.CreateHourWindow)), 3)]
	day = []string{"create_429_day_0_2", "create_429_day_3_5", "create_429_day_6_8", "create_429_day_9plus"}[min(len(chatgroups.InsideWindow(creates, now, chatgroups.CreateDayWindow))/3, 3)]
	return hour, day
}

// countGroupEvents adds each name to the groups map of the usage report. A count that fails
// is only logged: telemetry must never stop or change a create, a park or a take.
func (s *server) countGroupEvents(names ...string) {
	for _, name := range names {
		if err := s.telemetry.Count("groups", name); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: the usage count "+name+" could not be saved:", brief.Line(err.Error()))
		}
	}
}

// budgetUsedUp starts the budget refusal, so the Announcement can tell it from a guard refusal.
const budgetUsedUp = "walkie's own create budget"

// budgetRefusalAt says why a create must not be sent now, when the budget allows the next one
// only at next.
func budgetRefusalAt(next time.Time) string {
	return fmt.Sprintf(budgetUsedUp+" (%d per hour, %d per day) is used up; the next create is allowed at %s. "+
		"To get a session now, resume a paused session, or close an idle session so its group is parked",
		chatgroups.CreateHourLimit, chatgroups.CreateDayLimit, next.UTC().Format(time.RFC3339))
}

// countUnreadable starts the refusal for a count file nobody can trust, so the Announcement
// can tell it from a refusal that ends at a time.
const countUnreadable = "the group create count cannot be read"

// countRefusal says why a create must not be sent while the count file at file is broken. No
// time ends it, so it names the file and the one way out a person has.
func countRefusal(file string, err error) string {
	return countUnreadable + ": " + brief.Line(err.Error()) + ". Move " + file + " away to start the count from zero, then try again"
}

// rateLimited says whether an upstream error is the rate-limit answer that must stop further
// creation. Only that one answer blocks: any other failure is a different story.
func rateLimited(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, whatsmeow.ErrIQRateOverLimit) {
		return true
	}
	var iq *whatsmeow.IQError
	if errors.As(err, &iq) {
		return iq.Code == 429 || iq.Text == "rate-overlimit"
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "rate-overlimit") || strings.Contains(text, "status 429")
}

// createGroup is the one place both creation commands pass through. It writes the intent
// before the call, keeps the returned group until the caller confirms it is saved, and turns
// a rate-limit answer into a cooldown that no caller can talk its way around.
func (s *server) createGroup(ctx context.Context, r wire.Request, set map[string]bool, parent, savedCommunity string, isCommunity bool) daemonapi.Response {
	operation := "mkgroup"
	if isCommunity {
		operation = "mkcommunity"
	}
	guard := chatgroups.NewCreationStore(s.dir, s.phone)
	// The budget is checked before any intent is written, so a refusal leaves nothing open
	// and WhatsApp never hears of it. A broken guard or an open attempt needs a person, so
	// BeginFor below speaks for those and the budget stays quiet.
	if g, err := guard.Load(); err == nil && g.Attempt == "" {
		next, byBudget, err := guard.NextCreateAt(g)
		if err != nil {
			return daemonapi.Fail("NOT CREATED: " + countRefusal(guard.Creates, err))
		}
		// With a cooldown running too, the caller hears the later of the two times, so a
		// retry at that time is never refused again. A cooldown that ends later speaks below.
		if byBudget {
			return daemonapi.Fail("NOT CREATED: " + budgetRefusalAt(next))
		}
	}
	attempt, err := guard.BeginFor(operation, r.Name, r.Parts["workspace"])
	if err != nil {
		return daemonapi.Fail("NOT CREATED: " + brief.Line(err.Error()))
	}
	// Nothing is sent when the request is already over.
	if ctx.Err() != nil {
		guard.Finish(attempt)
		return daemonapi.Fail(chatgroups.RequestEndedBeforeCall)
	}
	id, err := s.wa.MakeGroup(ctx, r.Name, parent, isCommunity)
	switch {
	case err != nil && rateLimited(err):
		// The buckets read the creates saved before this answer, so the block below cannot change them.
		events := []string{"create_429"}
		if creates, loadErr := guard.LoadCreates(); loadErr == nil {
			hour, day := rateLimitBuckets(creates, guard.Now())
			events = append(events, hour, day)
		}
		s.countGroupEvents(events...)
		until, blockErr := guard.Block(attempt, brief.Line(err.Error()))
		if blockErr != nil {
			return daemonapi.Fail("NOT CREATED: rate limited, and the guard could not be saved: " + brief.Line(blockErr.Error()))
		}
		return daemonapi.Fail("NOT CREATED: WhatsApp rate-limited group creation until " + until.UTC().Format(time.RFC3339) + "; do not retry")
	case err != nil && chatgroups.ExplicitRejection(err):
		// A definite refusal made nothing, so the attempt is over.
		guard.Finish(attempt)
		return daemonapi.Fail(err.Error())
	case err != nil:
		// A timeout, a dropped link or an unclear answer: the group may exist. The attempt
		// stays open, so no caller tries again.
		return daemonapi.Fail("NOT CREATED: the outcome is unknown (" + brief.Line(err.Error()) + "); resolve it with walkie group-create resolve " + attempt)
	}
	// The group exists, so it spent one create. A count that cannot be saved must not lose the
	// group, so the create goes on and the log says what was missed.
	s.countGroupEvents("create")
	counted := guard.CountCreate(id)
	if counted != nil {
		fmt.Fprintln(os.Stderr, "walkie: the group create count could not be saved:", brief.Line(counted.Error()))
	}
	// Keep the group before anything else can fail.
	if err := guard.Created(attempt, id); err != nil {
		return daemonapi.Response{ID: id, Attempt: attempt, Error: "group " + id + " made but its intent was not saved: " + brief.Line(err.Error())}
	}
	if counted == nil && r.Parts["workspace"] != "" {
		s.noticeBudgetLow(r.Parts["workspace"])
	}
	if isCommunity {
		chatgroups.SetCommunityPicture(ctx, s.wa, id, r.Name)
	} else {
		chatgroups.ShowCreating(ctx, s.wa, id, r.Name)
	}
	// A workspace owns its community on its own record. The legacy single-community file is
	// left as it is, so provisioning a workspace never clears another one's ownership.
	if isCommunity && r.Parts["workspace"] != "" {
		if err := wsops.RecordWorkspaceCommunity(s.dir, r.Parts["workspace"], id); err != nil {
			return daemonapi.Response{ID: id, Attempt: attempt, Error: "community " + id + " made but not recorded for " + brief.Line(r.Parts["workspace"]) + ": " + brief.Line(err.Error())}
		}
		if err := guard.Finish(attempt); err != nil {
			return daemonapi.Response{ID: id, Attempt: attempt, Error: "community " + id + " saved, but the guard not cleared: " + brief.Line(err.Error())}
		}
		return daemonapi.Response{OK: true, ID: id, Attempt: attempt}
	}
	if isCommunity {
		// A community is the one this daemon keeps: its id is what the file records.
		savedCommunity = id
	} else {
		set[id] = true
	}
	if err := clienv.SaveGroups(s.dir, set, savedCommunity); err != nil {
		// The caller may still confirm; the attempt keeps the group either way.
		return daemonapi.Response{ID: id, Attempt: attempt, Error: "group " + id + " made but not saved: " + brief.Line(err.Error())}
	}
	if isCommunity {
		// The daemon's own groups file is the registration of a community, so it confirms
		// here. A session group waits for its caller, which writes the session's group file.
		if err := guard.Finish(attempt); err != nil {
			return daemonapi.Response{ID: id, Attempt: attempt, Error: "community " + id + " saved, but the guard not cleared: " + brief.Line(err.Error())}
		}
	}
	return daemonapi.Response{OK: true, ID: id, Attempt: attempt}
}
