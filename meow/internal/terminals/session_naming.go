package terminals

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"walkie/internal/statedir"
)

// RenameTerminal names the pane and, when no other session shares it, the tab.
func RenameTerminal(dir string, n int, d, name string) {
	pane, ok := SessionPane(d)
	if !ok || pane.Backend == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := RenameTab(ctx, RealTermRun, pane, name, otherPanes(dir, n)); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: cannot name the %s tab of session #%d %q: %v\n", pane.Backend, n, name, err)
	}
}

// otherPanes are the panes every other session records, so a tab one of them shares keeps its name.
func otherPanes(dir string, n int) []PaneRecord {
	entries, _ := os.ReadDir(filepath.Join(dir, "sessions"))
	var panes []PaneRecord
	for _, e := range entries {
		if m, ok := statedir.ParseSession(e.Name()); ok && m != n {
			if pane, ok := SessionPane(filepath.Join(dir, "sessions", e.Name())); ok && pane.Pane != "" {
				panes = append(panes, pane)
			}
		}
	}
	return panes
}
