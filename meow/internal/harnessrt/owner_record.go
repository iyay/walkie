package harnessrt

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
)

// RefreshOwner records the process running this command as session n's owner when this command
// runs as that session itself. A harness can bring a session back in a new process under the
// same id, so the record follows it there.
func RefreshOwner(c *clienv.Env, n int, ident Identity) {
	if c.OnBehalf {
		return
	}
	// A Claude Code process in another conversation is not this session's agent, whatever id it
	// brings. The refresh runs from hooks on every turn, so it turns such a caller away without
	// a word.
	if RunsAnotherConversation(c, n, ident.Name, ident.ID) {
		return
	}
	d := c.SessionDir(n)
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	// The same harness process can report a new id, like a Claude Code session resumed under it.
	// The recorded process proves it is the same agent, so the record follows the id. A harness
	// walkie cannot check (OpenCode serves every session from one process) keeps its record.
	// An id another session holds stays with it, and this one keeps its old id without a word:
	// the refresh runs from hooks on every turn.
	if ProcessOwned(harness) && harness == ident.Name && ident.ID != "" && !OwnedBy(strings.TrimSpace(statedir.SessionFile(d, "harness-id")), ident) && IDHolder(c, n, ident.ID) == 0 {
		if rec, err := ownership.Find(harness); err == nil {
			if recorded, ok := ownership.SessionHarnessPID(d); ok && recorded.Pid == rec.Pid && recorded.Start == rec.Start {
				statedir.WriteFile(filepath.Join(d, "harness-id"), ident.ID+"\n")
			}
		}
	}
	// Any caller can give any id, so the id alone never moves a record away from a live
	// owner. Only a gone owner, or none on record, lets the record follow the id.
	if ProcessOwned(harness) && ownership.HeldByOther(d, harness) {
		return
	}
	// The harness process moves with the session too, for every harness.
	if harness == ident.Name && ident.ID != "" && strings.TrimSpace(statedir.SessionFile(d, "harness-id")) == ident.ID {
		clienv.RecordHarnessPIDAndName(c, n, d, harness)
	}
	if !ProcessOwned(harness) || harness != ident.Name || ident.ID == "" || strings.TrimSpace(statedir.SessionFile(d, "harness-id")) != ident.ID {
		return
	}
	RecordOwner(d, harness)
}

// IDHolder is the session other than n that already holds id, or 0 when none does. Two
// sessions with one id make every lookup by that id find nobody, so no session takes an id
// that another one holds. An empty id names nobody, so no session holds it.
func IDHolder(c *clienv.Env, n int, id string) int {
	if id == "" {
		return 0
	}
	for m := 1; m <= statedir.MaxSession; m++ {
		if m != n && strings.TrimSpace(statedir.SessionFile(c.SessionDir(m), "harness-id")) == id {
			return m
		}
	}
	return 0
}

// RebindSession moves session n from one owner to another. The evidence goes first and is put
// back when the id cannot follow, so the session keeps a pair that belongs together. A takeover
// and a new conversation of the same process (new_session_hook.go) call it, each while no
// watcher runs and under the takeover lock. Both ask IDHolder before any watcher stops (a
// takeover through TakeoverTargetFor), and the write asks again.
func RebindSession(c *clienv.Env, n int, from, to SessionOwner) error {
	if err := writeSessionBinding(c, n, from, to); err != nil {
		return err
	}
	recordTakeoverPID(c, n, c.SessionDir(n), strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "harness")))
	return nil
}

