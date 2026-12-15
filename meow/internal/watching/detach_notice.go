package watching

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/wire"
)

// RefusedWaits are the pauses before each retry of a reply the harness refused. When the last
// retry is refused too, the loop gives up and tells the user.
var RefusedWaits = []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute}

// ClaimedWait is how long the loop waits when another process is handing a reply over.
const ClaimedWait = 5 * time.Second

// DetachSeams are the three outside things the detach loop leans on, so a test can script the
// runs, skip the waiting and read the notices.
type DetachSeams struct {
	// Run does one batch of the watch and says how it ended.
	Run func(ctx context.Context, n int) WatchOutcome
	// Wait pauses between two runs.
	Wait func(ctx context.Context, d time.Duration)
	// Notify tells the user, in the session's group and as one push. emergency says the
	// watcher stopped on its own, so the push goes even while the session's pushes are off.
	Notify func(n int, text string, emergency bool)
}

// DetachCmd builds the command that is the background watcher. It is a variable so a test can
// start a harmless stand-in. The command line must stay `<exe> watch <n> --detach-child`:
// clienv.IsWatcherCommand finds the watcher by it.
var DetachCmd = func(exe string, n int) *exec.Cmd {
	return exec.Command(exe, "watch", strconv.Itoa(n), "--detach-child")
}

// RetryWaiting says whether a reply the user just set back to queued is waiting for the
// detached watcher. Its queue item is gone, so no queue answer will ever wake the wait for it.
// A retry sets the refusal count to zero, and every refusal adds one. So a reply the harness
// refused again does not count here: it waits for the next run, and this check cannot make the
// wait end again and again.
func RetryWaiting(c *clienv.Env, n int) bool {
	recs, err := delivery.NewStore(c.Dir).List(n)
	if err != nil {
		return false
	}
	for _, rec := range recs {
		if rec.State == delivery.AdmissionQueued && rec.Parked && rec.Refusals == 0 {
			return true
		}
	}
	return false
}

// StoredItem rebuilds a queue item from its delivery record. A record made before the item
// was kept has only its text, so it is shown as a plain reference.
func StoredItem(n int, rec delivery.Record) delivery.Routed {
	item := delivery.Routed{Kind: "REFERENCE", Time: rec.At.Unix()}
	if rec.Item != nil {
		item = *rec.Item
	}
	item.N, item.ID, item.Text = n, rec.Source, rec.Text
	return item
}

// NoticeParked tells the user about each reply a run set aside. An uncertain or a refused
// reply is an emergency push; a held one only asks for a choice, so its push follows this
// session's setting. The watcher stays on in every case, and the notice says so.
func NoticeParked(c *clienv.Env, n int, harness string, p ParkedNow, seams DetachSeams) {
	// A parked order never reached the agent, so its 💭 turns to ⚠️ and no answer closes it.
	// A failed drop only leaves the 💭; the notice below still tells the user.
	drop := slices.Clone(p.Uncertain)
	for _, r := range p.Refused {
		drop = append(drop, r.ID)
	}
	for _, id := range drop {
		c.Ask(wire.Request{Cmd: "orderdrop", To: strconv.Itoa(n), Text: id})
	}
	if len(p.Uncertain) > 0 {
		fmt.Fprintf(c.Out, "WATCHER PARKED: %s may already be with %s\n", strings.Join(p.Uncertain, ", "), harness)
		seams.Notify(n, UncertainNotice(c, n, harness, p.Uncertain), true)
	}
	if len(p.Refused) > 0 {
		fmt.Fprintf(c.Out, "WATCHER PARKED: %d reply refused too many times\n", len(p.Refused))
		seams.Notify(n, RefusedNotice(c, n, harness, p.Refused), true)
	}
	if len(p.Held) > 0 {
		fmt.Fprintf(c.Out, "WATCHER PARKED: %s held for another session\n", strings.Join(p.Held, ", "))
		seams.Notify(n, HeldNotice(c, n, p.Held), false)
	}
}

// FitLine puts text on a single line and cuts it to max characters, so a notice line fits a
// phone screen.
func FitLine(text string, max int) string {
	line := strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(line) <= max {
		return line
	}
	return string([]rune(line)[:max-3]) + "..."
}

// UncertainNotice names each reply the harness may already hold and how a person settles it.
func UncertainNotice(c *clienv.Env, n int, harness string, ids []string) string {
	lines := []string{fmt.Sprintf("Session %d: the watcher stays on. I set a reply aside.", n)}
	for _, id := range ids {
		lines = append(lines,
			fmt.Sprintf("Reply %s may already be with %s.", id, harness),
			fmt.Sprintf("Check it, then run: walkie replies %d accepted %s", n, id),
			fmt.Sprintf("To send it again: walkie replies %d retry %s", n, id))
	}
	return strings.Join(lines, "\n")
}

// RefusedNotice says the replies could not be handed over and why. It never offers accepted:
// nothing reached the harness.
func RefusedNotice(c *clienv.Env, n int, harness string, refused []WatchRefusal) string {
	lines := []string{fmt.Sprintf("Session %d could not hand a reply to %s. The watcher stays on.", n, harness)}
	for _, r := range refused {
		lines = append(lines,
			"Reply "+FitLine(r.ID, 40)+": "+FitLine(r.Reason, 70),
			fmt.Sprintf("To try again: walkie replies %d retry %s", n, r.ID))
	}
	return strings.Join(lines, "\n")
}

// HeldNotice says a reply waits for another session because this session's thread stopped.
func HeldNotice(c *clienv.Env, n int, ids []string) string {
	return FitLine(fmt.Sprintf("Session %d's Codex thread stopped, so %s is held for another session.", n, strings.Join(ids, ", ")), wire.MaxLine) +
		"\nThe watcher stays on. See: walkie reroute list"
}

// IdleNotice says the watcher gave up after a long quiet and how to start it again.
func IdleNotice(c *clienv.Env, n int) string {
	return fmt.Sprintf("The watcher of session %d stopped after %d hours with no message.\nStart it again: walkie watch %d --detach",
		n, int(delivery.LiveFor.Hours()), n)
}

// ErrorNotice carries the error line that ended the watcher.
func ErrorNotice(c *clienv.Env, n int, errLine string) string {
	return fmt.Sprintf("The watcher of session %d stopped with an error.\n%s", n, FitLine(errLine, wire.MaxLine))
}
