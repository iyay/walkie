package app

import (
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"time"

	"walkie/internal/daemonapi"
	"walkie/internal/permission"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// permSeconds reads how long a wait may last: a whole number of seconds above 0, capped.
func permSeconds(text string) (time.Duration, error) {
	secs, err := strconv.Atoi(text)
	if err != nil || secs < 1 {
		return 0, errors.New("permwait needs a number of seconds above 0")
	}
	// Compare before multiplying: a huge number would wrap round to a negative wait.
	if secs >= int(permission.MaxPermWait/time.Second) {
		return permission.MaxPermWait, nil
	}
	return time.Duration(secs) * time.Second, nil
}

// servePermWait holds one permission prompt open until the user answers it on WhatsApp,
// its time runs out, or the hook goes away. Like wait, it runs outside the server's lock and
// its deadline.
func (s *server) servePermWait(conn net.Conn, dec *json.Decoder, r wire.Request) {
	enc := json.NewEncoder(conn)
	if !statedir.SessionNumber.MatchString(r.To) || r.ID == "" {
		enc.Encode(daemonapi.Fail("permwait needs a session number and a message id"))
		return
	}
	limit, err := permSeconds(r.Text)
	if err != nil {
		enc.Encode(daemonapi.Fail(err.Error()))
		return
	}
	n, _ := strconv.Atoi(r.To)
	key := permission.PermKey{N: n, ID: r.ID}
	p := s.perms
	ch := make(chan string, 1)
	p.Mu.Lock()
	if _, ok := p.Open[key]; ok {
		p.Mu.Unlock()
		enc.Encode(daemonapi.Fail("this prompt already has a wait"))
		return
	}
	p.Open[key] = ch
	// The send of this prompt noted its code under this message id. That note is this prompt's
	// own, so it takes nothing away, and the prompt opened at the note's second. A code that a
	// recent prompt of this chat had is not registered. One an open prompt or another noted prompt
	// shows too is taken from both. Such a prompt takes the shortcut only while it is its session's
	// one recent prompt there, a swipe-reply in its group, or the answer in the terminal. A wait
	// with no code of this session, missing or wrong, is marked NoCode: no typed message answers it.
	code := permCodeOf(r.Code, n)
	own, shared, dropped := p.DrawCode(r.Chat, code, r.ID)
	p.Meta[key] = permission.PermMeta{Chat: r.Chat, Opened: p.Now().Unix(), Code: own, Shared: shared, Dropped: dropped, NoCode: code == ""}
	p.Mu.Unlock()
	// The hook asks for the prompt's unread mark only after this line, so a quick
	// swipe-reply always finds the wait open.
	enc.Encode(daemonapi.Response{OK: true, Keepalive: true})

	// A hook that ends, or a harness that kills it, closes the socket. The wait goes at
	// once, so a later reply to that prompt reaches the agent as an ordinary order.
	gone := make(chan struct{})
	go func() {
		var next wire.Request
		dec.Decode(&next)
		close(gone)
	}()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	var word string
	select {
	case word = <-ch:
	case <-gone:
		if !p.Drop(key) {
			// The answer came in just as the hook left; nobody is left to hand it to.
			<-ch
		}
		return
	case <-timer.C:
		if !p.Drop(key) {
			word = <-ch
		}
	}
	enc.Encode(daemonapi.Response{OK: true, Text: word})
	// The line goes to the chat the prompt was sent to, which is the Announcement for a prompt
	// the group would not take.
	// The line names the session, so an answer typed in the Announcement says whose prompt it was.
	switch word {
	case "allow":
		s.replyIn(n, r.Chat, "Allowed for #"+strconv.Itoa(n)+".")
	case "deny":
		s.replyIn(n, r.Chat, "Denied for #"+strconv.Itoa(n)+".")
	default:
		s.replyIn(n, r.Chat, "No answer in time; the prompt is now in the terminal.")
	}
}
