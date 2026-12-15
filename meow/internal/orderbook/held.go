package orderbook

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// HeldItem is an item that a --done answer closed while the agent's turn still ran. It keeps
// its 💭 until the turn really ends, and only then gets its ✅. It lives outside open-orders,
// so everything that reads open-orders treats it as answered, the way it always treated a
// --done item.
type HeldItem struct {
	OpenOrder
	// Answer is the --done answer. Its ✅ goes there when the 💭 of the item sits on a message
	// that an item still open uses.
	Answer string `json:"answer"`
	// AnswerChat is the chat of that answer. An item from another chat, such as an order from
	// a bound Announcement, keeps its 💭 in its own chat.
	AnswerChat string `json:"answer_chat"`
}

// TurnEnd is the last turn end walkie's Stop hook reported for a session. A --done holds its
// ✅ only while this matches the harness process running now: that proves the Stop hook runs,
// so the 💭 cannot stay forever.
type TurnEnd struct {
	// SessionID is the conversation id the Stop hook sent.
	SessionID string `json:"session_id"`
	// HarnessPID is the session's harness-pid file as it read at that turn end. A new process,
	// even one with an old pid, writes a different one.
	HarnessPID string    `json:"harness_pid"`
	At         time.Time `json:"at"`
}

func heldPath(dir string, n int) string {
	return filepath.Join(dir, "sessions", strconv.Itoa(n), "held")
}

func turnEndPath(dir string, n int) string {
	return filepath.Join(dir, "sessions", strconv.Itoa(n), "turn-end")
}

// ReadHeld reads session n's held items, oldest first. A line that is not JSON or has no id
// is skipped, the way ReadOrdersFile skips it. The caller holds OrderBook.Mu.
func ReadHeld(dir string, n int) []HeldItem {
	f, err := os.Open(heldPath(dir, n))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []HeldItem
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var h HeldItem
		if json.Unmarshal(sc.Bytes(), &h) == nil && h.ID != "" {
			out = append(out, h)
		}
	}
	return out
}

// WriteHeld replaces session n's held items through a temp file, so a crash never leaves half
// a file. No items removes the file. The caller holds OrderBook.Mu.
func WriteHeld(dir string, n int, items []HeldItem) error {
	if len(items) == 0 {
		if err := os.Remove(heldPath(dir, n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	var b []byte
	for _, h := range items {
		line, err := json.Marshal(h)
		if err != nil {
			return err
		}
		b = append(append(b, line...), '\n')
	}
	return writeAtomic(heldPath(dir, n), b)
}

// ReadTurnEnd reads session n's last turn end. A missing or broken record, or one without a
// session id or harness record, is no record: it must never count as proof.
func ReadTurnEnd(dir string, n int) (TurnEnd, bool) {
	data, err := os.ReadFile(turnEndPath(dir, n))
	if err != nil {
		return TurnEnd{}, false
	}
	var rec TurnEnd
	if json.Unmarshal(data, &rec) != nil || rec.SessionID == "" || rec.HarnessPID == "" {
		return TurnEnd{}, false
	}
	return rec, true
}

// WriteTurnEnd saves session n's last turn end.
func WriteTurnEnd(dir string, n int, rec TurnEnd) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return writeAtomic(turnEndPath(dir, n), append(b, '\n'))
}

func writeAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
