package watching

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/queue"
	"walkie/internal/wire"
)

// WatchPoll is how often an open wait looks for its session's stop flag: a stop must not
// wait for a message that may never come. It is a variable so a test can make it short.
var WatchPoll = time.Second

// WatchAckWait is how long the watcher waits for the daemon's answer to an ack. It is a
// variable so a test does not have to wait ten seconds.
var WatchAckWait = 10 * time.Second

// WatchSilenceAfter is how long an open wait may read nothing before the watcher treats the
// daemon as gone. The daemon sends a keepalive every queue.KeepaliveEvery, so three missed ones
// mean it is not serving this line. It is a variable so a test can make it short.
var WatchSilenceAfter = 3 * queue.KeepaliveEvery

// QueueWaiter is one open wait or peek on a session's queue.
type QueueWaiter struct {
	Conn net.Conn
	Dec  *json.Decoder
	// Frame gets a signal each time the daemon sends a good answer, keepalives included.
	Frame chan struct{}
	// Holding is true while the daemon keeps replies for this connection that no ack took.
	Holding bool
}

// OpenWait asks the daemon for this session's next replies. wait blocks until something
// comes; peek answers at once.
func OpenWait(c *clienv.Env, ctx context.Context, n int, peek bool) (*QueueWaiter, error) {
	conn, err := net.DialTimeout("unix", c.Socket(), 2*time.Second)
	if err != nil {
		return nil, daemonapi.ErrNoDaemon
	}
	cmd := "wait"
	if peek {
		cmd = "peek"
	}
	if err := json.NewEncoder(conn).Encode(wire.Request{Cmd: cmd, To: strconv.Itoa(n)}); err != nil {
		conn.Close()
		return nil, daemonapi.ErrNoDaemon
	}
	return &QueueWaiter{Conn: conn, Dec: json.NewDecoder(bufio.NewReader(conn)), Frame: make(chan struct{}, 1)}, nil
}

// Close ends the connection. Replies this run got but did not ack are first handed back,
// and Close waits for the daemon to say so: the next watch must find them in the queue.
// An older daemon just ends the line, and a silent one is given up on after WatchAckWait.
func (w *QueueWaiter) Close() {
	if w.Holding && json.NewEncoder(w.Conn).Encode(wire.Request{Cmd: "release"}) == nil {
		w.Conn.SetReadDeadline(time.Now().Add(WatchAckWait))
		w.Next(0)
	}
	w.Conn.Close()
}

// Next reads the next answer, skipping the keepalive lines an idle wait sends. A silence of
// more than the bound before any line, keepalives included, ends it with a timeout error.
// Zero leaves the connection's own deadline alone.
func (w *QueueWaiter) Next(silence time.Duration) (daemonapi.Response, error) {
	for {
		if silence > 0 {
			w.Conn.SetReadDeadline(time.Now().Add(silence))
		}
		var resp daemonapi.Response
		if err := w.Dec.Decode(&resp); err != nil {
			return daemonapi.Response{}, err
		}
		if resp.OK {
			select {
			case w.Frame <- struct{}{}:
			default:
			}
		}
		if resp.Keepalive {
			continue
		}
		return resp, nil
	}
}

// Ack tells the daemon the batch is taken for good. It is sent only after every reply in the
// batch is confirmed, and the daemon's own answer is what proves the drop. keep names the
// quiet items no handed-over message carried: the daemon leaves those in the queue.
func (w *QueueWaiter) Ack(keep ...string) error {
	req := wire.Request{Cmd: "ack"}
	if len(keep) > 0 {
		req.Parts = map[string]string{"keep": strings.Join(keep, ",")}
	}
	if err := json.NewEncoder(w.Conn).Encode(req); err != nil {
		return lostLine{err}
	}
	// A daemon that stays up but stops serving this line must not hold the watcher here.
	w.Conn.SetReadDeadline(time.Now().Add(WatchAckWait))
	defer w.Conn.SetReadDeadline(time.Time{})
	resp, err := w.Next(0)
	if err != nil {
		return lostLine{err}
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	w.Holding = false
	return nil
}

// ErrNoAnswer says the daemon took the wait and then went quiet or closed the line.
var ErrNoAnswer = errors.New("no answer from the walkie daemon")

// IsWalkieSideFailure says whether an error is walkie's own trouble, which clears by itself:
// no daemon, a line that dropped, or a wait the daemon still counts as open from the watcher
// before. Anything else is a real problem, and the watcher ends with it.
func IsWalkieSideFailure(err error) bool {
	return errors.Is(err, daemonapi.ErrNoDaemon) || errors.Is(err, ErrNoAnswer) ||
		strings.Contains(err.Error(), daemonapi.WaitOpenText)
}

// lostLine is a read or write that failed because the daemon's line dropped. It keeps the
// text of the cause and counts as ErrNoAnswer, so it is retried like a wait that went quiet.
type lostLine struct{ cause error }

func (e lostLine) Error() string { return e.cause.Error() }

func (e lostLine) Unwrap() error { return e.cause }

func (e lostLine) Is(target error) bool { return target == ErrNoAnswer }
