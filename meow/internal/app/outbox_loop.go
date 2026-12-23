package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/outbound"
	"walkie/internal/report"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// outboxTries is how many times a send that WhatsApp refuses is tried before it is set aside.
const outboxTries = 3

// outboxRetryGap is the wait after the first refusal. Each later try waits one gap more.
const outboxRetryGap = 30 * time.Second

// outboxLinkWait is how long the loop waits before it looks again while the link is down.
const outboxLinkWait = 30 * time.Second

// outboxSendTimeout is how long one queued send may take. A var, so a test can make it short.
var outboxSendTimeout = daemonapi.RequestTimeout

// runOutbox sends the waiting sends for as long as the daemon runs. It wakes when a send is
// queued, when the next slot frees, and at start, which picks up whatever a restart left.
func (s *server) runOutbox() {
	if err := s.out.Clean(); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: outbox clean:", err)
	}
	for {
		var wake time.Time
		for {
			did, next := s.sendNext(time.Now())
			wake = next
			if !did {
				break
			}
		}
		var timer *time.Timer
		var fire <-chan time.Time
		if !wake.IsZero() {
			timer = time.NewTimer(time.Until(wake))
			fire = timer.C
		}
		select {
		case <-s.outboxWake:
		case <-fire:
		case <-s.quit:
			if timer != nil {
				timer.Stop()
			}
			return
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

// wakeOutbox tells the loop a send was queued. It never blocks: one waiting wake is enough.
func (s *server) wakeOutbox() {
	select {
	case s.outboxWake <- struct{}{}:
	default:
	}
}

// outboxClock is how the loop reads the time to see how long a try took. A test can move it
// to act out a slow upload without waiting.
var outboxClock = time.Now

// sendNext handles at most one waiting send. did says something changed, so the caller asks
// again at once; otherwise wake is when to look again, zero when nothing waits.
func (s *server) sendNext(now time.Time) (did bool, wake time.Time) {
	began := outboxClock()
	s.mu.Lock()
	s.letGoQueued()
	it, did, wake, after := s.pickNext(now)
	s.mu.Unlock()
	if it != nil {
		// A file is uploaded with s.mu let go, like any file send, so a slow upload holds up no
		// other request. The send itself then runs under s.mu.
		var media *wire.UploadedFile
		var why string
		if it.Kind == delivery.OutboxDocument || it.Kind == delivery.OutboxImage {
			media, why = s.uploadQueued(*it)
		}
		s.mu.Lock()
		// An upload can take minutes; the retry gap counts from when the try really ended.
		after = s.sendPicked(*it, media, why, now.Add(outboxClock().Sub(began)))
		s.mu.Unlock()
		did = true
	}
	// The push and the unread mark of a sent message run with s.mu let go, as for any send.
	if after != nil {
		s.posts.Add(1)
		go func() {
			defer s.posts.Done()
			after()
		}()
	}
	return did, wake
}

// letGoQueued tells the prompt waits which queued prompts the outbox no longer holds, however
// they left: sent, kept in failed/, or set aside after refusals, a park or /new. Their codes then
// run out like any other. A queue that cannot be read lets nothing go. It runs under s.mu.
func (s *server) letGoQueued() {
	var gone []string
	for chat, ids := range s.perms.QueuedIn() {
		items, err := s.out.Items(chat)
		if err != nil {
			continue
		}
		waiting := map[string]bool{}
		for _, it := range items {
			waiting[it.ID] = true
		}
		for _, id := range ids {
			if !waiting[id] {
				gone = append(gone, id)
			}
		}
	}
	if len(gone) > 0 {
		s.perms.Unqueue(gone)
	}
}

// pickNext chooses the send that goes next and takes its slot. With nothing to send it says
// whether something else changed (did) and when to look again (wake).
func (s *server) pickNext(now time.Time) (pick *delivery.OutboxItem, did bool, wake time.Time, after func()) {
	groups, err := s.out.Groups()
	if err != nil || len(groups) == 0 {
		return nil, false, time.Time{}, nil
	}
	// With no link, or a socket that is not up yet, every send would fail and count a try, so
	// the whole queue would be set aside. The loop waits instead.
	if s.linkStatus() != "" || !s.wa.Connected() {
		return nil, false, now.Add(outboxLinkWait), nil
	}
	set, _, err := clienv.GroupsIn(s.dir)
	if err != nil {
		return nil, false, now.Add(outboxLinkWait), nil
	}
	parked := parkedNow(s.dir)
	st := delivery.ReadSessions(s.dir, now)
	var best *delivery.OutboxItem
	for _, g := range groups {
		items, err := s.out.Items(g)
		if err != nil || len(items) == 0 {
			continue
		}
		// A clear runs for this group: its sends wait for the set-aside, so nothing lands
		// in a chat /new just emptied. The drop wakes the loop to look again.
		if s.clearing[g] {
			continue
		}
		it := items[0]
		if parked[g] || (!delivery.AllowedTarget(g, set) && st.Channel[g] == 0) {
			return nil, true, time.Time{}, outbound.SetAside(s.dir, &s.orders, s.out, it, st, "its group is gone or is no longer a walkie group")
		}
		switch {
		case it.NotBefore.After(now):
			wake = earliest(wake, it.NotBefore)
		case s.limit.ShareFull(now, g):
			// This group waits for its own share; the others may still go.
			wake = earliest(wake, s.limit.NextSlot(now, g, 1, 1))
		case best == nil || it.Queued.Before(best.Queued):
			best = &it
		}
	}
	if best == nil {
		return nil, false, wake, nil
	}
	if ok, _ := s.takeSlot(now, best.Req.To); !ok {
		return nil, false, earliest(wake, s.limit.NextSlot(now, best.Req.To, 1, 1)), nil
	}
	return best, false, time.Time{}, nil
}

// uploadQueued reads a queued file from its copy and uploads it. why is empty when it worked.
func (s *server) uploadQueued(it delivery.OutboxItem) (*wire.UploadedFile, string) {
	r, resp, ok := s.upload(wire.Request{Cmd: it.Req.Cmd, To: it.Req.To, File: it.Req.File})
	if !ok {
		return nil, resp.Error
	}
	return r.Media, ""
}

// sendPicked sends the item pickNext chose. A send that failed, or a file that did not upload,
// counts a try; after the last one the item is set aside.
func (s *server) sendPicked(it delivery.OutboxItem, media *wire.UploadedFile, uploadWhy string, now time.Time) func() {
	// s.mu was let go for the upload. A /new in that gap set the item aside; it must not go.
	if !s.out.Has(it) {
		return nil
	}
	// The pick came before a clear that still runs: the item waits for the set-aside, so it
	// never lands in the chat /new just emptied.
	if s.clearing[it.Req.To] {
		return nil
	}
	if !s.feedbackNoticeValid(it.Req) {
		s.out.DropSent(it)
		return nil
	}
	st := delivery.ReadSessions(s.dir, now)
	resp := daemonapi.Fail(uploadWhy)
	if uploadWhy == "" {
		resp = s.sendUploaded(it, media, st)
	}
	// A queued text that went out starts its chat's five minutes now.
	// Nobody reads this answer, so the next progress time it carries is not needed.
	_ = orderbook.AcceptProgress(s.dir, it.Req, it.Req.To, resp, orderbook.ProgressClock())
	switch {
	case resp.OK:
		s.feedbackThanked(it)
		s.closeSideQuestion(it, it.Req.Parts[sideQuestionMarkPart])
		s.out.DropSent(it)
		return resp.AfterAnswer
	case resp.ID != "":
		// No answer in time, so the message may be there, or may be lost. It is never sent a
		// second time, but a copy stays and the user hears of it.
		s.closeSideQuestion(it, orderbook.NoEmoji)
		return s.keepUnclear(it, st)
	}
	it.Tries++
	if it.Tries >= outboxTries {
		s.closeSideQuestion(it, orderbook.NoEmoji)
		return outbound.SetAside(s.dir, &s.orders, s.out, it, st, resp.Error)
	}
	it.NotBefore = now.Add(time.Duration(it.Tries) * outboxRetryGap)
	if err := s.out.Update(it); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: outbox:", err)
	}
	return nil
}

// sendUploaded makes one try to send a queued item, with its file when it has one.
func (s *server) sendUploaded(it delivery.OutboxItem, media *wire.UploadedFile, st delivery.SessionState) daemonapi.Response {
	n := delivery.SessionOfChat(st, it.Req.To)
	closing := s.orders.Recorded(s.dir, n, it.Closes)
	req := it.Req
	req.Media = media
	ctx, cancel := s.sendDeadline()
	defer cancel()
	return s.sendTracked(ctx, it, req, st, n, closing)
}

// sendDeadline gives one queued send the time it may take: outboxSendTimeout from now, or the
// context a test hands out through s.sendCtx.
func (s *server) sendDeadline() (context.Context, context.CancelFunc) {
	if s.sendCtx != nil {
		return s.sendCtx()
	}
	return context.WithTimeout(context.Background(), outboxSendTimeout)
}

// feedbackThanked runs once WhatsApp has taken a feedback thank-you. The mark goes on that
// message, and the writing hand comes off the user's /feedback message. A message that only
// may have gone out never gets here, so neither mark moves on a doubt.
func (s *server) feedbackThanked(it delivery.OutboxItem) {
	id := it.Req.Parts["feedback-sent"]
	if id == "" {
		return
	}
	s.react(it.Req.To, it.ID, feedbackThanksEmoji)
	// An item saved before the message ID was kept has nothing to take off.
	if item, err := report.NewFeedbackStore(s.dir).Load(id); err == nil && item.MessageID != "" {
		s.react(item.Origin.Chat, item.MessageID, orderbook.NoEmoji)
	}
}

// sendTracked sends one queued item. A permission prompt reaches the phone in the second its send
// begins, but the table hears of it only when the send left a message id, sent or maybe sent: one
// WhatsApp refused never went out. Until then nothing typed answers the prompt, so a reply that
// comes in while the send runs gets the late line. It runs under s.mu.
func (s *server) sendTracked(ctx context.Context, it delivery.OutboxItem, req wire.Request, st delivery.SessionState, n int, closing []orderbook.OpenOrder) daemonapi.Response {
	began := permNow(s.perms)
	resp := s.sendItem(ctx, it, req, st, n, closing)
	if resp.ID != "" && req.Code != "" {
		s.perms.MoveNote(it.Req.To, it.ID, began)
	}
	return resp
}

// sendItem sends one queued item by its kind. Pins run the same steps a pin that never waited
// runs, so status-id and the Announcement record are written only when the pin goes up.
func (s *server) sendItem(ctx context.Context, it delivery.OutboxItem, req wire.Request, st delivery.SessionState, n int, closing []orderbook.OpenOrder) daemonapi.Response {
	session, _ := strconv.Atoi(it.Req.Parts["session"])
	switch it.Kind {
	case delivery.OutboxPin:
		return chatgroups.PinStatus(ctx, s.wa, filepath.Join(s.dir, "sessions", strconv.Itoa(session)), it.Req.To, it.Req.Pin)
	case delivery.OutboxAnnouncementPin:
		wsID := it.Req.Parts["workspace"]
		w, err := workspaces.LoadIn(s.dir, wsID)
		if err != nil {
			return daemonapi.Fail("Announcement pin load: " + brief.Line(err.Error()))
		}
		// The line must name the dispatcher bound now. A pin for a session that was bound while it
		// waited, but is not any more, has nothing true to say, so it goes without a send.
		if w.DispatcherSession != session {
			fmt.Fprintf(os.Stderr, "walkie: outbox: Announcement pin for session #%d dropped; session #%d is bound now\n", session, w.DispatcherSession)
			// An earlier try of this pin may have recorded it. It never went up, so the record
			// is freed and a later bind of that session pins again.
			if _, err := workspaces.Update(s.dir, wsID, func(cur *workspaces.Workspace) {
				if cur.AnnouncementPin == session {
					cur.AnnouncementPin = 0
				}
			}); err != nil {
				fmt.Fprintln(os.Stderr, "walkie: outbox: cannot free the Announcement pin record:", err)
			}
			return daemonapi.Response{OK: true}
		}
		status, warning := wsops.RecordAndPinAnnouncement(ctx, s.wa, s.dir, wsID, it.Req.To, session)
		if status == "failed" && ctx.Err() != nil {
			// No answer in time, so the line may be up. It is never sent a second time.
			return daemonapi.Response{ID: it.ID, Error: warning}
		}
		if status == "failed" {
			return daemonapi.Fail(warning)
		}
		if warning != "" {
			fmt.Fprintln(os.Stderr, "walkie:", warning)
		}
		return daemonapi.Response{OK: true}
	}
	hold := queuedHold(s.dir, it, n, closing)
	resp := s.sendMessage(ctx, req, st, it.Req.To, it.ID, n, closing, hold)
	if !hold && resp.OK && len(closing) > 0 && it.Req.Parts["close"] == "done" {
		// walkie send may have heard at queue time that this answer would wait for the turn
		// end, and then it marked nothing. The answer closed its items now, so the session
		// shows done now. Writing ✅ again after walkie send did is harmless.
		if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(s.dir, n), "status-mark"), "✅"); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: status mark:", err)
		}
	}
	return resp
}

