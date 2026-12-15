package upkeep

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// DoctorReport prints one line per check and counts the three kinds of line.
type DoctorReport struct {
	Out              io.Writer
	Ok, Fix, Unknown int
}

func (r *DoctorReport) Line(word, check, text string) {
	switch word {
	case "ok":
		r.Ok++
	case "fix":
		r.Fix++
	default:
		r.Unknown++
	}
	fmt.Fprintf(r.Out, "%s %s: %s\n", word, check, text)
}

// DoctorScope is the one session asked for, or every session folder: also one ls no longer
// lists, so a session whose owner died long ago still gets its line.
func DoctorScope(c *clienv.Env, n int) []int {
	if n != 0 {
		return []int{n}
	}
	var out []int
	for i := 1; i <= statedir.MaxSession; i++ {
		if c.SessionExists(i) {
			out = append(out, i)
		}
	}
	return out
}

// DoctorDaemon asks the daemon what status asks. A daemon that does not answer is left down.
func DoctorDaemon(c *clienv.Env, r *DoctorReport) {
	resp, err := c.Ask(wire.Request{Cmd: "status"})
	if err != nil {
		if st, off := platform.ReadOffMark(c.Dir); off {
			if st.Reason == "" {
				r.Line("ok", "daemon", "turned off on purpose; turn it on with walkie daemon on")
				return
			}
			// The daemon stopped itself because WhatsApp refused its link: the user has a step to take.
			r.Line("fix", "daemon", st.Line(time.Now()))
			return
		}
		r.Line("fix", "daemon", "does not answer; the next walkie start or walkie send starts it; with a login agent, walkie daemon on")
		return
	}
	switch resp.Status {
	case "linked":
		r.Line("ok", "daemon", "answers and linked")
	case "unlinked":
		r.Line("fix", "daemon", "no WhatsApp account is linked; run walkie setup <phone>, which prints a fresh pairing code")
	case "wrongaccount":
		r.Line("fix", "daemon", daemonapi.WrongAccountRefusal)
	default:
		r.Line("unknown", "daemon", "answers "+strconv.Quote(resp.Status))
	}
}

// MachineBootTime is when this machine booted, in Unix seconds. A test swaps it.
var MachineBootTime = platform.BootTime

// DoctorHarness checks the agent of a paused session. A restart stops every agent at once,
// and then each tab gets its agent back with /walkie, or resume all opens them again. An agent
// that stopped on its own is one session to resume or close. A process nobody can check gets
// no line: the owner line already says what is unknown.
func DoctorHarness(c *clienv.Env, r *DoctorReport, n int, check string) {
	if !clienv.Paused(c, n) {
		return
	}
	rec, ok := ownership.SessionHarnessPID(c.SessionDir(n))
	if !ok {
		return
	}
	if alive, why := ownership.State(rec); alive || why != "" {
		return
	}
	// A boot time that cannot be read is not proof of a restart, so the plain fix shows.
	if boot, err := MachineBootTime(); err == nil && boot > rec.Start {
		r.Line("fix", check, "its agent is gone after a restart; run /walkie in its tab or walkie resume all")
		return
	}
	r.Line("fix", check, fmt.Sprintf("its agent is gone; run walkie resume %d or walkie close %d", n, n))
}

// DoctorReplies counts the replies that wait for a person, the way ls and replies sort them.
func DoctorReplies(c *clienv.Env, r *DoctorReport, n int, check string) {
	recs, err := delivery.NewStore(c.Dir).List(n)
	if err != nil {
		r.Line("unknown", check, "the reply records cannot be read")
		return
	}
	counts := map[string]int{}
	first := ""
	for _, rec := range recs {
		if kind := rec.Attention(); kind != "" {
			counts[kind]++
			if first == "" {
				first = rec.Source
			}
		}
	}
	if first == "" {
		return
	}
	var parts []string
	for _, kind := range []string{"uncertain", "refused", "parked"} {
		if counts[kind] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[kind], kind))
		}
	}
	r.Line("fix", check, fmt.Sprintf("%s; run walkie replies %d show %s, then accepted or retry", strings.Join(parts, ", "), n, first))
}

// DoctorOrders says how many orders are open and how old the oldest is, when its record says.
func DoctorOrders(c *clienv.Env, r *DoctorReport, n int, check string) {
	d := c.SessionDir(n)
	open := orderbook.ReadOrdersFile(filepath.Join(d, "open-orders"))
	if len(open) == 0 {
		return
	}
	when := map[string]time.Time{}
	for _, e := range delivery.ReadOrderRecord(delivery.OrderRecordPath(c.Dir, n)) {
		when[e.ID] = e.Time
	}
	var oldest time.Time
	for _, o := range open {
		if t, ok := when[o.ID]; ok && (oldest.IsZero() || t.Before(oldest)) {
			oldest = t
		}
	}
	text := fmt.Sprintf("%d open", len(open))
	if !oldest.IsZero() {
		text += ", the oldest " + time.Since(oldest).Round(time.Minute).String() + " old"
	}
	r.Line("ok", check, text)
}

// QueuedLines counts the items in a session's queue file straight from disk. The daemon's
// peek is not used: it rewrites the session's seen stamp and holds the items it hands out.
// A quiet peer item is not counted: it is news that never goes out alone, so it is no reason
// to start a watcher. A line that does not parse still counts.
func QueuedLines(d string) (int, error) {
	f, err := os.Open(filepath.Join(d, "queue.jsonl"))
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	count := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var item delivery.Routed
		if json.Unmarshal(sc.Bytes(), &item) == nil && item.Quiet {
			continue
		}
		count++
	}
	return count, sc.Err()
}

// Plural says "1 item" or "2 items".
func Plural(k int, word string) string {
	if k == 1 {
		return "1 " + word
	}
	return strconv.Itoa(k) + " " + word + "s"
}

// dispatcherLine judges the dispatcher's recorded process as workspace status does.
func (r *DoctorReport) dispatcherLine(w workspaces.Workspace) {
	name := "the dispatcher"
	if w.DispatcherSession != 0 {
		name += " #" + strconv.Itoa(w.DispatcherSession)
	}
	switch wsops.ProcessWord(ownership.Record{Pid: w.DispatcherPID, Start: w.DispatcherStart}) {
	case "running":
		r.Line("ok", "workspace", name+" runs")
	case "gone":
		r.Line("fix", "workspace", name+" is gone; run walkie workspace status")
	default:
		r.Line("unknown", "workspace", "cannot tell whether "+name+" runs")
	}
}
