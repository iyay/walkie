package harnessrt

import "walkie/internal/clienv"

// NoticeRetryFile holds the next time a failed notice may be tried. It also names the notice
// that wrote it, so a wait for one notice is never mistaken for the other.
const NoticeRetryFile = "harness-notice-retry"

// ErrorWanted says whether this order has had no error message yet. last-item is the order
// clock: it moves when an order or reaction reaches the session.
func ErrorWanted(c *clienv.Env, n int) bool {
	sent, haveSent := clienv.ReadStamp(c, n, "harness-error-sent")
	if !haveSent {
		return true
	}
	last, haveLast := clienv.ReadStamp(c, n, "last-item")
	return haveLast && last.After(sent)
}
