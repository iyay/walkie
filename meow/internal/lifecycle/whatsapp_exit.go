package lifecycle

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/installer"
	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
)

// HeldExit is the first exit or close word that open orders held in a session, and when it
// came. It lives in memory only, so a daemon that starts again has none: ending a session must
// never follow from a word sent before a restart.
type HeldExit struct {
	Word string
	At   time.Time
}

// Runs holds the session numbers with one thing still running, so a second start for the
// same session is refused. For an exit or close that matters: a second word must start no
// second close, since that would write two closing lines and could close a new session that
// took the freed number. The zero value is ready to use.
type Runs struct {
	mu      sync.Mutex
	running map[int]bool
}

// Begin marks session n as running, and says false when it already was.
func (r *Runs) Begin(n int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running[n] {
		return false
	}
	if r.running == nil {
		r.running = map[int]bool{}
	}
	r.running[n] = true
	return true
}

// End gives session n back, so a later start for it can run.
func (r *Runs) End(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.running, n)
}

// Running says whether session n is marked as running now.
func (r *Runs) Running(n int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running[n]
}

// WordPlace says where a word was sent: a daemon echo, the Announcement, or the session group
// of session n. The Announcement comes first, since a dispatcher keeps it as its own group. A
// session group counts only when the router would hand it an order there, so a group its
// workspace refuses stays inert.
func WordPlace(st delivery.SessionState, m wire.InMsg) (echo, announcement bool, n int) {
	if st.Owner[m.ID] != 0 {
		return true, false, 0
	}
	if st.Announcement[m.Chat] != 0 {
		return false, true, 0
	}
	n = st.Group[m.Chat]
	if items := delivery.Route(st, m); n == 0 || len(items) != 1 || items[0].N != n {
		return false, false, 0
	}
	return false, false, n
}

// LastPrinted is the last line a command printed, so a refusal names its own reason.
func LastPrinted(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return lines[len(lines)-1]
}

// exitEnds are the harnesses whose process walkie may end after an exit word: their screen can
// be read, so walkie can see they are idle. Others keep running and the user ends them.
var exitEnds = map[string]bool{"Claude Code": true, "OMP": true, "pi": true}

// BusyNote refuses an exit or close word while work waits for the agent, naming the word to send
// again.
func BusyNote(word string) string {
	return word + ": the agent is still working. Send /" + word + " again when it is done."
}

// ScreenNote refuses an exit or close word while the agent's screen is not idle. It names what
// walkie saw there, since a draft or a suggestion is not the agent at work.
func ScreenNote(word, why string) string {
	return word + ": the agent's terminal is not ready (" + why + "). Send /" + word + " again when it is."
}

// UnseenNote refuses an exit or close word that k open orders hold while walkie cannot see
// whether the agent is idle, so a second word cannot end the session either. why says what
// keeps walkie from seeing it.
func UnseenNote(word string, k int, why string) string {
	orders := "1 order is"
	if k > 1 {
		orders = strconv.Itoa(k) + " orders are"
	}
	return word + ": " + orders + " still open, and walkie cannot see whether the agent is idle (" + why + "). Send /" + word + " again once the agent closed its orders."
}

// ExitPlan is what an exit will do with the harness, decided before the close.
type ExitPlan struct {
	harness string
	Resume  string
	rec     ownership.Record
	// End is set only when walkie proved the recorded process is the idle harness.
	End bool
	// Idle is set when walkie read the agent's screen and saw no draft and no running turn.
	Idle bool
	// Why says why the harness keeps running, when it does.
	Why string
}

// PlanExit reads the session before its folder goes: which harness it is, how to resume it, and
// whether its process may be ended. busy is why the agent's screen is not idle, such as a
// running turn or a draft, and empty when it is idle or cannot be read.
func PlanExit(d string) (plan ExitPlan, busy string) {
	harness := installer.CanonicalHarness(strings.TrimSpace(statedir.SessionFile(d, "harness")))
	program := strings.ToLower(harness)
	if programs := ownership.HarnessPrograms[harness]; len(programs) > 0 {
		program = programs[0]
	}
	plan = ExitPlan{harness: harness, Resume: harnesskit.ResumeFor(program, strings.TrimSpace(statedir.SessionFile(d, "harness-id")))}
	if !exitEnds[harness] {
		plan.Why = "walkie does not end " + harness + " from WhatsApp"
		return plan, ""
	}
	if _, native, err := harnessrt.SavedNativeApp(d); err != nil || native {
		plan.Why = "it runs in its desktop app"
		return plan, ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pane, owned := terminals.PaneOwned(ctx, terminals.RealTermRun, d)
	if !owned || !terminals.PaneReadable(pane) {
		plan.Why = "walkie cannot read its terminal"
		return plan, ""
	}
	// A draft or a running turn would be lost, so the whole exit waits.
	if idle, why := terminals.PaneScreenIdle(ctx, terminals.RealTermRun, pane, harness); !idle {
		if why == "" {
			// The callers read an empty reason as idle, and the exit would go on while the agent works.
			why = "the screen is not idle"
		}
		return plan, why
	}
	plan.Idle = true
	rec, ok := ownership.SessionHarnessPID(d)
	if !ok || !sameProcess(rec) {
		plan.Why = "walkie cannot prove which process it is"
		return plan, ""
	}
	plan.rec, plan.End = rec, true
	return plan, ""
}

// sameProcess says whether the recorded pid still is the process that started at that time. A
// pid can be reused, so a pid alone never earns a signal.
func sameProcess(rec ownership.Record) bool {
	now, err := ownership.Of(rec.Pid)
	return err == nil && now.Start == rec.Start
}

// Before says what will happen to the harness, for a line written before the close.
func (p ExitPlan) Before() string {
	if p.End {
		return "walkie ends its agent (" + p.harness + ") now."
	}
	return p.keeps()
}

func (p ExitPlan) keeps() string {
	if p.Why == "" {
		// close left it running on purpose, so there is nothing to explain or to end.
		return "Its agent (" + p.harness + ") keeps running in its terminal."
	}
	return "Its agent (" + p.harness + ") keeps running: " + p.Why + ". End it in its own terminal."
}

// Finish ends the harness when the plan allows it, checking the process once more first.
func (p ExitPlan) Finish() string {
	if !p.End {
		return p.keeps()
	}
	if !sameProcess(p.rec) {
		p.Why = "its process changed during the close"
		return p.keeps()
	}
	if err := platform.PIDKillerFor().Kill(p.rec.Pid); err != nil {
		p.Why = "the signal failed: " + err.Error()
		return p.keeps()
	}
	return p.Ended()
}

// Ended is the outcome of a finish that ended the agent.
func (p ExitPlan) Ended() string {
	return "Its agent (" + p.harness + ") was ended."
}
