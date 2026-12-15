package outbound

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/orderbook"
	"walkie/internal/push"
	"walkie/internal/statedir"
)

// quietAlarm is how long a session with an open order may stay silent, with no agent text and
// no user item, before the daemon pushes once. It catches an agent that stopped on its own (a
// crash, a usage limit): then nothing sends, so the phone would never ring.
const quietAlarm = 30 * time.Minute

// QuietAlarmFile is the session file that holds when the quiet alarm last pushed.
const QuietAlarmFile = "quiet-alarm"

// QuietAlarmCheck finds each session whose agent has gone quiet on an open order and returns
// one push for it. A silence starts at the latest of the agent's last text, the user's last
// item and the moment the machine woke. One silence gets one push: the alarm stamp says it
// was already pushed. The pushes are returned, not posted, so the caller posts them with no
// lock held.
func QuietAlarmCheck(dir string, orders *orderbook.OrderBook, now, awake time.Time) []func() {
	if push.NtfyTopic(dir) == "" {
		return nil
	}
	var posts []func()
	for n := 1; n <= statedir.MaxSession; n++ {
		if post := quietAlarmFor(dir, orders, n, now, awake); post != nil {
			posts = append(posts, post)
		}
	}
	return posts
}

// quietAlarmFor is QuietAlarmCheck for one session, nil when it does not push.
func quietAlarmFor(dir string, orders *orderbook.OrderBook, n int, now, awake time.Time) func() {
	d := statedir.SessionDir(dir, n)
	group := strings.TrimSpace(statedir.SessionFile(d, "group"))
	// A paused or idle-stopped session, one with no group, and one whose pushes the user turned
	// off stay quiet.
	paused := statedir.FileExists(filepath.Join(d, "stop")) || statedir.FileExists(filepath.Join(d, "idle"))
	if group == "" || paused || statedir.FileExists(filepath.Join(d, NotifyOffFile)) {
		return nil
	}
	if len(orders.Open(dir, n)) == 0 {
		return nil
	}
	// The silence starts at the agent's last text or the user's last item, whichever is newer.
	var spoke time.Time
	if item, ok := clienv.ReadStampIn(d, "last-item"); ok {
		spoke = item
	}
	if p, err := orderbook.ReadProgress(dir, group); err == nil && p.Last > 0 {
		if text := time.Unix(p.Last, 0); text.After(spoke) {
			spoke = text
		}
	}
	// A silence already pushed stays pushed until someone speaks again, even after a wake.
	if pushed, ok := clienv.ReadStampIn(d, QuietAlarmFile); ok && !pushed.Before(spoke) {
		return nil
	}
	// Time asleep is not quiet time, so a wake only delays the push.
	since := spoke
	if awake.After(since) {
		since = awake
	}
	if now.Sub(since) < quietAlarm {
		return nil
	}
	stamp := strconv.FormatFloat(float64(now.UnixMilli())/1000, 'f', -1, 64)
	// Without the stamp the same push would go every minute, so no stamp means no push.
	if err := statedir.WriteFile(filepath.Join(d, QuietAlarmFile), stamp); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: quiet alarm for session #%d: %v\n", n, err)
		return nil
	}
	// Every push of a session starts its quiet gap again, this one too.
	if err := statedir.WriteFile(filepath.Join(d, LastPushFile), stamp); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: quiet alarm for session #%d: %v\n", n, err)
	}
	// A daemon alert names no sender, so it goes to the daemon's own push server and token.
	title := TitleFor(&clienv.Env{Dir: dir}, n)
	return func() {
		if err := push.Ntfy(dir, title, "no update for 30 minutes", "", false); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: push:", err)
		}
	}
}
