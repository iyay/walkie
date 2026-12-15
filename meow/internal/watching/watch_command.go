package watching

import (
	"context"
	"fmt"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/queue"
	"walkie/internal/statedir"
)

// Watch hands the next queued replies of one session to its harness. It closes the queue's
// hold only when every reply in the batch is durably confirmed, so a crash, a lost answer or
// a restart never drops a reply that the harness has not taken.
func Watch(c *clienv.Env, ctx context.Context, args []string) int {
	f, code := WatchArgs(c, args)
	if code != 0 {
		return code
	}
	// The replies go to the session's own conversation, so a Claude Code process in another one
	// takes none. A watcher that walkie started itself was asked about when it started.
	if !f.Child && !f.Resumed {
		// A conversation Claude Code moved here takes its session first, so it is the owner below.
		queue.FollowConversation(c, f.N, harnessrt.DetectIdentity())
		d := c.SessionDir(f.N)
		harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
		if harnessrt.RunsAnotherConversation(c, f.N, harness, strings.TrimSpace(statedir.SessionFile(d, "harness-id"))) {
			fmt.Fprintln(c.Err, harnessrt.AnotherConversationLine(f.N))
			return 1
		}
	}
	// A paused session has no watcher to start: resume clears the pause for it. A session that
	// lost its group has nothing to resume, so close is its way out. A one-pass read and a
	// watcher child already running still go through, so a stop ends that child itself.
	if !f.Once && !f.Child && clienv.Paused(c, f.N) {
		if strings.TrimSpace(statedir.SessionFile(c.SessionDir(f.N), "group")) == "" {
			fmt.Fprintf(c.Err, "session #%d has no group; run walkie close %d to free its number\n", f.N, f.N)
			return 1
		}
		// A stream that ended on its rearm line leaves its pause behind. The next stream goes back
		// to waiting in it, so it is let through.
		if !f.Stream {
			fmt.Fprintf(c.Err, "session #%d is paused; run walkie resume %d to wake its watcher\n", f.N, f.N)
			return 1
		}
	}
	// An older Codex session may have no home on record; its own thread's shell can add it.
	harnessrt.BackfillCodexHome(c, f.N)
	// Only a direct watch from the same harness process takes the last batch as read. A
	// resume or the detached watcher cannot know the agent saw it, so the list goes.
	if f.Detach || f.Child || f.Resumed || f.NoBatch {
		DropLastBatch(c.SessionDir(f.N))
	} else {
		AcceptLastBatch(c, f.N)
	}
	switch {
	case f.Detach:
		return WatchDetach(c, ctx, f.N)
	case f.Child:
		return DetachLoop(c, ctx, f.N, DefaultDetachSeams(c, f.N))
	case f.Stream:
		return WatchStream(c, ctx, f)
	}
	return WatchEnd(c, ctx, f, WatchRun(c, ctx, f.N, f.Once))
}