// queuedHold says whether a queued --done keeps its 💭 until the turn ends. It holds only
// while no turn end came after it was queued: a turn that already ended sends no Stop for it.
func queuedHold(dir string, it delivery.OutboxItem, n int, closing []orderbook.OpenOrder) bool {
	if !holdsDone(dir, it.Req, n, closing) {
		return false
	}
	rec, _ := orderbook.ReadTurnEnd(dir, n)
	return !rec.At.After(it.Queued)
}

// nearLimit is the count that starts the warning: 80 percent of the cap, rounded up. A cap so
// small that 80 percent is already the whole cap gets no warning, since it could only come
// once the cap is full; it returns 0 then.
func nearLimit(limit int) int {
	if n := (limit*8 + 9) / 10; n < limit {
		return n
	}
	return 0
}

// takeSlot takes a send slot the way the limiter does and, when that send brings a cap to 80
// percent, warns the groups it concerns. It runs under s.mu.
func (s *server) takeSlot(now time.Time, to string) (bool, string) {
	ok, why := s.limit.Allow(now, to)
	if ok {
		s.warnNearLimit(now, to)
	}
	return ok, why
}

// warnNearLimit tells a group its own share is almost used, and every group with a live session
// that the number's hourly cap is. Each group hears it once an hour at most. The warning is a
// send in the outbox, so it takes a slot of its own when it goes.
func (s *server) warnNearLimit(now time.Time, to string) {
	hour, inGroup := s.limit.Used(now, to)
	if n := nearLimit(s.limit.PerGroupHour); n > 0 && inGroup == n {
		s.warnGroup(to, inGroup, s.limit.PerGroupHour, s.limit.Oldest(now, to).Add(time.Hour), now)
	}
	if n := nearLimit(s.limit.PerHour); n > 0 && hour == n {
		st := delivery.ReadSessions(s.dir, now)
		live := map[int]bool{}
		for _, n := range st.Live {
			live[n] = true
		}
		back := s.limit.Oldest(now, "").Add(time.Hour)
		for g, n := range st.Group {
			if live[n] {
				s.warnGroup(g, hour, s.limit.PerHour, back, now)
			}
		}
	}
}

