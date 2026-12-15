// Package permission keeps the permission prompts that wait for a WhatsApp answer: which are
// open, which ended, and which messages already answered one.
package permission

import (
	"math"
	"sync"
	"time"
)

// MaxPermWait caps how long a permission prompt waits for a WhatsApp answer. The hook that
// asks gets 660 seconds from its harness, so its wait must end well before that.
const MaxPermWait = 600 * time.Second

// PermKey names one open permission prompt: the session and the message that asked.
type PermKey struct {
	N  int
	ID string
}

// PermWaits holds the permission prompts waiting for an answer. It has its own lock, never
// the server's, so a prompt that waits for minutes never holds up a send.
type PermWaits struct {
	Mu   sync.Mutex
	Open map[PermKey]chan string
	// Meta says where each open prompt was sent, when it opened and which code it carries, so
	// a typed answer finds the prompt it names. A wait with no entry here took no typed answer.
	Meta map[PermKey]PermMeta
	// Closed remembers the prompts that ended, so a late allow <n> cannot land on a newer
	// prompt of the same session.
	Closed []permClosed
	// notes are the prompts that went out with a code and have no wait yet. Such a prompt is on
	// the phone, and its wait may never open, so its code must stay taken all the same.
	notes []permNote
	// shown is the second an open prompt went out, when it was noted before its wait opened. It
	// opened then, not when its wait did.
	shown map[PermKey]int64
	// queued are the prompts the outbox still holds, by message id, with their chat. Such a
	// prompt is not on the phone yet and may wait for hours, so time alone never drops its note
	// or its ended wait: its code must still be taken from the second it goes out.
	queued map[string]string
	// unsent are the queued prompts the outbox has not sent, by message id: it still holds them, or
	// it gave up on them. Such a prompt never reached the phone, so it has not opened, and no typed
	// message answers it. The mark goes with the last record that names the prompt.
	unsent map[string]bool
	// AnsweredIDs holds the ids of the messages that already answered a prompt, or were told
	// the code instead, with the second each one came. Such a message is never read again, so a
	// redelivery cannot answer a second prompt.
	AnsweredIDs map[string]int64
	// Started is the second this daemon began, in Unix seconds. It has no history from before.
	Started int64
	// Now is the clock. A test swaps it to move time by hand.
	Now func() time.Time
}

// permClosed is a prompt that ended, however it ended: the chat and session it was for, and the
// second it ended, in Unix seconds. Its code stays here so a new prompt cannot draw it again.
type permClosed struct {
	chat string
	n    int
	at   int64
	// code is the answer code the prompt carried, "" when it had none.
	code string
	// msgID is the prompt's message, so a queued prompt finds its ended wait when it goes out.
	msgID string
}

// permNote is a prompt the daemon sent with a code on it: the chat, the session at the front of
// the code, the code, the message id and the second it went out, in Unix seconds.
type permNote struct {
	chat  string
	n     int
	code  string
	msgID string
	at    int64
}

// PermMeta is the chat a prompt was sent to, when it opened, in Unix seconds, the unit of a
// WhatsApp message time, and the answer code printed on it. An older hook sends no code, and a
// code that is wrong or repeated is dropped, so such a prompt has none.
type PermMeta struct {
	Chat   string
	Opened int64
	Code   string
	// Shared is a code this prompt showed that another prompt of the chat showed too, one that is
	// open or went out with no wait yet. It answers no prompt: the user cannot tell which one a
	// typed code would reach.
	Shared string
	// Dropped is a code this prompt showed but did not get, since a recent prompt of the chat
	// showed it first. It answers nothing, but the phone shows it here, so it stays taken while
	// this prompt is open and after it ends.
	Dropped string
	// NoCode says the wait came with no code of its session. A prompt in a session group has
	// none and takes a swipe-reply. One in an Announcement came from an older hook, so walkie
	// cannot tell when the phone showed it, and no typed message answers it. An empty Code is
	// not the same: a prompt that showed a code and lost it, Shared or Dropped, keeps allow <n>.
	NoCode bool
}

