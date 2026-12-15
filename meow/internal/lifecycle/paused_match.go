package lifecycle

import (
	"context"
	"slices"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// TitleMatch is the place in list of the candidate whose group name the caller's tab shows, or
// -1 when the tab shows none of them or cannot be read.
func TitleMatch(c *clienv.Env, pane terminals.PaneRecord, list []harnessrt.ReuseOffer) int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	titles := terminals.TabTitles(ctx, terminals.RealTermRun, pane)
	for i, o := range list {
		if slices.Contains(titles, clienv.GroupNameFor(c, o.N, "")) {
			return i
		}
	}
	return -1
}

// SameStartDir says whether session d started in folder here. A session with no folder saved,
// or one that is gone, is never the same, so it is not taken from a folder it may not belong to.
func SameStartDir(d, here string) bool {
	saved := strings.TrimSpace(statedir.SessionFile(d, "start-dir"))
	if here == "" || saved == "" {
		return false
	}
	dir, err := workspaces.CanonicalDir(saved)
	return err == nil && dir == here
}
