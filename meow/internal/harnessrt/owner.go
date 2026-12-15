package harnessrt

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"walkie/internal/ownership"
	"walkie/internal/platform"
)

// OwnerProcesses reads the real process list. A test replaces it, so no test depends on the
// processes of the machine it runs on.
var OwnerProcesses = listProcesses

// Process is one running process: its pid and its full command line.
type Process struct {
	PID, PPID int
	Command   string
}

// listProcesses is every process on the machine with its parent and its command line.
func listProcesses() ([]Process, error) {
	table, err := platform.SharedProcTable(true)
	if err != nil {
		return nil, err
	}
	list := make([]Process, 0, len(table))
	for _, e := range table {
		list = append(list, Process{PID: e.PID, PPID: e.PPID, Command: e.Args})
	}
	return list, nil
}

// Descends says whether pid is ancestor itself or runs below it, by the parents in the list.
func Descends(pid, ancestor int, parents map[int]int) bool {
	for depth := 0; depth < 64 && pid > 1; depth++ {
		if pid == ancestor {
			return true
		}
		pid = parents[pid]
	}
	return false
}

// ProcessOwned says whether a harness's sessions are owned by a process walkie records. Codex
// is checked by its thread lock, and OpenCode in its own service, where one process serves
// every session.
func ProcessOwned(harness string) bool {
	return harness != "Codex" && harness != "OpenCode"
}

// RecordOwner writes the harness process that runs this command as session d's owner. With no
// such process nothing is written: the session still works, it only cannot be taken over.
func RecordOwner(d, harness string) {
	rec, err := ownership.Find(harness)
	if err != nil {
		return
	}
	data, _ := json.Marshal(rec)
	ownership.WriteBinding(filepath.Join(d, "owner"), string(data)+"\n")
}

// SessionOwner is who owns a session, as a takeover compares and writes it: the harness's
// session id and the evidence that ties it to a live harness. For Codex the evidence is the
// Codex home; OpenCode has none, since its service answers for the session itself; for every
// other harness it is the owner record, empty when the session has none. Harness is set only
// when the owner runs another harness than the session does now, so a takeover moves it too.
type SessionOwner struct {
	ID, Evidence, Harness string
}

// OwnerNoun is what a harness calls its own session, so a message names it the user's way.
func OwnerNoun(harness string) string {
	if harness == "Codex" {
		return "thread"
	}
	return "session"
}

// OwnerLive is what walkie knows about a session's harness process.
type OwnerLive int

const (
	// OwnerUnknown means walkie cannot tell, so it must not act as if the owner stopped.
	OwnerUnknown OwnerLive = iota
	OwnerAlive
	OwnerGone
)

// OwnedBy says whether this caller already owns a session with this harness id. A Codex shell
// may have started its session with either id it has for its thread.
func OwnedBy(owner string, ident Identity) bool {
	if owner == ident.ID {
		return true
	}
	return ident.Name == "Codex" && (owner == os.Getenv("CODEX_THREAD_ID") || owner == os.Getenv("CODEX_SESSION_ID"))
}

// OfferShape is what an offer printed by start looks like.
var OfferShape = regexp.MustCompile(`^[0-9a-f]{16}$`)

// OfferPrint names exactly the session an offer was made for: its number, group, owner and
// the owner's evidence. When any of them changes, an old offer no longer matches.
func OfferPrint(n int, group string, owner SessionOwner) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s\x00%s\x00%s", n, group, owner.ID, owner.Evidence)))
	return hex.EncodeToString(sum[:8])
}

// ReuseOffer is one session a new harness session may take over instead of making a new group.
// Why is the reason its owner is not proven gone, or "" when it is.
type ReuseOffer struct {
	N     int
	Label string
	Print string
	Why   string
	// PlaceOnly marks a dispatcher a start with no role may take only through its own pane or
	// tab name, never as the one candidate left and never from the printed list.
	PlaceOnly bool
}
