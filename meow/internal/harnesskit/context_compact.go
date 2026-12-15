package harnesskit

import "time"

// CompactPoll is how often a /compact checks the screen and the transcript. Once typed, a
// /compact waits CompactDoneWait for Claude Code to write the compact into its transcript.
var (
	CompactPoll     = 2 * time.Second
	CompactDoneWait = 5 * time.Minute
)

// CompactResult waits for a compact newer than last in session n's transcript and says how big
// the context was before it. The size after is only known once the agent answers again.
func CompactResult(dir string, n int, last time.Time) string {
	deadline := time.Now().Add(CompactDoneWait)
	for {
		if u, err := ReadContextUsage(dir, n); err == nil && u.CompactAt.After(last) {
			return "Compact done; it was " + TokenCount(u.PreTokens)
		}
		if time.Now().After(deadline) {
			return "Typed /compact; no result seen in 5 minutes"
		}
		time.Sleep(CompactPoll)
	}
}
