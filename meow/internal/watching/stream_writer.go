package watching

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/statedir"
)

const (
	// StreamLinesPerMinute is how many item lines the stream prints in any minute. Monitor
	// stops a command that prints too much, and does not say how much. This number is a guess.
	StreamLinesPerMinute = 20
	streamWindow         = time.Minute
	// StreamRearmAfter is when the stream ends by itself. Monitor stops a command after 30
	// minutes. A stream cut that way could be caught in the middle of a line, and the agent
	// would start it again in a way that wakes a stopped session.
	StreamRearmAfter = 25 * time.Minute
	StreamRearmLine  = "STREAM REARM: start the stream again"
)

// StreamIdleLine ends a stream that had nothing to do. It names the session, so the agent can
// copy the command it starts next.
func StreamIdleLine(n int) string {
	return fmt.Sprintf("STREAM IDLE: start walkie watch %d as a background job", n)
}

const (
	// WatchRearm means the stream used its 25 minutes, before Monitor's 30-minute cap.
	// Nothing is lost: what it did not print stays in the queue, and a pause stays a pause.
	WatchRearm WatchKind = "rearm"
	// WatchLostReader means a write to stdout failed, so nobody reads this stream any more.
	WatchLostReader WatchKind = "lost-reader"
	// WatchStreamIdle is a rearm of a stream that printed no item for a session with no open
	// order. A plain watch can wait for the next item then, and it has no time cap.
	WatchStreamIdle WatchKind = "stream-idle"
)

// ErrStreamRearm ends a wait or a hold-back when the stream's time is over.
var ErrStreamRearm = errors.New("the stream used its 25 minutes")

// errStreamLost ends a batch when a line could not be written.
var errStreamLost = errors.New("the stream's reader is gone")

// StreamPause is how the stream waits when it holds lines back. A stop mark ends the wait
// early. A test replaces it.
var StreamPause = func(ctx context.Context, c *clienv.Env, n int, d time.Duration) {
	PauseUnlessStopped(c, ctx, n, d)
}

type rearmKey struct{}

// WithRearm gives a stream the time it must end at.
func WithRearm(ctx context.Context, at time.Time) context.Context {
	return context.WithValue(ctx, rearmKey{}, at)
}

// RearmDue says whether the stream's time is over. A watcher that is no stream has no such
// time, so it never says yes.
func RearmDue(ctx context.Context) bool {
	at, ok := ctx.Value(rearmKey{}).(time.Time)
	return ok && !clienv.RetryNow().Before(at)
}

// HandoffGate is what an adapter can add to Deliver: set the pace, end the batch when its
// reader is gone, and name why a handed-over reply counts as read. Only the stream's adapter
// has it.
type HandoffGate interface {
	// BeforeAdmit runs before a reply is handed over. It may wait. left is the replies of the
	// batch not handled yet, this one included. An error ends the batch before it touches
	// the reply, so the reply stays in the queue.
	BeforeAdmit(ctx context.Context, left int) error
	// ConfirmNote is the history line of a reply that was handed over.
	ConfirmNote() string
	// Finish runs after the last reply. An error keeps the batch from being acked.
	Finish() error
}

// StreamWriter is the stream's stdout. It keeps the first error and then refuses every write,
// so nothing is printed to a reader that is gone, not even a later notice.
type StreamWriter struct {
	mu  sync.Mutex
	W   io.Writer
	err error
}

func (s *StreamWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return 0, s.err
	}
	n, err := s.W.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	if err != nil {
		s.err = err
	}
	return n, err
}

// Failed is the first write error, or nil.
func (s *StreamWriter) Failed() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// streamLimiter remembers when the last item lines were printed.
type streamLimiter struct{ times []time.Time }

func (l *streamLimiter) record(now time.Time) { l.times = append(l.times, now) }

// wait is how long until one more item line fits in the minute; zero means it fits now.
func (l *streamLimiter) wait(now time.Time) time.Duration {
	gone := 0
	for gone < len(l.times) && !l.times[gone].Add(streamWindow).After(now) {
		gone++
	}
	l.times = l.times[gone:]
	if len(l.times) < StreamLinesPerMinute {
		return 0
	}
	return l.times[len(l.times)-StreamLinesPerMinute].Add(streamWindow).Sub(now)
}

// StreamAdapter prints each reply as a line of the stream. The write is the handoff, and it
// counts as read, because Monitor puts the line into the conversation of the process that
// started the stream. If that process dies, so does the stream.
type StreamAdapter struct {
	C   *clienv.Env
	N   int
	W   *StreamWriter
	lim streamLimiter
	// toldAt is when the stream last said that lines wait, so it says it once a minute.
	toldAt time.Time
	// printed counts the item lines, so the stream knows at its end whether it had work.
	printed int
}

// Admit writes the line. A write that fails proves nothing about the reader, so the reply stays
// uncertain with the reason.
func (a *StreamAdapter) Admit(_ context.Context, item delivery.Routed, rec delivery.Record) (delivery.Admission, error) {
	if _, err := fmt.Fprintln(a.W, harnesskit.ReplyLine(item, rec)); err != nil {
		return delivery.AdmissionUncertain, fmt.Errorf("the stream could not write it: %w", err)
	}
	a.lim.record(clienv.RetryNow())
	a.printed++
	return delivery.AdmissionConfirmed, nil
}

func (a *StreamAdapter) ConfirmNote() string { return "printed to a stream" }

func (a *StreamAdapter) Finish() error {
	if err := a.W.Failed(); err != nil {
		return fmt.Errorf("%w: %v", errStreamLost, err)
	}
	return nil
}

// BeforeAdmit holds a reply back while the minute is full. No reply is dropped: the stream
// waits and prints it later. A stop mark, the end of the stream's time or a gone reader ends
// the wait, and the reply stays in the queue.
func (a *StreamAdapter) BeforeAdmit(ctx context.Context, left int) error {
	if err := a.Finish(); err != nil {
		return err
	}
	for {
		wait := a.lim.wait(clienv.RetryNow())
		if wait <= 0 {
			return nil
		}
		if RearmDue(ctx) {
			return ErrStreamRearm
		}
		if now := clienv.RetryNow(); a.toldAt.IsZero() || now.Sub(a.toldAt) >= streamWindow {
			a.toldAt = now
			fmt.Fprintf(a.W, "%d more items wait; they come next\n", left)
		}
		if err := a.Finish(); err != nil {
			return err
		}
		StreamPause(ctx, a.C, a.N, wait)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if statedir.FileExists(filepath.Join(a.C.SessionDir(a.N), "stop")) {
			return ErrWatchStopped
		}
		// Checked before the next lap, or a pause that ran out the time would print.
		if RearmDue(ctx) {
			return ErrStreamRearm
		}
	}
}