func NewPermWaits() *PermWaits {
	return &PermWaits{Open: map[PermKey]chan string{}, Meta: map[PermKey]PermMeta{}, shown: map[PermKey]int64{}, queued: map[string]string{}, unsent: map[string]bool{}, AnsweredIDs: map[string]int64{}, Started: time.Now().Unix(), Now: time.Now}
}

// notYet is when a prompt that never reached the phone opened: no message is sent after it.
const notYet = math.MaxInt64

// opened is the second an open prompt opened: when it went out, if it was noted, or else when its
// wait opened. A queued prompt went out only when the outbox sent it; until then it has not opened.
// A typed answer must come after it. The caller holds the lock.
func (p *PermWaits) opened(key PermKey) int64 {
	if p.unsent[key.ID] {
		return notYet
	}
	if at, ok := p.shown[key]; ok {
		return at
	}
	return p.Meta[key].Opened
}

// PermWindow is how far back a typed answer looks for another prompt of its session: the
// longest a prompt can wait.
const PermWindow = int64(MaxPermWait / time.Second)

// remove closes a wait's books and remembers where and when it ended. The caller holds the lock.
func (p *PermWaits) remove(key PermKey) {
	if m, ok := p.Meta[key]; ok && m.Chat != "" {
		// A shared or dropped code stays taken like any other, so a new prompt cannot get it alone.
		code := m.Code
		if code == "" {
			code = m.Shared
		}
		if code == "" {
			code = m.Dropped
		}
		p.closed(permClosed{chat: m.Chat, n: key.N, at: p.Now().Unix(), code: code, msgID: key.ID})
	}
	delete(p.Open, key)
	delete(p.Meta, key)
	delete(p.shown, key)
	p.prune()
}

// closed writes down a prompt that ended. The records of a prompt the outbox holds never run out,
// so it keeps one per chat, session and code, the newest: a wait that opens and ends on it again
// and again must not pile them up. The caller holds the lock.
func (p *PermWaits) closed(c permClosed) {
	if _, queued := p.queued[c.msgID]; queued {
		for i, old := range p.Closed {
			if old.chat == c.chat && old.n == c.n && old.code == c.code && old.msgID == c.msgID {
				p.Closed[i].at = c.at
				return
			}
		}
	}
	p.Closed = append(p.Closed, c)
}

// prune forgets prompts that ended too long ago to matter. An allow <n> can only name a prompt
// that opened less than PermWindow ago, and its message was sent after that, so the message
// looks back from there for PermWindow more. Notes of prompts that never got a wait, and
// answering message ids, go after the same time. A prompt the outbox still holds keeps its note
// and its ended wait. The caller holds the lock.
func (p *PermWaits) prune() {
	cutoff := p.Now().Unix() - 2*PermWindow
	kept := p.Closed[:0]
	for _, c := range p.Closed {
		if p.fresh(c.msgID, c.at, cutoff) {
			kept = append(kept, c)
		}
	}
	p.Closed = kept
	notes := p.notes[:0]
	for _, nt := range p.notes {
		if p.fresh(nt.msgID, nt.at, cutoff) {
			notes = append(notes, nt)
		}
	}
	p.notes = notes
	for id, at := range p.AnsweredIDs {
		if at < cutoff {
			delete(p.AnsweredIDs, id)
		}
	}
	for id := range p.unsent {
		if !p.named(id) {
			delete(p.unsent, id)
		}
	}
}

// named says whether a record still names the prompt sent as message id: the outbox holds it, or
// its note, its wait or its ended wait is kept. The caller holds the lock.
func (p *PermWaits) named(id string) bool {
	if _, ok := p.queued[id]; ok {
		return true
	}
	for _, nt := range p.notes {
		if nt.msgID == id {
			return true
		}
	}
	for key := range p.Meta {
		if key.ID == id {
			return true
		}
	}
	for _, c := range p.Closed {
		if c.msgID == id {
			return true
		}
	}
	return false
}

