package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/platform"
	"walkie/internal/queue"
	"walkie/internal/wire"
)

// unwatchedNoticeText is what the user hears when an order waits and nobody reads the session.
const unwatchedNoticeText = "No agent is reading this session right now. Your message is kept and reaches it when its watcher starts."

// unwatchedDelay is how long an order may wait before the daemon looks for a reader. A watcher
// that prints a batch and starts again is back well inside it, so it never raises a false notice.
const unwatchedDelay = 2 * time.Minute

// watchForReader looks again after unwatchedDelay at an order just queued, and speaks up if
// nobody reads the session by then. Only the user's own orders count; a paused session has its
// own notice. It is safe to call with s.mu held: it only starts a timer.
func (s *server) watchForReader(r delivery.Routed, chat string) {
	if s.unwatchedTimer == nil || r.Kind != "ORDER" || queue.PauseKey(filepath.Join(s.dir, "sessions", strconv.Itoa(r.N))) != "" {
		return
	}
	queuedAt := platform.LeaseNow()
	s.unwatchedTimer(unwatchedDelay, func() {
		if s.q.ClaimUnwatchedNotice(s.dir, r.N, r.ID, queuedAt) {
			s.tellUnwatched(chat)
		}
	})
}

// tellUnwatched says in the chat an order came from that no agent reads its session. It goes
// out the way any send does, so it must not run under s.mu.
func (s *server) tellUnwatched(chat string) {
	if r := s.handle(wire.Request{Cmd: "send", To: chat, Text: unwatchedNoticeText}); !r.OK {
		fmt.Fprintln(os.Stderr, "walkie: could not say a session has no reader:", r.Error)
	}
}
