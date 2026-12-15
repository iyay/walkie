package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"walkie/internal/brief"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// bindDispatcher records the one session that may act in a workspace's Announcement channel.
// Two live claims are refused; a stopped owner can be replaced.
func bindDispatcher(dir, workspaceID string, n int) error {
	d := filepath.Join(dir, "sessions", strconv.Itoa(n))
	if strings.TrimSpace(statedir.SessionFile(d, "workspace")) != workspaceID {
		return fmt.Errorf("session #%d is not bound to workspace %s", n, workspaceID)
	}
	_, err := workspaces.UpdateCheck(dir, workspaceID, func(w *workspaces.Workspace) error {
		if have := w.DispatcherSession; have != 0 && have != n {
			if wsops.SessionLive(filepath.Join(dir, "sessions", strconv.Itoa(have)), time.Now()) {
				return fmt.Errorf("workspace %s is bound to live session #%d", workspaceID, have)
			}
		}
		w.DispatcherSession = n
		// A start launches its dispatcher without waiting, so this bind is the first proof the
		// launch came up. A closed dispatcher that starts again is registered too, or init
		// would call it detached and refuse.
		if w.DispatcherStage == "started" || w.DispatcherStage == "detached" {
			w.DispatcherStage = "registered"
		}
		return nil
	})
	return err
}

// workspaceBind is the daemon command that binds a session's workspace Announcement channel.
func (s *server) workspaceBind(ctx context.Context, r wire.Request) daemonapi.Response {
	n, err := strconv.Atoi(strings.TrimSpace(r.Parts["session"]))
	if err != nil || n <= 0 {
		return daemonapi.Fail("workspacebind needs a session number")
	}
	// A record nobody can read names no old owner, so only this session's link goes below.
	before, _ := workspaces.LoadIn(s.dir, r.To)
	if err := bindDispatcher(s.dir, r.To, n); err != nil {
		return daemonapi.Fail(brief.Line(err.Error()))
	}
	// A session that was a worker, or a dispatcher this bind replaced, holds the link of a
	// chat that is not its channel now. It goes before the answer; the right link comes after.
	dropLink(s.dir, n)
	if old := before.DispatcherSession; old != 0 && old != n {
		dropLink(s.dir, old)
	}
	status, warning := s.pinDispatcher(ctx, r.To, n)
	resp := daemonapi.Response{OK: true, Parts: map[string]string{"pin_status": status, "pin_warning": warning}}
	// The link is asked once the bind is answered, so a slow or refused ask never holds up
	// or fails the bind. Without it a tap on the push only opens WhatsApp.
	if w, err := workspaces.LoadIn(s.dir, r.To); err == nil && w.Announcement != "" {
		resp.AfterAnswer = func() { s.saveDispatcherLink(r.To, n, w.Announcement) }
	}
	return resp
}

// dropLink removes session n's saved invite link, so its push opens WhatsApp until a right
// link is saved.
func dropLink(dir string, n int) {
	if err := os.Remove(filepath.Join(statedir.SessionDir(dir, n), "link")); err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(os.Stderr, "walkie: session #%d: old invite link not removed: %v\n", n, err)
	}
}

// saveDispatcherLink saves the Announcement's invite link in dispatcher n's folder, where its
// push reads the chat a tap opens. The ask holds no lock, so the binding is read again before
// the write: a link only lands for the chat the session is still bound to.
func (s *server) saveDispatcherLink(wsID string, n int, announcement string) {
	ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
	defer cancel()
	link, err := s.wa.InviteLink(ctx, announcement)
	if err != nil {
		fmt.Fprintf(os.Stderr, "walkie: session #%d: no invite link for its Announcement: %s\n", n, brief.Line(err.Error()))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d := statedir.SessionDir(s.dir, n)
	w, err := workspaces.LoadIn(s.dir, wsID)
	if err != nil || w.DispatcherSession != n || w.Announcement != announcement || !statedir.FileExists(d) {
		return
	}
	if err := statedir.WriteFile(filepath.Join(d, "link"), link+"\n"); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: session #%d: invite link not saved: %v\n", n, err)
	}
}