// fresh says whether a record of the prompt sent as message msgID, made at second at, still
// counts at cutoff. A prompt the outbox still holds always counts: it is not on the phone yet,
// so the time it waits must not free its code. The caller holds the lock.
func (p *PermWaits) fresh(msgID string, at, cutoff int64) bool {
	_, queued := p.queued[msgID]
	return at >= cutoff || queued
}

// NoteAnswered remembers that message id was dealt with as an answer, so it is never read as one
// again. A message with no id cannot be remembered. The caller holds the lock.
func (p *PermWaits) NoteAnswered(id string) {
	if id != "" {
		p.AnsweredIDs[id] = p.Now().Unix()
	}
}

// WasAnswered says whether message id already answered a prompt, which makes it a redelivery.
func (p *PermWaits) WasAnswered(id string) bool {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	_, ok := p.AnsweredIDs[id]
	return id != "" && ok
}

// otherRecent says whether another prompt of session n in chat was open, ended, or went out with
// no wait yet, in the PermWindow seconds before at, however it ended: a user who retypes allow <n>
// for a prompt that was answered must not approve the next one. The caller holds the lock, and
// one open prompt, skip, is the one that is being answered.
func (p *PermWaits) otherRecent(chat string, n int, at int64, skip PermKey) bool {
	for key := range p.Open {
		if key != skip && key.N == n && p.Meta[key].Chat == chat {
			return true
		}
	}
	for _, c := range p.Closed {
		if c.chat == chat && c.n == n && c.at >= at-PermWindow {
			return true
		}
	}
	// A prompt that went out with no wait yet is on the phone too, and allow <n> may be for it.
	for _, nt := range p.notes {
		if nt.chat == chat && nt.n == n && nt.at >= at-PermWindow {
			return true
		}
	}
	return false
}

func (p *PermWaits) IsOpen(n int, id string) bool {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	_, ok := p.Open[PermKey{n, id}]
	return ok
}

// AnswerQuoted hands allow or deny to the one open prompt that message id asked, when
// speaks says the reply's chat may speak for the session that asked. It says whether a prompt
// took the answer; when none did, the reply is an ordinary order. Two prompts that share an id
// take nothing, so an answer never lands on a guess.
func (p *PermWaits) AnswerQuoted(msgID, id, word string, speaks func(n int) bool) bool {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	var found *PermKey
	for key := range p.Open {
		if key.ID != id || !speaks(key.N) {
			continue
		}
		if found != nil {
			return false
		}
		k := key
		found = &k
	}
	if found == nil {
		return false
	}
	ch := p.Open[*found]
	p.remove(*found)
	p.NoteAnswered(msgID)
	ch <- word
	return true
}

// CodeOutcome is what a typed code did to the open prompts of its chat.
type CodeOutcome int

const (
	// CodeNoMatch means no open prompt the chat may speak for shows the code.
	CodeNoMatch CodeOutcome = iota
	// CodeAnswered means the prompt that shows the code took the answer.
	CodeAnswered
	// CodeLate means the prompt that shows the code opened in or after the second the message
	// was sent, so the message answered nothing.
	CodeLate
)

