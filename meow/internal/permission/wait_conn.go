package permission

import (
	"bufio"
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/wire"
)

// PermBudget is all the time the permission guard may take, from its start to its answer.
// The harness gives the hook 660 seconds, so the guard ends well before it is killed.
var PermBudget = 600 * time.Second

// PermReadyWait is how long the guard waits for the daemon to say the prompt's wait is open,
// before it asks for the prompt's unread mark. An older daemon never says so; after this time
// the guard goes on anyway, so the prompt is still marked. The push does not wait: it rides
// the send, and it reaches the phone long after the wait is open.
var PermReadyWait = 2 * time.Second

// PermWaitConn is one open permission wait: its connection, and the lines the daemon wrote
// on it. The channel closes when the connection ends.
type PermWaitConn struct {
	conn  net.Conn
	lines chan daemonapi.Response
	// last is a line read early that already ended the wait, when ended is true.
	last  daemonapi.Response
	ended bool
}

// OpenPermWait asks the daemon to hold the prompt open for up to left, and tells it which chat
// took the prompt and which code it carries, so the outcome line and a typed answer find it. It
// has its own connection, since the usual request deadline is far too short. It returns once the
// daemon says the wait is open, or after PermReadyWait, and nil when the daemon cannot be asked.
func OpenPermWait(c *clienv.Env, n int, id, chat, code string, left time.Duration) *PermWaitConn {
	conn, err := net.DialTimeout("unix", c.Socket(), 2*time.Second)
	if err != nil {
		return nil
	}
	conn.SetDeadline(time.Now().Add(left + 5*time.Second))
	r := wire.Request{Cmd: "permwait", To: strconv.Itoa(n), ID: id, Chat: chat, Code: code, Text: strconv.Itoa(int(left / time.Second))}
	if json.NewEncoder(conn).Encode(r) != nil {
		conn.Close()
		return nil
	}
	w := &PermWaitConn{conn: conn, lines: make(chan daemonapi.Response, 2)}
	// The lines are read on their own goroutine, so waiting for the first one can stop in
	// time without breaking the reader for the answer that comes later.
	go func() {
		defer close(w.lines)
		dec := json.NewDecoder(bufio.NewReader(conn))
		for {
			var resp daemonapi.Response
			if dec.Decode(&resp) != nil {
				return
			}
			w.lines <- resp
			if !resp.Keepalive {
				return
			}
		}
	}()
	timer := time.NewTimer(PermReadyWait)
	defer timer.Stop()
	select {
	case resp, ok := <-w.lines:
		// Anything but the ready line ends the wait: a refusal, or an older daemon's answer.
		if !ok || !resp.Keepalive {
			w.last, w.ended = resp, true
		}
	case <-timer.C:
	}
	return w
}

// Answer waits for the user's answer and gives back allow, deny, or "" for no answer. A
// ready line that came late is skipped.
func (w *PermWaitConn) Answer() string {
	defer w.conn.Close()
	for !w.ended {
		resp, ok := <-w.lines
		w.last, w.ended = resp, !ok || !resp.Keepalive
	}
	if !w.last.OK {
		return ""
	}
	return PermAnswer(w.last.Text)
}

// PermAnswer is the answer a reply gives, or "" when it is not exactly allow or deny.
func PermAnswer(text string) string {
	switch w := strings.ToLower(strings.TrimSpace(text)); w {
	case "allow", "deny":
		return w
	}
	return ""
}
