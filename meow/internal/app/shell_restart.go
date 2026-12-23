package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/launcher"
	"walkie/internal/orderbook"
	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// shellRunFile is in the session folder while a command runs. It tells the next daemon of a
// command that this one could not finish.
const shellRunFile = "shell-run"

// shellStopGrace is how long a command gets to clean up while the daemon stops. The whole exit has
// only exitBudget.
const shellStopGrace = 2 * time.Second

// shellLook is how often the daemon looks whether the session is still there. The CLI can remove
// one without a word to the daemon.
const shellLook = time.Second

// errShellSession says that the session of a command ended, or that another agent has it now.
var errShellSession = errors.New("the session of the command ended")

// shellRecord is what shellRunFile holds.
type shellRecord struct {
	Chat string `json:"chat"`
	ID   string `json:"id"`   // of the user's message
	Line string `json:"line"` // the first line of the command
	// PID is bash, and its process group too. It is 0 until bash started. Start is when that was, so
	// another process that has the same id later is not taken for it.
	PID   int    `json:"pid,omitempty"`
	Start string `json:"start,omitempty"`
	// Ended says that the daemon ended the command before it stopped.
	Ended bool `json:"ended,omitempty"`
}

// save writes the record to session folder d. It has to be there after a crash.
func (r shellRecord) save(d string) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return statedir.WriteFileSynced(filepath.Join(d, shellRunFile), append(data, '\n'))
}

// recorded says whether the record of the command is still there. It goes with the session folder,
// and a new session with the same number has a new folder.
func (r *shellRun) recorded() bool {
	_, err := os.Stat(filepath.Join(r.dir, shellRunFile))
	return !errors.Is(err, os.ErrNotExist)
}

// note changes the record of a command that runs. A record that cannot be written only makes the
// words after a restart less exact, so the command goes on.
func (r *shellRun) note(change func(*shellRecord)) {
	change(&r.record)
	if err := r.record.save(r.dir); err != nil && r.recorded() {
		fmt.Fprintln(os.Stderr, "walkie: shell command:", err)
	}
}

// started notes the process of the command.
func (r *shellRun) started(pid int) {
	// With no start time the next daemon leaves the process alone, which is safe.
	start, _ := platform.ProcessStartIdentity(pid)
	r.note(func(rec *shellRecord) { rec.PID, rec.Start = pid, start })
}

// watchShell ends the command when the daemon stops and when its session is gone.
func (s *server) watchShell(ctx context.Context, r *shellRun) {
	look := time.NewTicker(s.shell.look)
	defer look.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.quit:
			r.end(errDaemonStops)
			return
		case <-look.C:
			if !r.recorded() {
				r.end(errShellSession)
				return
			}
		}
	}
}

// shellPatience fires when a command that was asked to end must be killed. A daemon that stops in
// the meantime cannot wait that long.
func (s *server) shellPatience() <-chan time.Time {
	over := make(chan time.Time, 1)
	go func() {
		select {
		case <-time.After(shellGrace):
		case <-s.quit:
			time.Sleep(s.shell.stopGrace)
		}
		over <- time.Now()
	}()
	return over
}

// settleLostShells runs once when the daemon starts, before any message comes in. It ends each
// command the last daemon left running, and says in its group what became of it. No command runs
// again: it may have done half of its work.
func (s *server) settleLostShells() {
	// Glob fails only on a bad pattern, and this one is fixed.
	files, _ := filepath.Glob(filepath.Join(s.dir, "sessions", "*", shellRunFile))
	for _, file := range files {
		r, err := readShellRecord(file)
		what := `"` + r.Line + `"`
		if err != nil {
			fmt.Fprintln(os.Stderr, "walkie: lost shell command:", err)
			// The group is known from the session, and the rest is not.
			r, what = shellRecord{Chat: strings.TrimSpace(statedir.SessionFile(filepath.Dir(file), "group"))}, "a command"
		}
		became, killed := endLostShell(r, s.shell.stopGrace)
		if killed {
			// The next daemon has to say the same, if this one cannot.
			r.Ended = true
			if err := r.save(filepath.Dir(file)); err != nil {
				fmt.Fprintln(os.Stderr, "walkie: lost shell command:", err)
			}
		}
		req := shellRequest(r.Chat, "!: walkie restarted while "+what+" ran"+became)
		req.Parts[replyIDPart], req.Parts[replyMarkPart] = r.ID, orderbook.NoEmoji
		if err := s.queueOwn(req, time.Now()); err != nil {
			// The record stays, so the next daemon tells the group.
			fmt.Fprintln(os.Stderr, "walkie: lost shell command:", err)
			continue
		}
		dropShellRecord(filepath.Dir(file))
	}
}

func readShellRecord(file string) (r shellRecord, err error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return shellRecord{}, fmt.Errorf("%s: %w", file, err)
	}
	return r, nil
}

// endLostShell ends the command of r when it still runs, and says what became of it. killed says
// that it was ended here. The command has grace to end by itself.
func endLostShell(r shellRecord, grace time.Duration) (became string, killed bool) {
	const ended = ", and the command was ended. It may have done part of its work."
	start, running := platform.ProcessStartIdentity(r.PID)
	switch {
	case r.Ended:
		return ended, false
	case running && start == r.Start:
		launcher.EndGroup(r.PID, time.After(grace))
		return ended, true
	case r.PID == 0 || launcher.GroupRuns(r.PID):
		// These can be processes of a stranger that got the same id, so walkie ends none.
		return ". Part of it may still be running.", false
	}
	return ". It has ended by itself, and its result is lost.", false
}

// dropShellRecord removes the record in session folder d. The folder may be gone by now.
func dropShellRecord(d string) {
	if err := os.Remove(filepath.Join(d, shellRunFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(os.Stderr, "walkie: shell command:", err)
	}
}

// dropShellMark takes away the 💭 of a command that gets no result.
func (s *server) dropShellMark(chat, id string) {
	s.queueReaction(orderbook.ReactJob{Chat: chat, Target: id, Emoji: orderbook.NoEmoji, Move: true})
}
