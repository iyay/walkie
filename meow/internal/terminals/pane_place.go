package terminals

import "walkie/internal/workspaces"

// SessionPanePlace is where a backend finds the recorded pane. tmux gets no session name: the
// record has none, and the pane id is found among every session of its server.
func SessionPanePlace(pane PaneRecord) workspaces.TerminalPlace {
	place := workspaces.TerminalPlace{Backend: pane.Backend, Socket: pane.Socket}
	switch pane.Backend {
	case "rex":
		place.Container, place.Program = pane.Session, pane.Program
	case "terminal", "ghostty":
		place.Container, place.Socket = pane.Window, ""
	}
	return place
}
