package app

import (
	"fmt"
	"os"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/delivery"
	"walkie/internal/queue"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"
)

func holdCommand(m wire.InMsg) string {
	if m.Forwarded || m.Image != nil || m.Voice != nil || m.Attachment != nil {
		return ""
	}
	return strings.TrimSpace(m.Text)
}

func (s *server) holdNotice(chat, text string) {
	if text == "" {
		return
	}
	if r := s.handle(wire.Request{Cmd: "send", To: chat, Text: text}); !r.OK {
		fmt.Fprintln(os.Stderr, "walkie: hold notice:", r.Error)
	}
}

// holdMessage runs before permission and session controls can consume a held message.
func (s *server) holdMessage(m wire.InMsg, st delivery.SessionState) bool {
	s.mu.Lock()
	if st.Owner[m.ID] != 0 {
		s.mu.Unlock()
		return true
	}
	n := st.Group[m.Chat]
	probe := m
	if strings.TrimSpace(probe.Text) == "" && (m.Image != nil || m.Voice != nil || m.Attachment != nil) {
		probe.Text = "media"
	}
	h, err := s.q.ReadHold(s.dir, m.Chat)
	// A sticker, location, contact or poll has no text and no media walkie keeps. Its binding
	// is fine, so it hears that the kind is not supported, not the binding notice.
	if n != 0 && err == nil && h.Active && h.Session == n && strings.TrimSpace(probe.Text) == "" {
		s.mu.Unlock()
		s.holdNotice(m.Chat, "This kind of message is not supported; the hold is unchanged.")
		return true
	}
	if n == 0 || len(delivery.Route(st, probe)) == 0 {
		s.mu.Unlock()
		if h.Active || err != nil {
			s.holdNotice(m.Chat, "Hold unchanged: restore the held session's group and workspace binding before sending or canceling.")
			return true
		}
		return false
	}
	if err == nil && h.Active && h.Session != n {
		err = fmt.Errorf("session binding changed; restore the held session before sending or canceling")
	}
	if err == nil && h.Seen[m.ID] {
		s.mu.Unlock()
		return true
	}
	// A steer is meant to reach the agent now, so an open hold does not keep it. The held
	// messages stay held.
	if _, steer := queue.SteerOrder(m); steer && err == nil {
		s.mu.Unlock()
		return false
	}
	if h.Seen == nil {
		h.Seen = map[string]bool{}
	}
	cmd := holdCommand(m)
	word := whatsapp.Word(m)
	handled := h.Active || whatsapp.HoldWords[word] || err != nil
	if !handled {
		s.mu.Unlock()
		return false
	}
	var notice string
	if err == nil {
		switch {
		case word == "hold":
			h.MarkSeen(m.ID)
			h.Active = true
			h.Session = n
			err = delivery.SaveHold(s.dir, m.Chat, h)
			notice = "Holding messages. React 👍 on the last message to send, ❌ to cancel; send and cancel also work. hold, send and cancel need no slash."
		case word == "send" || word == "cancel":
			h.MarkSeen(m.ID)
			if !h.Active {
				h.Session = n
				err = delivery.SaveHold(s.dir, m.Chat, h)
				notice = "No messages are held."
			} else {
				notice, err = s.q.FinishHold(s.dir, m.Chat, &h, len(h.Pending), word == "send")
			}
		case whatsapp.WordText(cmd) == wakeWord || whatsapp.WordText(cmd) == strings.TrimPrefix(queue.NewWord, "/") || word == "exit" || word == "close" || word == "stop":
			h.MarkSeen(m.ID)
			err = delivery.SaveHold(s.dir, m.Chat, h)
			notice = "Send or cancel the held messages before changing the session."
		default:
			s.mu.Unlock()
			queue.SaveIncomingMedia(s.dir, &m)
			s.mu.Lock()
			st = delivery.ReadSessions(s.dir, time.Now())
			m.Text = delivery.NamedMentions(st, m.Text)
			items := delivery.Route(st, m)
			if len(items) > 0 && items[0].N == h.Session {
				h.MarkSeen(m.ID)
				h.Pending = append(h.Pending, items[0])
				err = delivery.SaveHold(s.dir, m.Chat, h)
			} else {
				err = fmt.Errorf("session binding changed; resend this message after restoring the session")
			}
		}
	}
	s.mu.Unlock()
	if err != nil {
		notice = "Hold failed; pending messages were kept. Try again: " + brief.Line(err.Error())
	}
	s.holdNotice(m.Chat, notice)
	return true
}
