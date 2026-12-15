package delivery

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// orderRecordFor is how long an order the router delivered can still be named by its id.
const orderRecordFor = time.Hour

// OrderRecordCap is the most bytes one session's record file may hold. One WhatsApp text
// fits in it many times over, so the newest orders always have room.
const OrderRecordCap = 1 << 20

// DeliveredEntry is one order the router queued for a session. The queue drops items once
// they are taken and the inbox also holds walkie's own echoes, so this record is the only
// proof that the user typed this text to this session.
type DeliveredEntry struct {
	ID   string    `json:"id"`
	Chat string    `json:"chat"`
	Text string    `json:"text"`
	Time time.Time `json:"time"`
}

func OrderRecordPath(dir string, n int) string {
	return filepath.Join(dir, "sessions", strconv.Itoa(n), "delivered-orders.jsonl")
}

// IsTextOrder says whether a routed item is a typed text order. A photo, a voice note or a
// file is left out: its text holds a tag and a path, not only what the user wrote.
func IsTextOrder(m wire.InMsg, r Routed) bool {
	return r.Kind == "ORDER" && m.Image == nil && m.Voice == nil && m.Attachment == nil
}

// ReadOrderRecord reads a session's record. A line that does not parse is skipped, and a file
// bigger than the cap is not one this daemon wrote, so none of it is trusted.
func ReadOrderRecord(path string) []DeliveredEntry {
	f, err := os.Open(path)
	if err != nil {
		if !os.IsNotExist(err) {
			fmt.Fprintln(os.Stderr, "walkie: order record:", err)
		}
		return nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, OrderRecordCap+1))
	if err != nil || len(data) > OrderRecordCap {
		fmt.Fprintln(os.Stderr, "walkie: order record is unreadable or too big, so it is ignored:", path)
		return nil
	}
	var out []DeliveredEntry
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		var e DeliveredEntry
		if json.Unmarshal(line, &e) != nil || e.ID == "" {
			continue
		}
		out = append(out, e)
	}
	return out
}

// RecordOrder adds one delivered order to its session's record. It writes the whole file again
// each time, so orders older than one hour drop out and the oldest go first when the file is
// full. The write goes through a temp file and a rename, so a reader never sees half a file.
func RecordOrder(dir string, r Routed, now time.Time) error {
	entry := DeliveredEntry{ID: r.ID, Chat: r.Chat, Text: r.Text, Time: now}
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	if len(line)+1 > OrderRecordCap {
		return errors.New("the order is too big to record")
	}
	path := OrderRecordPath(dir, r.N)
	return writeOrderRecord(path, append(ReadOrderRecord(path), entry), now)
}

// writeOrderRecord saves the entries, oldest first. Entries older than one hour are left out.
// When the file would pass the cap, the oldest entries are the ones left out.
func writeOrderRecord(path string, entries []DeliveredEntry, now time.Time) error {
	size := 0
	// Walk from the newest, so the oldest are the ones left out when room runs out.
	var kept [][]byte
	for i := len(entries) - 1; i >= 0; i-- {
		if now.Sub(entries[i].Time) >= orderRecordFor {
			continue
		}
		b, err := json.Marshal(entries[i])
		if err != nil || size+len(b)+1 > OrderRecordCap {
			break
		}
		size += len(b) + 1
		kept = append(kept, b)
	}
	var buf bytes.Buffer
	for i := len(kept) - 1; i >= 0; i-- {
		buf.Write(kept[i])
		buf.WriteByte('\n')
	}
	return statedir.WriteFileSynced(path, buf.Bytes())
}

// ChangeOrderRecord keeps the record in step with an order the user edited or took back while
// it still waited in the queue. The relay takes its words only from this record, so an edit
// gives the entry the new words and a delete removes the entry. The entry keeps its time, so an
// edit does not give the order a longer life. An id the record does not hold is left alone and
// nothing is written.
func ChangeOrderRecord(dir string, n int, id string, drop bool, text string, now time.Time) error {
	path := OrderRecordPath(dir, n)
	entries := ReadOrderRecord(path)
	at := slices.IndexFunc(entries, func(e DeliveredEntry) bool { return e.ID == id })
	if at < 0 {
		return nil
	}
	if drop {
		entries = slices.Delete(entries, at, at+1)
	} else {
		entries[at].Text = text
	}
	return writeOrderRecord(path, entries, now)
}

// DeliveredOrder finds the order with this id that the router delivered to this session less
// than one hour before now. A damaged record gives no hit, never a made-up one.
func DeliveredOrder(dir string, session int, id string, now time.Time) (DeliveredEntry, bool) {
	if session < 1 || session > statedir.MaxSession || id == "" {
		return DeliveredEntry{}, false
	}
	entries := ReadOrderRecord(OrderRecordPath(dir, session))
	for i := len(entries) - 1; i >= 0; i-- {
		if e := entries[i]; e.ID == id && now.Sub(e.Time) < orderRecordFor {
			return e, true
		}
	}
	return DeliveredEntry{}, false
}
