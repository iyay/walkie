package app

import (
	"strings"

	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/lifecycle"
	"walkie/internal/wire"
)

// contextWord says whether a message is /context. It needs its slash: a plain "context" may be
// meant for the agent. A swipe-reply, a forward, a reaction or media is always an order.
func contextWord(m wire.InMsg) bool {
	return typedAlone(m) && strings.EqualFold(strings.TrimSpace(m.Text), "/context")
}

// typedAlone says whether a message is only text the user typed: no swipe-reply, forward,
// reaction or media.
func typedAlone(m wire.InMsg) bool {
	return !m.Forwarded && m.Quoted == "" && m.Kind != "reaction" && m.Target == "" && m.Image == nil && m.Voice == nil && m.Attachment == nil
}

// catchContextWords answers /context, /btw and a bare "?", and runs /compact and the command of a !
// message. It runs before the hold, like help, so it works while a hold is open and while the
// session is paused.
func (s *server) catchContextWords(m wire.InMsg, st delivery.SessionState) bool {
	instructions, compact := compactWord(m)
	question, side := sideQuestionWord(m)
	status := statusWord(m)
	command, shell := shellWord(m)
	if !compact && !side && !status && !shell && !contextWord(m) {
		return false
	}
	s.mu.Lock()
	echo, announcement, n := lifecycle.WordPlace(st, m)
	// In the Announcement the words act on its bound dispatcher. WordPlace gives no session
	// there, since other words must not take the Announcement for a session group.
	if announcement {
		n = st.Announcement[m.Chat]
	}
	s.mu.Unlock()
	if echo || n == 0 {
		return false
	}
	if compact {
		s.background(func() { s.runCompact(n, m.Chat, instructions) })
		return true
	}
	if side {
		s.catchSideQuestion(n, m, question)
		return true
	}
	if status {
		return s.catchStatusQuestion(n, m)
	}
	if shell {
		s.catchShell(n, m, command)
		return true
	}
	s.background(func() { s.groupNote(m.Chat, harnesskit.ContextReply(s.dir, n)) })
	return true
}
