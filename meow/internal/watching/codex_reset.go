package watching

import (
	"context"
	"errors"
	"time"

	"walkie/internal/clienv"
)

func ReadyCodexWatcher(c *clienv.Env, ctx context.Context, n int) error {
	if code := WatchDetach(c, ctx, n); code != 0 {
		return errors.New("cannot start the new watcher; run walkie resume in the owning Codex pane")
	}
	for {
		if clienv.Watched(c, n) && !clienv.WatchLockFrees(c, n) {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("new watcher did not become ready; reset remains suspended")
		case <-time.After(clienv.NewSessionPoll):
		}
	}
}
