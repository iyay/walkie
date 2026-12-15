package daemonapi

import (
	"errors"
	"time"
)

// RequestTimeout is shorter than the client's 60 s wait and starts when a request arrives,
// so a request that waited behind another one never sends after its client gave up.
const RequestTimeout = 45 * time.Second

// MediaTimeout is how long one photo or voice download may take. The download runs on its
// chat's worker, so a download that never ends would stop every later message of that chat.
// A var, so a test can make it short.
var MediaTimeout = 60 * time.Second

// UploadTimeout is how long the read, decode and upload of one file may take. A var, so a test
// can make it short.
var UploadTimeout = 3 * time.Minute

// ErrNoDaemon says the daemon on this state folder does not answer.
var ErrNoDaemon = errors.New("walkie daemon is not running")

// NoAnswer is the reason when the daemon took a request and never answered. A send may have
// gone out, so it must not be sent again.
const NoAnswer = "no answer from the walkie daemon; the message may have gone out, do not send it again"

// WaitOpenText ends the daemon's answer to a second wait on one session. The watcher reads
// that answer as a passing problem and tries again, so both sides must use this one text.
const WaitOpenText = "already has a wait open"
