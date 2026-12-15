package wsops

import "walkie/internal/terminals"

// CallerBackend is the terminal this start runs in. The pane it runs in names it first, since
// only the pane knows about tmux; else it is the backend a new workspace would get.
func CallerBackend() string {
	if b := terminals.PaneFromEnv().Backend; b != "" {
		return b
	}
	return DefaultWorkspaceBackend()
}