func writeSessionBinding(c *clienv.Env, n int, from, to SessionOwner) error {
	// Every bind writes here, the Codex reset too, so this one check keeps an id with the
	// session that holds it. It makes a race with another session smaller, but does not close
	// it: the takeover lock is this session's only.
	if m := IDHolder(c, n, to.ID); m != 0 {
		return fmt.Errorf("session #%d already holds this harness id; it still names %s", m, from.ID)
	}
	d := c.SessionDir(n)
	id := filepath.Join(d, "harness-id")
	was := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	harness := was
	if to.Harness != "" {
		harness = to.Harness
	}
	name := evidenceFile(harness)
	if name == "" {
		// The id is all an OpenCode session has, so one write moves it whole.
		if err := ownership.WriteBinding(id, to.ID+"\n"); err != nil {
			return fmt.Errorf("cannot record the new owner: %v; it still names %s", err, from.ID)
		}
		return writeSessionHarness(c, d, was, harness, from)
	}
	evidence := filepath.Join(d, name)
	// The old evidence is only put back when it lived in this same file.
	old := from.Evidence
	if name != evidenceFile(was) {
		old = ""
	}
	putBack := func() error {
		if old == "" {
			return os.Remove(evidence)
		}
		return ownership.WriteBinding(evidence, old+"\n")
	}
	if err := ownership.WriteBinding(evidence, to.Evidence+"\n"); err != nil {
		return fmt.Errorf("cannot record the new owner: %v; it still names %s with %s", err, from.ID, from.Evidence)
	}
	if err := ownership.WriteBinding(id, to.ID+"\n"); err != nil {
		// A session with no evidence before goes back to having none.
		if back := putBack(); back != nil {
			return fmt.Errorf("cannot record the new owner: %v, nor put the old one back: %v; it now names %s with %s", err, back, from.ID, to.Evidence)
		}
		return fmt.Errorf("cannot record the new owner: %v; it still names %s with %s", err, from.ID, from.Evidence)
	}
	if harness == was {
		return nil
	}
	if err := writeSessionHarness(c, d, was, harness, from); err != nil {
		if back := putBack(); back != nil {
			return fmt.Errorf("%v; the old owner's evidence did not come back either: %v", err, back)
		}
		return err
	}
	return nil
}

// evidenceFile is the file that ties a harness's session id to a live harness, empty for
// OpenCode, whose service answers for the session itself.
func evidenceFile(harness string) string {
	switch harness {
	case "Codex":
		return "codex-home"
	case "OpenCode":
		return ""
	}
	return "owner"
}

// writeSessionHarness records the new harness once a takeover moved the session to another one,
// and removes the evidence only the old harness used, so no check reads it for the new one.
// When the harness cannot be written, the old id goes back, so the session keeps a pair that
// belongs together.
func writeSessionHarness(c *clienv.Env, d, was, harness string, from SessionOwner) error {
	if harness == was {
		return nil
	}
	if err := ownership.WriteBinding(filepath.Join(d, "harness"), harness+"\n"); err != nil {
		if back := ownership.WriteBinding(filepath.Join(d, "harness-id"), from.ID+"\n"); back != nil {
			return fmt.Errorf("cannot record the new harness %s: %v, nor put the old id back: %v", harness, err, back)
		}
		return fmt.Errorf("cannot record the new harness %s: %v; it still runs %s as %s", harness, err, was, from.ID)
	}
	// The move already happened, so a leftover file only gets a warning.
	if old := evidenceFile(was); old != "" && old != evidenceFile(harness) {
		if err := os.Remove(filepath.Join(d, old)); err != nil && !os.IsNotExist(err) && c.Err != nil {
			fmt.Fprintf(c.Err, "warning: cannot remove the old %s file: %v\n", old, err)
		}
	}
	return nil
}

// recordTakeoverPID records the new owner's process after a takeover. When it cannot, the old
// record still names the old owner, which must no longer speak for this session, so it goes.
func recordTakeoverPID(c *clienv.Env, n int, d, harness string) {
	if clienv.RecordHarnessPIDAndName(c, n, d, harness) {
		return
	}
	err := os.Remove(filepath.Join(d, "harness-pid"))
	if c.Err == nil {
		// No place to warn: a failed remove still goes to the standard log, so it is not lost.
		if err != nil && !os.IsNotExist(err) {
			log.Printf("session #%d: cannot remove the old owner's harness-pid: %v", n, err)
		}
		return
	}
	if err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(c.Err, "warning: cannot remove the old owner's harness-pid of session #%d: %v; the old process may still send peer requests\n", n, err)
		return
	}
	fmt.Fprintf(c.Err, "warning: cannot find the %s process; session #%d cannot send peer requests\n", harness, n)
}
