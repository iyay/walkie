package orderbook

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"walkie/internal/daemonapi"
	"walkie/internal/wire"
)

// progressState is one chat's cadence on disk. It lives outside the session, so a restart
// never hands the group another five minutes, and an Announcement has its own.
type progressState struct {
	// Last is when an agent text last reached the chat, in Unix seconds. Zero means none has,
	// so the chat's first message passes.
	Last int64 `json:"last"`
	// Order counts the user's orders in the chat; Ack is the count a start report answered.
	// A start passes only while Ack is behind Order. Ack starts at -1, so the first start
	// passes even in a chat where the user never wrote.
	Order int `json:"order"`
	Ack   int `json:"ack"`
}

// ProgressPath is where one chat's cadence lives. The chat is a group or Announcement jid the
// send already checked against state/groups, and a jid holds no path separator.
func ProgressPath(dir string, chat string) string {
	return filepath.Join(dir, "progress", chat+".json")
}

// ReadProgress reads one chat's cadence. A missing record is a chat that has said nothing yet,
// so its first message passes. A record that cannot be read or parsed is an error, because a
// lost timer would flood the group.
func ReadProgress(dir string, chat string) (progressState, error) {
	st := progressState{Ack: -1}
	data, err := os.ReadFile(ProgressPath(dir, chat))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	// Pointers distinguish stored zeros from fields lost in an incomplete record.
	var record struct {
		Last  *int64 `json:"last"`
		Order *int   `json:"order"`
		Ack   *int   `json:"ack"`
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return progressState{Ack: -1}, fmt.Errorf("cannot read %s: %w", ProgressPath(dir, chat), err)
	}
	if record.Last == nil || record.Order == nil || record.Ack == nil {
		return st, fmt.Errorf("cannot read %s: last, order and ack must be integers", ProgressPath(dir, chat))
	}
	return progressState{Last: *record.Last, Order: *record.Order, Ack: *record.Ack}, nil
}

// writeProgress replaces one chat's cadence through a temp file, so a crash never leaves half
// a record behind.
func writeProgress(dir string, chat string, st progressState) error {
	path := ProgressPath(dir, chat)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", data, 0600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// ProgressAllowed says whether routine progress may go to this chat now, and how long it
// waits when it may not. A chat that heard nothing yet passes: its first message is news.
func ProgressAllowed(dir string, chat string, now time.Time) (bool, time.Duration, error) {
	st, err := ReadProgress(dir, chat)
	if err != nil {
		return false, 0, err
	}
	// A stamp after now comes from a clock that was set back. It would hold every text back
	// until the clock caught up, so it counts as missing and the next text writes a real one.
	if st.Last == 0 || time.Unix(st.Last, 0).After(now) {
		return true, 0, nil
	}
	waited := now.Sub(time.Unix(st.Last, 0))
	if waited >= ProgressWindow {
		return true, 0, nil
	}
	return false, ProgressWindow - waited, nil
}

// StartAllowed says whether a start report may go now: once for each order in the chat, and
// once in a chat where the work began in the terminal. Ack starts at -1, so a chat that never
// heard a start report admits one.
func StartAllowed(dir string, chat string) (bool, error) {
	st, err := ReadProgress(dir, chat)
	if err != nil {
		return false, err
	}
	return st.Order > st.Ack || st.Ack < 0, nil
}

// NoteProgress starts the chat's five minutes from now. A send that went out, or may have,
// calls it; a known failure does not.
func NoteProgress(dir string, chat string, now time.Time) error {
	st, err := ReadProgress(dir, chat)
	if err != nil {
		return err
	}
	st.Last = now.Unix()
	return writeProgress(dir, chat, st)
}

// AckStart marks the chat's newest order as answered by a start report, so a repeated one is
// held back. It runs only once the report was accepted, so a refused one still counts as owed.
func AckStart(dir string, chat string) error {
	st, err := ReadProgress(dir, chat)
	if err != nil {
		return err
	}
	st.Ack = st.Order
	return writeProgress(dir, chat, st)
}

// RecordProgressOrder counts one more user order in the chat, which admits one more start
// report. A batch that adds several orders admits one: the ack answers the newest. A record
// that cannot be written is logged and costs only the deduplication.
func RecordProgressOrder(dir string, chat string) error {
	st, err := ReadProgress(dir, chat)
	if err != nil {
		return err
	}
	st.Order++
	return writeProgress(dir, chat, st)
}

// ReopenStart gives a start report back when its queued message is set aside: the chat never
// heard it, so the order still owes the user one.
func ReopenStart(dir string, chat string) {
	st, err := ReadProgress(dir, chat)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: progress:", err)
		return
	}
	if st.Ack < 0 {
		return
	}
	st.Ack--
	if err := writeProgress(dir, chat, st); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: progress:", err)
	}
}

// AcceptProgress records an agent text the daemon took: a start report answers its order, and
// a text that went out, or may have, starts the chat's five minutes. A queued text sets the
// timer when the outbox sends it instead, since the user reads it later. It gives resp back
// with the time the next routine update may go, so the agent never has to work it out.
func AcceptProgress(dir string, r wire.Request, chat string, resp daemonapi.Response, now time.Time) daemonapi.Response {
	if !AgentText(r) || (!resp.OK && resp.ID == "") {
		return resp
	}
	if r.Parts["start"] == "1" {
		if err := AckStart(dir, chat); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: progress:", err)
		}
	}
	if resp.Status == "queued" {
		return resp
	}
	if err := NoteProgress(dir, chat, now); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: progress:", err)
		return resp
	}
	return WithNextProgress(resp, now.Add(ProgressWindow))
}
