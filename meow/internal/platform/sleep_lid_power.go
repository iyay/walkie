package platform

import (
	"bufio"
	"os/exec"
	"strings"
	"time"
)

// pmset -g pslog prints a line each time the power source changes and nothing in between, so
// the lid hold hears about a pulled charger at once without reading the source on a timer.

// lidPslogRetry is how long a child that died or would not start waits before the next try.
const lidPslogRetry = time.Minute

// lidPowerPrefix starts the one pslog line that names the power source.
const lidPowerPrefix = "Now drawing from "

// LidPslog starts pmset -g pslog, hands each line it prints to onLine, and calls onExit once
// it ends. It returns the stop that ends it. A variable, so a test never starts pmset.
var LidPslog = func(onLine func(string), onExit func()) (func(), error) {
	cmd := exec.Command("pmset", "-g", "pslog")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		scanner := bufio.NewScanner(out)
		for scanner.Scan() {
			onLine(scanner.Text())
		}
		cmd.Wait()
		onExit()
	}()
	return func() { cmd.Process.Kill() }, nil
}

// FollowPower keeps the pslog child running while the lid switch is on and stops it when the
// switch goes off. A child that died or would not start is tried again after a minute; the
// five-minute read covers until then.
func (h *LidHolder) FollowPower(on bool) {
	if !LidSupported {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !on {
		h.stopChild()
		return
	}
	if h.child != nil || (!h.childDownAt.IsZero() && h.Now().Sub(h.childDownAt) < lidPslogRetry) {
		return
	}
	h.childID++
	id := h.childID
	stop, err := LidPslog(h.PowerLine, func() { h.childGone(id) })
	if err != nil {
		h.childDownAt = h.Now()
		return
	}
	h.child = stop
}

// stopChild ends the child, if one runs. The caller holds mu.
func (h *LidHolder) stopChild() {
	if h.child == nil {
		return
	}
	h.child()
	h.child = nil
	// A late exit from the child just stopped must not count as a crash.
	h.childID++
}

// childGone notes that a child ended on its own, so the five-minute read takes over and the
// next start waits a minute.
func (h *LidHolder) childGone(id int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if id != h.childID || h.child == nil {
		return
	}
	h.child = nil
	h.childDownAt = h.Now()
}

// PowerLine takes one pslog line. Only the line that names the source counts, with the same
// rule as the five-minute read: only a clear 'AC Power' is the charger.
func (h *LidHolder) PowerLine(line string) {
	i := strings.Index(line, lidPowerPrefix)
	if i < 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	ac := strings.Contains(line[i:], "'AC Power'")
	// The next tick sends the push, so a pull between two ticks is not lost.
	if h.onAC && !ac {
		h.Pulled = true
	}
	h.onAC = ac
	h.ReadAt = h.Now()
}
