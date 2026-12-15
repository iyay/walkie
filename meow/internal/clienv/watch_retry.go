package clienv

import "time"

// RetryNow is the clock the retry loop and the idle clock read, so a test can move time
// without sleeping.
var RetryNow = time.Now
