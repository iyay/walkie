package terminals

// PaneRecord says where a session's agent runs, so walkie can later type into that terminal.
// It is written next to harness-pid, every time harness-pid is, so it always names the
// terminal of the session's current owner.
type PaneRecord struct {
	// Backend is tmux, herdr or rex. Empty when the agent runs in a terminal walkie cannot
	// type into.
	Backend string `json:"backend,omitempty"`
	// Pane is the tmux pane id, the herdr pane id or the Rex block id.
	Pane string `json:"pane,omitempty"`
	// Socket is the pane's server: the tmux socket path from $TMUX, or, with Session and
	// Program, where the daemon reaches a Rex block since it has no REX_* values.
	Session string `json:"session,omitempty"`
	Socket  string `json:"socket,omitempty"`
	Program string `json:"program,omitempty"`
	// ServerPID is the pid of the tmux server, the second field of $TMUX. A tmux server that
	// restarts keeps its socket path and hands out the same pane ids again, so only this pid
	// tells a pane of the old server from one of the new.
	ServerPID string `json:"server_pid,omitempty"`
	// TermProgram is the terminal app, so a fallback knows which app to open a tab in.
	TermProgram string `json:"term_program,omitempty"`
	// Window is the Terminal.app window id that holds the tab whose tty is Pane, or the Ghostty
	// window that holds the terminal whose id is Pane, so a rename aims at that one tab and never
	// at the front window.
	Window string `json:"window,omitempty"`
}
