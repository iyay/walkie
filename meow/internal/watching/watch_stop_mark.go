package watching

import (
	"context"
	"os"
	"strconv"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
)

// MoveLine is the line a watcher prints when walkie stopped it to move its session. It is
// there only when the context ended and the mark names this very process. Any other mark was
// meant for another watcher.
func MoveLine(c *clienv.Env, ctx context.Context, n int) (string, bool) {
	if ctx.Err() == nil {
		return "", false
	}
	pidText, line, _ := strings.Cut(statedir.SessionFile(c.SessionDir(n), clienv.MoveMarkName), "\n")
	pid, err := strconv.Atoi(strings.TrimSpace(pidText))
	line = strings.TrimSpace(line)
	if err != nil || pid != os.Getpid() || line == "" {
		return "", false
	}
	return line, true
}
