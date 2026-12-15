package app

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"

	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/permission"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// permCodeShape is a prompt code: a session number, then the random characters.
var permCodeShape = regexp.MustCompile(`^[1-9][0-9]?[a-z0-9]{3}$`)

// permCodeOf reads the code a hook sent with the wait of session n: lower case, the session's own
// number, then exactly three characters. It gives "" when the hook is older or sent anything
// else, so a code of another session never answers this one.
func permCodeOf(code string, n int) string {
	code = strings.ToLower(strings.TrimSpace(code))
	prefix := strconv.Itoa(n)
	if !permCodeShape.MatchString(code) || !strings.HasPrefix(code, prefix) || len(code) != len(prefix)+permission.PermCodeRandom {
		return ""
	}
	return code
}

// permCodeSession reads the session at the front of a prompt code, all but its last
// PermCodeRandom characters, and the code as permCodeOf takes it for that session. The code is ""
// when permCodeOf would not take it.
func permCodeSession(code string) (int, string) {
	code = strings.ToLower(strings.TrimSpace(code))
	if len(code) <= permission.PermCodeRandom {
		return 0, ""
	}
	n, err := strconv.Atoi(code[:len(code)-permission.PermCodeRandom])
	if err != nil {
		return 0, ""
	}
	return n, permCodeOf(code, n)
}

// sendNoted runs a send. When it carries a prompt code and got a message id, it went out, may
// have, or waits in the outbox, so the code is noted: the phone may show it while no wait is open
// for it, and no other prompt in that chat may draw it. The session is the number in the code,
// never the chat's own session. The second is the one the send began in, when its id was made.
// A queued prompt keeps its note however long it waits, until the outbox sends it or lets it go.
func (s *server) sendNoted(ctx context.Context, r wire.Request, to string, set map[string]bool) daemonapi.Response {
	n, code := permCodeSession(r.Code)
	if code == "" {
		return s.handleSend(ctx, r, to, set)
	}
	at := permNow(s.perms)
	resp := s.handleSend(ctx, r, to, set)
	switch {
	case resp.ID != "" && resp.Status == "queued":
		s.perms.NoteQueued(to, code, n, resp.ID, at)
	case resp.ID != "":
		s.perms.NoteCode(to, code, n, resp.ID, at)
	}
	return resp
}

// permNow is the second on the clock of the prompt waits. A test moves that clock under its lock.
func permNow(p *permission.PermWaits) int64 {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	return p.Now().Unix()
}

// permTyped reads a typed answer: exactly allow or deny, one space, and then a session number or
// a prompt code, with the case and the spaces around it ignored. Anything more or less is not an
// answer.
func permTyped(text string) (word, arg string, ok bool) {
	word, arg, found := strings.Cut(strings.ToLower(strings.TrimSpace(text)), " ")
	if !found || (word != "allow" && word != "deny") || !(statedir.SessionNumber.MatchString(arg) || permCodeShape.MatchString(arg)) {
		return "", "", false
	}
	return word, arg, true
}

// answersTypedPrompt reads a typed allow or deny in an Announcement as the answer to a prompt. A
// swipe-reply there arrives with no text and no quote, so the answer is typed. A forwarded
// message, or one that quotes another, is never an answer. Only an Announcement of the session's
// own workspace may speak for it; its group needs the swipe-reply. A message that was already
// used as an answer is never read again. Such a message is the answer, so it never reaches the
// dispatcher as an order.
//
// A code answers the open prompt it was printed on, when the message was sent after the second
// that prompt opened. A code two open prompts showed answers neither: the chat gets one line
// that holds no code. A code sent before its prompt opened was typed off an older prompt, so it
// answers nothing and the chat gets one line that holds no code either. So does a code the phone
// shows here that no wait holds: a prompt went out with no wait, showed the code but did not get
// it, or ended in the last 2 windows. Without the line the message would go to the dispatcher,
// and the user would think the tool was approved. allow <n> is the shortcut for the simple case:
// AnswerTyped checks the time rules. When the shortcut is refused while session n has an open
// prompt with a code here, the reply points at that prompt and never holds a code: the user may
// not have read the prompt that is open now. Else, when session n has a prompt open here that was
// sent with no code, the reply sends the user to the terminal.
func (s *server) answersTypedPrompt(m wire.InMsg) bool {
	word, arg, ok := permTyped(m.Text)
	if !ok || m.Forwarded || m.Quoted != "" || m.Image != nil || m.Voice != nil || m.Attachment != nil {
		return false
	}
	st := delivery.ReadSessions(s.dir, time.Now())
	if st.Announcement[m.Chat] == 0 {
		return false
	}
	speaks := func(n int) bool { return permission.ChatSpeaksFor(st, m.Chat, n) }
	outcome, asker := s.perms.AnswerCode(m.Chat, arg, word, m.ID, m.Time, speaks)
	if outcome == permission.CodeAnswered {
		return true
	}
	if n, ok := s.perms.SharedCode(m.Chat, arg, speaks); ok {
		return s.tell(m.Chat, m.ID, n, "#"+strconv.Itoa(n)+" showed that code on two permission prompts, so it answers neither. Answer in the terminal.")
	}
	if outcome == permission.CodeLate {
		return s.tell(m.Chat, m.ID, asker, "#"+strconv.Itoa(asker)+": that code is older than this prompt, so it answered nothing. Type the code on the prompt above.")
	}
	if n, ok := s.perms.NoWaitCode(m.Chat, arg); ok && speaks(n) {
		return s.tell(m.Chat, m.ID, n, "#"+strconv.Itoa(n)+": no prompt waits for that code here. If the tool still asks, answer in the terminal.")
	}
	if !statedir.SessionNumber.MatchString(arg) {
		return false
	}
	n, _ := strconv.Atoi(arg)
	if !permission.ChatSpeaksFor(st, m.Chat, n) {
		return false
	}
	if s.perms.AnswerTyped(m.Chat, n, word, m.Time, m.ID) || s.tellCodes(m.Chat, m.ID, n) {
		return true
	}
	// A prompt sent with no code takes no typed answer. Without the line the message would go to
	// the dispatcher, and the user would wait for an answer that never comes.
	if s.perms.HasNoCode(m.Chat, n) {
		return s.tell(m.Chat, m.ID, n, "#"+strconv.Itoa(n)+": answer that prompt in the terminal.")
	}
	return false
}

// tellCodes answers a refused allow <n> or deny <n> with a line that points at the prompt above,
// when session n has an open prompt with a code in chat. The line holds no code. It says whether
// it did, so the message is not an order.
func (s *server) tellCodes(chat, msgID string, n int) bool {
	if !s.perms.HasOpenCode(chat, n) {
		return false
	}
	return s.tell(chat, msgID, n, "#"+strconv.Itoa(n)+" has a permission prompt waiting above. Type the code on its last line.")
}

// tell answers a typed allow or deny that took no prompt with one line, and marks the message
// as dealt with, so it is never read as an answer again and never reaches the dispatcher as an
// order. The line goes out in the background, so the inbound worker does not wait on WhatsApp.
func (s *server) tell(chat, msgID string, n int, text string) bool {
	s.perms.Mu.Lock()
	s.perms.NoteAnswered(msgID)
	s.perms.Mu.Unlock()
	s.background(func() { s.replyIn(n, chat, text) })
	return true
}