// AnswerCode hands allow or deny to the one open prompt that carries code in chat, when speaks says
// that chat may speak for the session that asked. The prompt must have opened before the second the
// message was sent (at, its WhatsApp time). A noted prompt opened when it went out, not when its
// wait opened. A code that ended with an old prompt can be drawn again later, so a late message
// typed off the old prompt must not answer the new one. The same second does not answer, and a
// message dated later than now is read as sent now. DrawCode never lets two open prompts in one
// chat carry one code. This check stays as a guard: if it ever happens, they take nothing. It says
// what the code did, and the session of the prompt that shows it, which is the number at the front
// of the code.
func (p *PermWaits) AnswerCode(chat, code, word, msgID string, at int64, speaks func(n int) bool) (CodeOutcome, int) {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	var found *PermKey
	for key, m := range p.Meta {
		if m.Code == "" || m.Code != code || m.Chat != chat || !speaks(key.N) {
			continue
		}
		if found != nil {
			return CodeNoMatch, 0
		}
		k := key
		found = &k
	}
	if found == nil {
		return CodeNoMatch, 0
	}
	if now := p.Now().Unix(); at > now {
		at = now
	}
	if p.opened(*found) >= at {
		return CodeLate, found.N
	}
	ch := p.Open[*found]
	p.remove(*found)
	p.NoteAnswered(msgID)
	ch <- word
	return CodeAnswered, found.N
}

// HasOpenCode says whether session n has an open prompt sent to chat that shows a code on its
// last line, its own or a shared one. A prompt from an older hook has none. A prompt the outbox has
// not sent is not on the phone, so it shows nothing yet.
func (p *PermWaits) HasOpenCode(chat string, n int) bool {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	for key, m := range p.Meta {
		if key.N == n && m.Chat == chat && (m.Code != "" || m.Shared != "") && !p.unsent[key.ID] {
			return true
		}
	}
	return false
}

// HasNoCode says whether session n has an open prompt sent to chat whose wait came with no code of
// its session. No typed message answers it, so only the terminal can.
func (p *PermWaits) HasNoCode(chat string, n int) bool {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	for key, m := range p.Meta {
		if key.N == n && m.Chat == chat && m.NoCode {
			return true
		}
	}
	return false
}

// CodeTaken says whether code is on an open prompt in chat, or was on one that ended in the
// last 2 windows or that the outbox still holds. DrawCode deals with the code of an open or noted
// prompt first, so from there only an open prompt that did not get the code, and the ended ones,
// count. The caller holds the lock.
func (p *PermWaits) CodeTaken(chat, code string) bool {
	for _, m := range p.Meta {
		if m.Chat == chat && (m.Code == code || m.Shared == code || m.Dropped == code) {
			return true
		}
	}
	cutoff := p.Now().Unix() - 2*PermWindow
	for _, c := range p.Closed {
		if c.chat == chat && c.code == code && p.fresh(c.msgID, c.at, cutoff) {
			return true
		}
	}
	return false
}

// DrawCode says what a new prompt in chat does with the code its hook printed: keep it as its
// own, share it, or drop it. msgID is the prompt's message, so its own note is not another
// prompt. A code an open prompt there shows too is shared: both prompts lose it, so a code typed
// off one never answers the other. So is a code a prompt with no wait yet showed: that prompt is
// on the phone and may still get its wait. A code only an ended prompt had, or an open prompt that
// did not get it either, is dropped: the new prompt holds none, but its phone shows the code, so it
// keeps it as dropped and the code stays taken. The caller holds the lock, and the new prompt has
// no Meta yet.
func (p *PermWaits) DrawCode(chat, code, msgID string) (own, shared, dropped string) {
	if code == "" {
		return "", "", ""
	}
	// A note older than 2 windows no longer keeps its code taken, as for an ended prompt.
	p.prune()
	p.claimNote(chat, code, msgID)
	if p.shareOpen(chat, code) || p.noted(chat, code) {
		return "", code, ""
	}
	if p.CodeTaken(chat, code) {
		return "", "", code
	}
	return code, "", ""
}

// shareOpen takes code from every open prompt in chat that shows it and leaves it shared there:
// the user cannot tell which prompt a typed code would reach. It says whether one showed it. The
// caller holds the lock.
func (p *PermWaits) shareOpen(chat, code string) bool {
	shared := false
	for key, m := range p.Meta {
		if m.Chat == chat && (m.Code == code || m.Shared == code) {
			p.Meta[key] = PermMeta{Chat: m.Chat, Opened: m.Opened, Shared: code}
			shared = true
		}
	}
	return shared
}

