package harnessrt

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"walkie/internal/brief"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

// A busy pane is read again every NamingPoll, for at most NamingDeadline, the same wait a typed
// resume gets. Vars, so tests keep every wait short.
var (
	NamingPoll     = 2 * time.Second
	NamingDeadline = 10 * time.Minute
	// NamingAsync lets a request leave the wait on a goroutine of its own. Tests turn it off, so
	// no wait outlives the test whose fakes it reads.
	NamingAsync = true
)

// PaneIdleCheck reads whether a pane waits for input. Codex draws its own frame, so it is read
// the way a Codex reset reads it. A var, so a test can say so for a harness whose screen it does
// not draw.
var PaneIdleCheck = func(ctx context.Context, run terminals.TermRun, pane terminals.PaneRecord, harness string) (bool, string) {
	if harness != "Codex" {
		return terminals.PaneScreenIdle(ctx, run, pane, harness)
	}
	vt, err := terminals.PaneCapture(ctx, run, pane)
	if err != nil {
		return false, "the screen could not be read: " + err.Error()
	}
	if !CodexStatusIdle(vt) {
		return false, "the Codex prompt is not waiting"
	}
	return true, ""
}

// HarnessRename is the command each harness takes to rename its own conversation. Agent has no
// program of its own, and walkie cannot read an OpenCode screen as idle, so neither has one.
var HarnessRename = map[string]string{
	"Claude Code": "/rename",
	"OMP":         "/rename",
	"Codex":       "/rename",
	"pi":          "/name",
}

// Naming holds the one group name still waiting to be typed into each session's harness, and
// the last reason a waiting session's pane read busy, for the give-up line. It has its own lock.
type Naming struct {
	mu        sync.Mutex
	naming    map[int]string
	namingWhy map[int]string
}

// Queue keeps one waiting name per session. A newer name replaces a waiting one,
// so only one rename is ever typed; the first request runs the wait, a later one only swaps
// the name it will type. It returns why the first try gave up, and a wait that gives up tells
// tell, when there is one.
func (m *Naming) Queue(wg *sync.WaitGroup, n int, d, name string, inPlace bool, tell func(why string)) string {
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	command, ok := HarnessRename[harness]
	if !ok {
		fmt.Fprintf(os.Stderr, "walkie: session #%d runs %s, which walkie cannot rename; its conversation keeps its name\n", n, harness)
		return ""
	}
	m.mu.Lock()
	if m.naming == nil {
		m.naming, m.namingWhy = map[int]string{}, map[int]string{}
	}
	_, waiting := m.naming[n]
	m.naming[n] = name
	m.mu.Unlock()
	if waiting {
		return ""
	}
	if done, why := m.Try(n, d, harness, command); done {
		return why
	}
	wait := func() {
		if why := m.wait(n, d, harness, command); why != "" && tell != nil {
			tell(why)
		}
	}
	if inPlace || !NamingAsync {
		wait()
		return ""
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		wait()
	}()
	return ""
}

// Why the harness keeps its old name, each with the step that fixes it.
const (
	renameNotOwned = "walkie cannot type into its pane. Type /walkie in its tab, then send /rename again."
	renameBusy     = "it stayed busy too long. Send /rename again when it is idle."
)

// takeName hands over the newest waiting name for session n and clears the slot.
func (m *Naming) takeName(n int) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	name := m.naming[n]
	delete(m.naming, n)
	return name
}

// Try reads the pane once. It types the newest name into an idle pane it owns, and
// gives up on a pane it does not own. It says false only while the pane is busy, so the caller
// knows to wait. why says why it gave up, or is empty when the name went in.
func (m *Naming) Try(n int, d, harness, command string) (done bool, why string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pane, owned := terminals.PaneOwned(ctx, terminals.RealTermRun, d)
	if !owned || !terminals.PaneReadable(pane) {
		fmt.Fprintf(os.Stderr, "walkie: cannot type the rename into session #%d's pane; its conversation keeps its name\n", n)
		m.takeName(n)
		return true, renameNotOwned
	}
	idle, why := PaneIdleCheck(ctx, terminals.RealTermRun, pane, harness)
	if !idle {
		m.mu.Lock()
		if m.namingWhy == nil {
			m.namingWhy = map[int]string{}
		}
		m.namingWhy[n] = why
		m.mu.Unlock()
		return false, ""
	}
	if err := terminals.TypeInto(ctx, terminals.RealTermRun, pane, command+" "+m.takeName(n)); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: cannot type the rename into session #%d: %v\n", n, err)
		return true, "the rename could not be typed: " + brief.Line(err.Error()) + ". Send /rename again."
	}
	return true, ""
}

// wait waits for a busy pane to read idle, as a typed resume does. A pane still
// busy at the limit gets nothing typed. It returns why the name did not go in, or "".
func (m *Naming) wait(n int, d, harness, command string) string {
	for deadline := time.Now().Add(NamingDeadline); ; {
		time.Sleep(NamingPoll)
		if done, why := m.Try(n, d, harness, command); done {
			return why
		}
		if time.Now().After(deadline) {
			m.mu.Lock()
			why := m.namingWhy[n]
			delete(m.namingWhy, n)
			m.mu.Unlock()
			fmt.Fprintf(os.Stderr, "walkie: session #%d stayed busy for %s (%s); its conversation keeps its name\n", n, NamingDeadline, why)
			m.takeName(n)
			return renameBusy
		}
	}
}