func (s *server) warnGroup(group string, used, limit int, back, now time.Time) {
	if s.warned == nil {
		s.warned = map[string]time.Time{}
	}
	if last, ok := s.warned[group]; ok && now.Sub(last) < time.Hour {
		return
	}
	s.warned[group] = now
	s.queueNotice(group, fmt.Sprintf("*walkie:* send limit almost used (%d of %d this hour); more sends wait in the queue from about %s.", used, limit, back.Format("15:04")), now)
}

func earliest(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

// unclearWhy is what the log says about a queued send WhatsApp did not answer in time.
const unclearWhy = "no answer from WhatsApp in time; it may not have arrived"

// keepUnclear handles a queued send that got no answer in time. It may be on the phone, so its
// orders stay closed and it is never sent again. It may also be lost, so a copy goes to failed/
// and the user gets a push to check the chat. A question still sends its own push, since a push
// for a message that did arrive does no harm.
func (s *server) keepUnclear(it delivery.OutboxItem, st delivery.SessionState) func() {
	if err := s.out.Fail(it); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: outbox:", err)
	}
	what, fate := "A queued message", "kept"
	if it.Private() {
		what, fate = "The result of a command", "deleted"
	}
	fmt.Fprintf(os.Stderr, "walkie: outbox: %s %s %s: %s\n", it.Req.To, it.ID, fate, unclearWhy)
	doubt := outbound.PushAbout(s.dir, it, st, what+" may not have arrived; check the chat.", false)
	own := s.afterSend(it.Req.To, "", wire.Request{Push: it.Req.Push})
	return func() {
		doubt()
		if own != nil {
			own()
		}
	}
}
