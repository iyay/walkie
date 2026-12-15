package clienv

import "time"

// NewSessionWait is how long walkie waits for the new conversation; NewSessionPoll is how often
// it looks. A test makes both short.
var (
	NewSessionWait = 60 * time.Second
	NewSessionPoll = time.Second
)
