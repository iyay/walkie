package app

import (
	"fmt"
	"os"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/wire"
)

// movedGroupAnswer takes a real message in a group a session left by attach. No session owns
// that group now, so help, hold and exit must not act there. The first message hears once
// where the session went; later ones are dropped quietly.
func (s *server) movedGroupAnswer(m wire.InMsg, st delivery.SessionState) bool {
	if st.Group[m.Chat] != 0 {
		return false
	}
	s.mu.Lock()
	rec, err := chatgroups.LoadMovedGroup(s.dir, m.Chat)
	if err != nil {
		s.mu.Unlock()
		return false
	}
	answer := !rec.Replied
	if answer {
		rec.Replied = true
		if err := saveMovedGroup(s.dir, m.Chat, rec); err != nil {
			fmt.Fprintf(os.Stderr, "walkie: cannot mark the moved group %s answered: %v\n", m.Chat, err)
		}
	}
	s.mu.Unlock()
	if answer {
		name := clienv.GroupNameFor(&(&cli{Env: clienv.Env{Dir: s.dir}}).Env, rec.Session, "")
		s.background(func() {
			s.groupNote(m.Chat, fmt.Sprintf("Session #%d moved to the group %q. Reply there.", rec.Session, name))
		})
	}
	return true
}
