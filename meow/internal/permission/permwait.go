package permission

import (
	"time"

	"walkie/internal/delivery"
	"walkie/internal/wire"
)

// AnswersPrompt hands a swipe-reply of exactly allow or deny to the permission prompt it
// quotes, when that prompt still waits. The quoted message id finds the prompt, not the chat,
// since a prompt that could not reach its group waits in the Announcement. The chat must still
// speak for the session that asked: its own group, or the Announcement of its workspace. Such
// a reply is the answer, so it never reaches the agent as an order.
func (p *PermWaits) AnswersPrompt(dir string, m wire.InMsg) bool {
	word := PermAnswer(m.Text)
	if word == "" || m.Quoted == "" || m.Image != nil || m.Voice != nil || m.Attachment != nil {
		return false
	}
	st := delivery.ReadSessions(dir, time.Now())
	return p.AnswerQuoted(m.ID, m.Quoted, word, func(n int) bool { return ChatSpeaksFor(st, m.Chat, n) })
}

// ChatSpeaksFor says whether a reply in this chat may answer a prompt of session n: the
// session's own group, or the Announcement bound to the same workspace as the session.
func ChatSpeaksFor(st delivery.SessionState, chat string, n int) bool {
	if st.Group[chat] == n {
		return true
	}
	dispatcher := st.Announcement[chat]
	return dispatcher != 0 && st.WorkspaceOf[n] != "" && st.WorkspaceOf[dispatcher] == st.WorkspaceOf[n]
}
