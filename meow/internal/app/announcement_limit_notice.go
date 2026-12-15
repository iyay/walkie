package app

import (
	"fmt"
	"os"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/delivery"
	"walkie/internal/workspaces"
)

// noticeLimitRefusal tells the Announcement that a session group was not made, so the person
// on the phone knows why no new group showed up and what to do. It speaks only for a guard
// refusal, only when the workspace has an Announcement, and only once per name per block.
func (s *server) noticeLimitRefusal(w workspaces.Workspace, name, why string) {
	if !chatgroups.GuardRefused(why) || w.Announcement == "" {
		return
	}
	now := time.Now()
	// The outbox sends to the Announcement only while a dispatcher holds it. With none, the
	// notice would be set aside as a lost group, and nobody is there to answer the reply.
	if delivery.ReadSessions(s.dir, now).Channel[w.Announcement] == 0 {
		return
	}
	store := chatgroups.NewCreationStore(s.dir, s.phone)
	g, err := store.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: limit notice: cannot read the guard:", brief.Line(err.Error()))
		return
	}
	blocked, until := store.Blocked(g)
	text := `Group "` + name + `" was not made: the last group create has an unknown outcome. Run walkie group-create resolve on the computer first.`
	if strings.HasPrefix(why, "NOT CREATED: "+countUnreadable) {
		// A broken count refuses until a person fixes it on the computer, so no time is true,
		// not even the end of a cooldown that runs beside it.
		until = time.Time{}
		text = `Group "` + name + `" was not made: walkie's create count file is broken, so no group can be made until it is fixed on the computer. Run walkie group-create status there to see the file.`
	} else if strings.HasPrefix(why, "NOT CREATED: "+budgetUsedUp) {
		// The budget refused before any attempt began, so there is no unknown outcome to name.
		// The time is the one status and the refusal name too.
		next, byBudget, err := store.NextCreateAt(g)
		if err != nil || !byBudget {
			return
		}
		until = next
		text = `Group "` + name + `" was not made: walkie's create budget is used up until ` + until.Local().Format("15:04") +
			`. Resume a paused session, or close an idle session so its group is parked.`
	} else if blocked && g.Attempt == "" {
		text = `Group "` + name + `" is held by the WhatsApp limit until ` + until.Local().Format("15:04") +
			`. Reply here to get a new session once that time passes.`
	} else if g.Attempt == "" {
		// No block and no open attempt: there is no unknown outcome, so the resolve text would
		// not be true.
		return
	} else {
		// An open attempt has no end time, so only the name tells one refusal from the next.
		// A cooldown beside it changes nothing: the attempt still refuses when that ends.
		until = time.Time{}
	}
	cur, err := workspaces.LoadIn(s.dir, w.ID)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: limit notice: cannot read the record:", brief.Line(err.Error()))
		return
	}
	if cur.LimitNoticeName == name && cur.LimitNoticeUntil.Equal(until) {
		return
	}
	// Queue first, then stamp: a stamp with no notice behind it would silence the next refusal.
	s.queueNotice(w.Announcement, text, now)
	_, err = workspaces.Update(s.dir, w.ID, func(cur *workspaces.Workspace) {
		cur.LimitNoticeName, cur.LimitNoticeUntil = name, until
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: limit notice: cannot save the record:", brief.Line(err.Error()))
	}
}

// noticeBudgetLow tells the Announcement of the create's workspace when only one create is
// left in the hour or the day, so the person stops making groups on the phone in time. It
// speaks once per budget window for the whole account, so a second workspace and a join event
// for the same create stay quiet, and only while a dispatcher holds the Announcement.
func (s *server) noticeBudgetLow(workspaceID string) {
	store := chatgroups.NewCreationStore(s.dir, s.phone)
	until, err := store.OneLeftUntil()
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: low budget notice: cannot read the count:", brief.Line(err.Error()))
		return
	}
	if until.IsZero() {
		return
	}
	sent, err := store.NoticeWindow()
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: low budget notice: cannot read the count:", brief.Line(err.Error()))
		return
	}
	now := store.Now()
	if now.Before(sent) {
		return
	}
	w, err := workspaces.LoadIn(s.dir, workspaceID)
	if err != nil || w.Announcement == "" {
		return
	}
	// The outbox sends to the Announcement only while a dispatcher holds it.
	if delivery.ReadSessions(s.dir, now).Channel[w.Announcement] == 0 {
		return
	}
	// Queue first, then stamp: a stamp with no notice behind it would silence the window.
	s.queueNotice(w.Announcement, `Only one new group is left in walkie's budget until `+until.Local().Format("15:04")+
		`. Stop making groups on the phone: type /start to get a session.`, now)
	if err := store.SaveNoticeWindow(until); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: low budget notice: cannot save its window:", brief.Line(err.Error()))
	}
}