// claimNote takes the note of the prompt that draws off the notes: the prompt sent as message
// msgID to chat with code. It is not another prompt, so it must not block itself. The prompt
// opened when it went out, so the second of its note stays with it. A note with another code
// stays, since the phone shows that code. The caller holds the lock.
func (p *PermWaits) claimNote(chat, code, msgID string) {
	if msgID == "" {
		return
	}
	kept := p.notes[:0]
	for _, nt := range p.notes {
		if nt.chat == chat && nt.code == code && nt.msgID == msgID {
			p.shown[PermKey{N: nt.n, ID: msgID}] = nt.at
			continue
		}
		kept = append(kept, nt)
	}
	p.notes = kept
}

// noted says whether a prompt in chat went out with code and has no wait yet. The caller holds
// the lock.
func (p *PermWaits) noted(chat, code string) bool {
	for _, nt := range p.notes {
		if nt.chat == chat && nt.code == code {
			return true
		}
	}
	return false
}

// NoteCode remembers that session n's prompt went out to chat as message msgID with code on it,
// at second at. The daemon calls it when the send gets a message id, before any wait can open.
// An open prompt there that shows the code loses it, as when two open prompts show one code.
func (p *PermWaits) NoteCode(chat, code string, n int, msgID string, at int64) {
	p.note(chat, code, n, msgID, at, false)
}

// NoteQueued is NoteCode for a prompt that waits in the outbox. Its note, and its wait once that
// ends, stay however old they get, until the outbox lets it go (Unqueue). It has not opened until
// the outbox sends it, and MoveNote moves its second there.
func (p *PermWaits) NoteQueued(chat, code string, n int, msgID string, at int64) {
	p.note(chat, code, n, msgID, at, true)
}

// note is NoteCode, and with queued it is NoteQueued.
func (p *PermWaits) note(chat, code string, n int, msgID string, at int64, queued bool) {
	// A prompt with no code has nothing to keep taken. An empty code would also match every open
	// prompt that shares nothing, and wipe the code it holds.
	if code == "" {
		return
	}
	p.Mu.Lock()
	defer p.Mu.Unlock()
	// Prompts that never get a wait never end, so old notes go here too, or they would pile up.
	p.prune()
	p.shareOpen(chat, code)
	p.notes = append(p.notes, permNote{chat: chat, n: n, code: code, msgID: msgID, at: at})
	if queued {
		p.queued[msgID] = chat
		p.unsent[msgID] = true
	}
}

// QueuedIn lists the message ids of the prompts the outbox holds, by chat, so the outbox can say
// which of them it let go.
func (p *PermWaits) QueuedIn() map[string][]string {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	in := map[string][]string{}
	for id, chat := range p.queued {
		in[chat] = append(in[chat], id)
	}
	return in
}

// Unqueue says the outbox no longer holds the prompts sent as these message ids: it sent them,
// kept them in failed/, or set them aside. From now on their records run out by their own second,
// like any other, so a prompt that never went out does not keep its code for ever. One it set aside
// never went out, so it still has not opened.
func (p *PermWaits) Unqueue(ids []string) {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	for _, id := range ids {
		delete(p.queued, id)
	}
	p.prune()
}

// MoveNote says the outbox sent the prompt sent as message msgID to chat, in a send that began at
// second at, and sets that second on its note, its open wait and its ended wait. A queued prompt
// reaches the phone only then, so it opened then, whether its wait opened already or not, and its
// code stays taken for 2 windows from then on, also when its wait ended while it waited. The
// outbox calls it only once the send left a message id.
func (p *PermWaits) MoveNote(chat, msgID string, at int64) {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	delete(p.unsent, msgID)
	for i, nt := range p.notes {
		if nt.chat == chat && nt.msgID == msgID {
			p.notes[i].at = at
		}
	}
	for key, m := range p.Meta {
		if key.ID == msgID && m.Chat == chat {
			p.shown[key] = at
		}
	}
	for i, c := range p.Closed {
		if c.chat == chat && c.msgID == msgID {
			p.Closed[i].at = at
		}
	}
}

