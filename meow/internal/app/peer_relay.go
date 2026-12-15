package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/queue"
	"walkie/internal/wire"

	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/statedir"
)

// A relayed order is a user's order that one agent hands to another session in its workspace.
// The agent names the order by its id and never retypes it: the daemon takes the text from its
// own record of the orders it delivered, so an agent cannot change or invent what the user said.

// relayRecordFor is how long a relay blocks the same order from going to the same session again.
const relayRecordFor = 24 * time.Hour

// relayRecordCap is the most bytes the relay record may hold. A day of relays fits in it many
// times over, so a bigger file is not one this daemon wrote.
const relayRecordCap = 1 << 20

// relayAsk is one relay that passed the plain peer checks.
type relayAsk struct {
	from, to         int
	workspace, group string
	order, note      string
}

// relayEntry is one order sent to one session. It is on disk before the notice goes out, so a
// restart can never let the same order run twice in one session.
type relayEntry struct {
	Order string    `json:"order"`
	To    int       `json:"to"`
	Time  time.Time `json:"time"`
}

func relayRecordPath(dir string) string { return filepath.Join(dir, "relayed-orders.jsonl") }

// relayOrder runs under s.mu: it finds the order, refuses a repeat and writes the relay record.
// The notice is a WhatsApp send, so it runs later, once s.mu is let go.
func (s *server) relayOrder(ctx context.Context, a relayAsk) daemonapi.Response {
	now := time.Now()
	order, ok := delivery.DeliveredOrder(s.dir, a.from, a.order, now)
	if !ok {
		return daemonapi.Fail(fmt.Sprintf("peer --order: no text order with that id reached session #%d in the last hour", a.from))
	}
	added, err := addRelay(s.dir, relayEntry{Order: a.order, To: a.to, Time: now})
	if err != nil {
		return daemonapi.Fail("peer --order: cannot record the relay: " + err.Error())
	}
	if !added {
		return daemonapi.Fail(fmt.Sprintf("peer --order: this order was already relayed to session #%d", a.to))
	}
	return daemonapi.Response{After: func() daemonapi.Response { return s.finishRelay(ctx, a, order, now) }}
}

// finishRelay tells the target's group first, so the user sees the work and can stop it, and
// only then hands the order to the target. It runs without s.mu.
func (s *server) finishRelay(ctx context.Context, a relayAsk, order delivery.DeliveredEntry, now time.Time) daemonapi.Response {
	notice := s.handleCtx(ctx, wire.Request{Cmd: "send", To: a.group, Text: relayNoticeText(a.from, order.Text)})
	if !notice.OK && notice.ID == "" {
		// Nothing reached the user, so nothing runs. The record goes, so the agent can try again.
		s.mu.Lock()
		err := dropRelay(s.dir, a.order, a.to)
		s.mu.Unlock()
		if err != nil {
			fmt.Fprintln(os.Stderr, "walkie: relay record:", err)
		}
		return daemonapi.Fail(fmt.Sprintf("peer --order: the notice to session #%d was not sent, so nothing was relayed: %s", a.to, notice.Error))
	}
	// The item's id is the notice, so the target's progress marks and answer land on a message
	// in its own group. A notice still waiting in the outbox already has that id.
	item := delivery.Routed{
		N:             a.to,
		Chat:          a.group,
		Kind:          wire.KindOrderVia,
		ID:            notice.ID,
		Time:          now.Unix(),
		Text:          order.Text,
		PeerSource:    a.from,
		PeerWorkspace: a.workspace,
		Note:          a.note,
	}
	if err := s.q.AppendPeer(s.dir, item); err != nil {
		return daemonapi.Fail("peer --order: the notice went out but the order could not be queued: " + err.Error())
	}
	// AppendPeer leaves the session alone, as a plain peer item must. This one is the user's own
	// order, so it counts as the user being here: the target is marked seen, and a paused target
	// wakes to run it, the way a resume in its group wakes it.
	clienv.TouchSessionSeen(s.dir, a.to)
	if queue.PauseMarked(&clienv.Env{Dir: s.dir}, a.to) {
		s.wake(a.to)
	}
	return daemonapi.Response{OK: true, ID: notice.ID, Status: notice.Status, Parts: notice.Parts, AfterAnswer: notice.AfterAnswer}
}

// relayNoticeText is the line the user reads in the target's group.
func relayNoticeText(from int, text string) string {
	return fmt.Sprintf("Your order was relayed from session #%d:\n%s", from, text)
}

// readRelays reads the relay record. A file this daemon cannot read is an error, never an
// empty record: an empty one would let a repeat through.
func readRelays(dir string) ([]relayEntry, error) {
	f, err := os.Open(relayRecordPath(dir))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, relayRecordCap+1))
	if err != nil {
		return nil, err
	}
	if len(data) > relayRecordCap {
		return nil, errors.New("the relay record is too big")
	}
	var out []relayEntry
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		var e relayEntry
		if json.Unmarshal(line, &e) != nil || e.Order == "" {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

// writeRelays writes the whole record again, leaving out relays older than a day. The write
// goes through a temp file and a rename, so a reader never sees half a file.
func writeRelays(dir string, entries []relayEntry, now time.Time) error {
	var buf bytes.Buffer
	for _, e := range entries {
		if now.Sub(e.Time) >= relayRecordFor {
			continue
		}
		line, err := json.Marshal(e)
		if err != nil {
			return err
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	if buf.Len() > relayRecordCap {
		return errors.New("the relay record is full")
	}
	return statedir.WriteFileSynced(relayRecordPath(dir), buf.Bytes())
}

// addRelay records one relay and says false when the same order already went to the same
// session within a day. The caller holds s.mu, so two relays cannot both pass.
func addRelay(dir string, e relayEntry) (bool, error) {
	old, err := readRelays(dir)
	if err != nil {
		return false, err
	}
	for _, o := range old {
		if o.Order == e.Order && o.To == e.To && e.Time.Sub(o.Time) < relayRecordFor {
			return false, nil
		}
	}
	return true, writeRelays(dir, append(old, e), e.Time)
}

// dropRelay takes one relay out of the record. The caller holds s.mu.
func dropRelay(dir, order string, to int) error {
	old, err := readRelays(dir)
	if err != nil {
		return err
	}
	var kept []relayEntry
	for _, o := range old {
		if o.Order != order || o.To != to {
			kept = append(kept, o)
		}
	}
	return writeRelays(dir, kept, time.Now())
}