// dispatcherLinkTries remembers the dispatcher links this daemon run already asked for, so a
// reconnect never asks WhatsApp again for one it refused.
type dispatcherLinkTries struct {
	mu   sync.Mutex
	done map[string]bool
}

// first tells whether this is the run's first ask for session n's link to announcement.
func (t *dispatcherLinkTries) first(n int, announcement string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	key := strconv.Itoa(n) + " " + announcement
	if t.done[key] {
		return false
	}
	if t.done == nil {
		t.done = map[string]bool{}
	}
	t.done[key] = true
	return true
}

// fillDispatcherLinks runs once WhatsApp is connected. Each bound dispatcher's link is asked
// again, at most once a run: one bound before walkie saved links has none, or still has the
// link of the worker group it came from. A refused ask keeps the file. A dispatcher folder
// that is no longer bound loses its link, since that chat is not its channel now.
func (s *server) fillDispatcherLinks(tries *dispatcherLinkTries) {
	st := delivery.ReadSessions(s.dir, time.Now())
	for n, dispatcher := range st.Dispatchers {
		if !dispatcher {
			continue
		}
		// A record nobody can read proves nothing, so the link stays as it is.
		w, err := workspaces.LoadIn(s.dir, st.WorkspaceOf[n])
		if err != nil {
			continue
		}
		if w.DispatcherSession != n || w.Announcement == "" {
			s.dropUnboundLink(w.ID, n)
			continue
		}
		if tries.first(n, w.Announcement) {
			s.saveDispatcherLink(w.ID, n, w.Announcement)
		}
	}
}

// pinDispatcher records an attempt before any send, so uncertain sends never repeat.
// Callers get the current outcome; an older marker proves only that an attempt was recorded.
func (s *server) pinDispatcher(ctx context.Context, wsID string, n int) (status, warning string) {
	defer func() {
		if warning != "" {
			fmt.Fprintln(os.Stderr, "walkie:", warning)
		}
	}()
	w, err := workspaces.LoadIn(s.dir, wsID)
	if err != nil {
		return "failed", "Announcement pin load: " + brief.Line(err.Error())
	}
	if w.Announcement == "" {
		return "failed", "Announcement pin: no Announcement is recorded"
	}
	if w.AnnouncementPin == n {
		return "previous-attempt", ""
	}
	return s.sendOrQueueAnnouncementPin(ctx, wsID, w.Announcement, n)
}

// sendOrQueueAnnouncementPin pins session n's line in the Announcement now, or queues the pin
// when older sends wait or the rate limit is full. A bind runs it once for each dispatcher, and
// a /new that cleared the Announcement runs it again. The caller holds s.mu.
func (s *server) sendOrQueueAnnouncementPin(ctx context.Context, wsID, announcement string, n int) (status, warning string) {
	now := time.Now()
	if s.othersWait(now, announcement) || !s.limit.Free(now, announcement) {
		// The pin waits in the outbox and is recorded only when it goes, so a pin that is set
		// aside leaves a later bind free to pin. One waiting pin is enough.
		if s.out.AnnouncementPinWaits(announcement, wsID, n) {
			return "queued", ""
		}
		req := wire.Request{Cmd: "pin", To: announcement, Parts: map[string]string{"workspace": wsID, "session": strconv.Itoa(n)}}
		if _, err := s.out.Add(delivery.OutboxItem{ID: s.wa.NewID(), Kind: delivery.OutboxAnnouncementPin, Req: req, Queued: now}); err != nil {
			return "failed", "Announcement pin queue: " + brief.Line(err.Error())
		}
		s.wakeOutbox()
		return "queued", ""
	}
	s.takeSlot(now, announcement)
	return wsops.RecordAndPinAnnouncement(ctx, s.wa, s.dir, wsID, announcement, n)
}

// dropUnboundLink drops dispatcher n's link once the record, read again under the lock, still
// does not bind it. A bind that landed since the first read keeps its fresh link.
func (s *server) dropUnboundLink(wsID string, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w, err := workspaces.LoadIn(s.dir, wsID); err == nil && w.DispatcherSession == n && w.Announcement != "" {
		return
	}
	dropLink(s.dir, n)
}
