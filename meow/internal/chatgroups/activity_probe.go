package chatgroups

import (
	"sync"
	"sync/atomic"
	"time"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

type ActivityRecord struct {
	Event     string `json:"event"`
	State     string `json:"state"`
	Arrival   string `json:"arrival"`
	Timestamp string `json:"timestamp"`
	Read      string `json:"read"`
	Self      string `json:"self"`
	FullSync  string `json:"full_sync"`
}

type GroupActivityProbe struct {
	Group, Self, Lid types.JID
	Now              func() time.Time
	Queue            chan ActivityRecord
	Stop, Done       chan struct{}
	Once             sync.Once
	Deadline         time.Time
	Accepted         atomic.Uint64
	Observing        atomic.Int64
}

func (p *GroupActivityProbe) Observe(event any) {
	if p == nil {
		return
	}
	p.Observing.Add(1)
	defer p.Observing.Add(-1)
	select {
	case <-p.Stop:
		return
	default:
	}
	at := p.Now()
	if !at.Before(p.Deadline) {
		p.Once.Do(func() { close(p.Stop) })
		return
	}
	r := ActivityRecord{State: "unknown", Timestamp: "unknown", Read: "unknown", Self: "unknown", FullSync: "unknown"}
	var chat, sender types.JID
	var stamp time.Time
	switch v := event.(type) {
	case *events.Receipt:
		if v == nil {
			return
		}
		chat, sender, stamp = v.Chat, v.Sender, v.Timestamp
		r.Event = "receipt"
		switch v.Type {
		case types.ReceiptTypeDelivered:
			r.State = "delivered"
		case types.ReceiptTypeRead, types.ReceiptTypeReadSelf:
			r.State = string(v.Type)
			r.Read = "true"
		case types.ReceiptTypeSender, types.ReceiptTypeRetry, types.ReceiptTypePlayed, types.ReceiptTypePlayedSelf, types.ReceiptTypeServerError:
			r.State = string(v.Type)
		}
	case *events.ChatPresence:
		if v == nil {
			return
		}
		chat, sender = v.Chat, v.Sender
		r.Event = "typing"
		if v.State == types.ChatPresenceComposing || v.State == types.ChatPresencePaused {
			r.State = string(v.State)
		}
	case *events.MarkChatAsRead:
		if v == nil {
			return
		}
		chat, stamp = v.JID, v.Timestamp
		r.Event = "chat-read"
		if v.Action != nil && v.Action.Read != nil {
			if v.Action.GetRead() {
				r.Read = "true"
			} else {
				r.Read = "false"
			}
		}
		r.FullSync = "false"
		if v.FromFullSync {
			r.FullSync = "true"
		}
	default:
		return
	}
	if chat.ToNonAD() != p.Group {
		return
	}
	if !sender.IsEmpty() {
		r.Self = "false"
		if sender.ToNonAD() == p.Self || sender.ToNonAD() == p.Lid {
			r.Self = "true"
		}
	}
	r.Arrival = at.Format(time.RFC3339Nano)
	if !stamp.IsZero() {
		r.Timestamp = stamp.Format(time.RFC3339Nano)
	}
	p.Accepted.Add(1)
	select {
	case <-p.Stop:
		return
	default:
	}
	select {
	case p.Queue <- r:
	default:
	}
}

func (p *GroupActivityProbe) Close() {
	if p != nil {
		p.Once.Do(func() { close(p.Stop) })
		<-p.Done
	}
}