// SharedCode finds the session whose open prompts in chat share code, when speaks says chat may
// speak for it. Such a code answers no prompt.
func (p *PermWaits) SharedCode(chat, code string, speaks func(n int) bool) (int, bool) {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	for key, m := range p.Meta {
		if m.Shared != "" && m.Shared == code && m.Chat == chat && speaks(key.N) {
			return key.N, true
		}
	}
	return 0, false
}

// NoWaitCode finds the session of a code the phone shows in chat while no wait holds it: a prompt
// went out with it and has no wait, an open prompt showed it but did not get it, or a prompt that
// ended in the last 2 windows had it. A typed code for it answers nothing, but the user saw it on
// a prompt, so it is no order either. The session is the number at the front of the code. A code
// a wait holds is AnswerCode's, which the caller asks first.
func (p *PermWaits) NoWaitCode(chat, code string) (int, bool) {
	// An empty code would match every prompt that ended with none.
	if code == "" {
		return 0, false
	}
	p.Mu.Lock()
	defer p.Mu.Unlock()
	cutoff := p.Now().Unix() - 2*PermWindow
	for _, nt := range p.notes {
		if nt.chat == chat && nt.code == code && nt.at >= cutoff {
			return nt.n, true
		}
	}
	for key, m := range p.Meta {
		if m.Chat == chat && m.Dropped == code {
			return key.N, true
		}
	}
	for _, c := range p.Closed {
		if c.chat == chat && c.code == code && c.at >= cutoff {
			return c.n, true
		}
	}
	return 0, false
}

// AnswerTyped hands allow or deny to session n's prompt that was sent to chat, but only when it is
// the one prompt of that session there in the 10 minutes before the message: open now, opened
// before the message was sent (at, the message's WhatsApp time), and no other prompt of that
// session in that chat open, ended in any way, or sent with no wait yet, in those 10 minutes. A
// prompt opened when it went out, if it was noted. A message that comes late, or from a phone that
// was offline, may have been meant for a prompt that is gone, so it answers nothing. So does any
// message in the first 10 minutes after this daemon started, since it has no history of the time
// before. A message dated later than now is read as sent now. A prompt whose wait came with no code
// of its session (NoCode) never takes it: walkie has no note of when the phone showed it. It says
// whether a prompt took the answer. When none did, the caller sends one reply line or lets the
// message go on as an ordinary order.
func (p *PermWaits) AnswerTyped(chat string, n int, word string, at int64, msgID string) bool {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	if chat == "" {
		return false
	}
	var only *PermKey
	for key := range p.Open {
		if key.N != n || p.Meta[key].Chat != chat {
			continue
		}
		if only != nil {
			return false
		}
		k := key
		only = &k
	}
	if now := p.Now().Unix(); at > now {
		at = now
	}
	if only == nil || p.Meta[*only].NoCode || p.opened(*only) >= at || at-PermWindow < p.Started || p.otherRecent(chat, n, at, *only) {
		return false
	}
	ch := p.Open[*only]
	p.remove(*only)
	p.NoteAnswered(msgID)
	ch <- word
	return true
}

// Drop removes an open wait. It says false when an answer already took it.
func (p *PermWaits) Drop(key PermKey) bool {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	_, ok := p.Open[key]
	p.remove(key)
	return ok
}

// WaitsIn says whether a permission prompt of any session waits for an answer in chat.
// A prompt whose chat is not known counts too, since it may be there.
func (p *PermWaits) WaitsIn(chat string) bool {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	for key := range p.Open {
		if m, ok := p.Meta[key]; !ok || m.Chat == "" || m.Chat == chat {
			return true
		}
	}
	return false
}
