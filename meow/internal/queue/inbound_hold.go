package queue

import (
	"encoding/json"
	"fmt"
	"os"

	"walkie/internal/brief"
	"walkie/internal/delivery"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

func (q *Queues) ReadHold(dir string, chat string) (delivery.InboundHold, error) {
	var h delivery.InboundHold
	data, err := os.ReadFile(delivery.HoldPath(dir, chat))
	if os.IsNotExist(err) {
		return h, nil
	}
	if err != nil {
		return h, err
	}
	err = json.Unmarshal(data, &h)
	if err == nil && (h.Session < 1 || h.Session > statedir.MaxSession || h.Seen == nil || (!h.Active && len(h.Pending) > 0)) {
		err = fmt.Errorf("invalid hold state")
	}
	if err == nil && h.Release != nil {
		// The queue may have committed before the daemon could clear the pending prefix.
		if h.Release.Count < 1 || h.Release.Count > len(h.Pending) {
			return h, fmt.Errorf("invalid hold release")
		}
		queued, checkErr := q.HoldQueued(dir, h.Release.Item)
		if checkErr != nil {
			return h, checkErr
		}
		if queued {
			h.Pending = h.Pending[h.Release.Count:]
			h.Active = len(h.Pending) > 0
			h.Release = nil
			err = delivery.SaveHold(dir, chat, h)
		}
	}
	return h, err
}

func (q *Queues) HoldQueued(dir string, item delivery.Routed) (bool, error) {
	if delivery.NewStore(dir).Exists(item.N, item.ID) {
		return true, nil
	}
	q.Mu.Lock()
	defer q.Mu.Unlock()
	items, err := delivery.ReadQueueFile(dir, item.N)
	for _, queued := range items {
		if queued.ID == item.ID {
			return true, nil
		}
	}
	return false, err
}

// FinishHold is called under the daemon's request lock; only the selected prefix leaves the
// pending set.
func (q *Queues) FinishHold(dir string, chat string, h *delivery.InboundHold, count int, send bool) (string, error) {
	h.Release = nil
	if send && count > 0 {
		last := h.Pending[count-1]
		item := delivery.Routed{N: h.Session, Chat: chat, ID: last.ID, Time: last.Time, Text: last.Text, Kind: "ORDER", Members: append([]delivery.Routed(nil), h.Pending[:count]...)}
		// Save the release intent before the queue can hand the package to a watcher.
		h.Release = &delivery.HoldRelease{Item: item, Count: count}
		if err := delivery.SaveHold(dir, chat, *h); err != nil {
			return "", err
		}
		if err := q.Append(dir, item); err != nil {
			return "", err
		}
	}
	h.Release = nil
	h.Pending = h.Pending[count:]
	h.Active = len(h.Pending) > 0

	if err := delivery.SaveHold(dir, chat, *h); err != nil {
		return "", err
	}
	action := "Canceled"
	if send {
		action = "Sent"
	}
	return fmt.Sprintf("%s %d held messages.", action, count), nil
}

func (q *Queues) HoldReaction(dir string, m wire.InMsg, st delivery.SessionState) (bool, string) {
	h, err := q.ReadHold(dir, m.Chat)
	if err != nil {
		return true, "Hold failed; pending messages were kept: " + brief.Line(err.Error())
	}
	if h.Seen[m.ID] {
		return true, ""
	}
	if !h.Active {
		return false, ""
	}
	probe := m
	probe.Kind, probe.Text = "message", "hold control"
	destinations := delivery.Route(st, probe)
	if len(destinations) != 1 || destinations[0].N != h.Session {
		return true, "Hold unchanged: restore the held session's group and workspace binding before sending or canceling."
	}
	h.MarkSeen(m.ID)
	for i, item := range h.Pending {
		if item.ID == m.Target && (m.Text == "👍" || m.Text == "❌") {
			text, err := q.FinishHold(dir, m.Chat, &h, i+1, m.Text == "👍")
			if err != nil {
				text = "Hold failed; pending messages were kept. Try again: " + brief.Line(err.Error())
			}
			return true, text
		}
	}
	if err := delivery.SaveHold(dir, m.Chat, h); err != nil {
		return true, "Hold failed; pending messages were kept: " + brief.Line(err.Error())
	}
	return true, ""
}
