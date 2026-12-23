package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// deliveredOrders handles a watcher saying it put these queued items in the agent's hands. The
// ids are looked up in the session's queue, which still holds them until the ack, so an id the
// queue does not have is skipped. Only ORDER, ORDER-VIA, STATUS and REACTION items get a record and a 💭. A queue that cannot
// be read, or a record that cannot be written, is an error.
func (s *server) deliveredOrders(n int, ids []string) error {
	want := map[string]bool{}
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			want[id] = true
		}
	}
	if len(want) == 0 {
		return nil
	}
	s.q.Mu.Lock()
	queued, err := delivery.ReadQueueFile(s.dir, n)
	s.q.Mu.Unlock()
	if err != nil {
		// The watcher must hear it: without the queue no order is recorded, and it warns the user.
		fmt.Fprintln(os.Stderr, "walkie: queue:", err)
		return err
	}
	var items []delivery.Routed
	for _, it := range queued {
		if want[it.ID] {
			items = append(items, it)
		}
	}
	return s.recordOrders(n, items)
}

// recordOrders keeps every ORDER, ORDER-VIA, STATUS and REACTION of a delivered batch, and the chat's
// one 💭 goes to the newest order (see orderbook.OrderBook.NewestThinking). Other kinds
// are not the user asking for anything, so they get nothing. An item already in the file is
// skipped, so a batch told twice records and reacts once. A record that cannot be written is
// an error and no 💭 goes out, so the watcher can warn and tell the item again.
func (s *server) recordOrders(n int, items []delivery.Routed) error {
	group := strings.TrimSpace(statedir.SessionFile(filepath.Join(s.dir, "sessions", strconv.Itoa(n)), "group"))
	if group == "" {
		return nil
	}
	s.orders.Mu.Lock()
	have := orderbook.ReadOrders(s.dir, n)
	known := map[string]bool{}
	for _, o := range have {
		known[o.ID] = true
	}
	// addByChat keeps the batch's new items per chat, in arrival order, so each chat gets
	// its own 💭 and start count. An item with no chat on record, from a queue written
	// before routing kept it, stays in the session group.
	var order []string
	byChat := map[string][]orderbook.OpenOrder{}
	record := func(it delivery.Routed, o orderbook.OpenOrder) {
		chat := strings.TrimSpace(it.Chat)
		if chat == "" {
			chat = group
		}
		o.Chat = chat
		if _, ok := byChat[chat]; !ok {
			order = append(order, chat)
		}
		byChat[chat] = append(byChat[chat], o)
	}
	for _, it := range items {
		if known[it.ID] {
			continue
		}
		switch {
		// A relayed order is the user's own. Its id and chat are the notice in this session's
		// group, so its marks and answer quote land where the user sees this session work.
		case it.Kind == "ORDER" || it.Kind == wire.KindOrderVia:
			record(it, orderbook.OpenOrder{ID: it.ID, Text: orderbook.QuoteText(it.Text)})
		case it.Kind == "REACTION" && it.Target != "":
			record(it, orderbook.OpenOrder{ID: it.ID, Kind: "reaction", Target: it.Target})
		// A "?" waits for an answer too, so the user must see the agent has it.
		case it.Kind == "STATUS":
			record(it, orderbook.OpenOrder{ID: it.ID, Kind: "status", Text: orderbook.QuoteText(it.Text)})
		default:
			continue
		}
		known[it.ID] = true
	}
	if len(order) == 0 {
		s.orders.Mu.Unlock()
		return nil
	}
	next := have
	var jobs []orderbook.ReactJob
	for _, chat := range order {
		add := byChat[chat]
		var j []orderbook.ReactJob
		next, j = s.orders.NewestThinking(chat, next, add, time.Now())
		jobs = append(jobs, j...)
	}
	err := orderbook.WriteOrders(s.dir, n, next)
	if err == nil {
		// Queued before the lock goes, so an agent send that moves the 💭 right after this
		// reaches the phone after it too. Queueing never waits.
		for _, j := range jobs {
			s.queueReaction(j)
		}
		// A new order owes the user one start report; a reaction asks for no new work. The
		// count goes to the session group, the chat the start gate reads, even when the order
		// arrived in the Announcement.
		counted := false
		for _, added := range byChat {
			for _, o := range added {
				if !o.IsOrder() || o.IsStatus() || counted {
					continue
				}
				counted = true
				if perr := orderbook.RecordProgressOrder(s.dir, group); perr != nil {
					fmt.Fprintln(os.Stderr, "walkie: progress:", perr)
				}
			}
		}
	}
	s.orders.Mu.Unlock()
	if err != nil {
		// No record means no answer could ever close a 💭, so none goes out.
		fmt.Fprintln(os.Stderr, "walkie: open orders:", err)
		return err
	}
	return nil
}

// react queues one reaction. It never waits: a full queue drops the reaction, since a missing
// emoji costs the user nothing they cannot see in the chat.
func (s *server) react(chat, target, emoji string) {
	s.queueReaction(orderbook.ReactJob{Chat: chat, Target: target, Emoji: emoji})
}

func (s *server) queueReaction(j orderbook.ReactJob) {
	s.orders.Once.Do(func() {
		s.orders.Jobs = make(chan orderbook.ReactJob, 256)
		s.orders.Dropped = map[string]bool{}
		go s.reactWorker()
	})
	select {
	case s.orders.Jobs <- j:
	default:
	}
}

// reactWorker sends reactions one at a time, in the order they were queued, so a 💭 held up
// behind a slow send still lands before the ✅ that follows it.
func (s *server) reactWorker() {
	for j := range s.orders.Jobs {
		// Wall time, so the hourly caps count the hours a machine slept (see limiter.Allow).
		now := time.Now().Round(0)
		if j.Emoji == orderbook.NoEmoji && s.orders.Dropped[j.Target] {
			delete(s.orders.Dropped, j.Target)
			continue
		}
		if !j.Move {
			recent := s.orders.Sent[:0]
			for _, t := range s.orders.Sent {
				if delivery.InWindow(now, t, time.Hour) {
					recent = append(recent, t)
				}
			}
			s.orders.Sent = recent
			// The caps follow the hourly send limit, so the owner sets one number for both.
			// Reactions skip the send limiter so they never cost an answer its slot, and this
			// cap keeps them from flooding WhatsApp instead.
			limit := s.orders.PerHour
			if j.Emoji == orderbook.ThinkingEmoji {
				// 💭 stops at half, counting every reaction of the hour. The rest stays free
				// for closing marks, so a busy hour loses a 💭 before it leaves one with no ✅.
				limit = s.orders.PerHour / 2
			}
			if len(recent) >= limit {
				if j.Emoji == orderbook.ThinkingEmoji {
					s.orders.Dropped[j.Target] = true
				}
				s.tellReactionCap(j.Chat, recent, limit, now)
				continue
			}
			s.orders.Sent = append(s.orders.Sent, now)
		}
		// Whatever goes on the message now replaces the 💭 the cap kept back.
		delete(s.orders.Dropped, j.Target)
		// Noted before the send, so an echo that comes back fast still finds it.
		id := s.wa.NewID()
		s.orders.NoteOwnReaction(id, now)
		ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
		s.mu.Lock()
		err := s.wa.SendReaction(ctx, j.Chat, j.Target, j.Emoji, id)
		s.mu.Unlock()
		cancel()
		if err != nil {
			fmt.Fprintln(os.Stderr, "walkie: reaction "+j.Emoji+" on "+j.Target+": "+brief.Line(err.Error()))
		}
	}
}

// tellReactionCap tells a group once an hour that its 💭 and ✅ stopped for the cap, so the user
// does not read a missing mark as an agent that stopped working. recent holds the reactions of
// the last hour, oldest first. limit is the cap that dropped the reaction. A reaction may go
// again once fewer than limit are left in the hour, so the time comes from the reaction that is
// limit places from the newest: when it turns an hour old, the count drops below the cap.
func (s *server) tellReactionCap(chat string, recent []time.Time, limit int, now time.Time) {
	if s.orders.Noticed == nil {
		s.orders.Noticed = map[string]time.Time{}
	}
	if last, ok := s.orders.Noticed[chat]; ok && delivery.InWindow(now, last, time.Hour) {
		return
	}
	s.orders.Noticed[chat] = now
	back := now
	if limit > 0 && len(recent) >= limit {
		back = recent[len(recent)-limit].Add(time.Hour)
	}
	s.queueNotice(chat, "*walkie:* reactions are paused for the hourly cap; 💭 and ✅ come back about "+back.Format("15:04")+".", now)
}

// queueNotice puts one of walkie's own notices in the outbox, so it takes a slot like any send
// and never jumps the queue. It closes no order and moves no 💭. Its id is listed for the
// session first, so its echo never comes back as an order.
func (s *server) queueNotice(chat, text string, now time.Time) {
	if err := s.queueOwnText(chat, text, nil, now); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: notice:", err)
	}
}

// queueOwnText is queueNotice for a caller that must know when the text could not be queued.
// parts go with the text and are there again when the outbox sends it.
func (s *server) queueOwnText(chat, text string, parts map[string]string, now time.Time) error {
	return s.queueOwn(wire.Request{Cmd: "send", To: chat, Text: text, Parts: parts}, now)
}

// queueOwn is queueOwnText for a send that carries more, like a push.
func (s *server) queueOwn(r wire.Request, now time.Time) error {
	id := s.wa.NewID()
	if n := delivery.SessionOfChat(delivery.ReadSessions(s.dir, now), r.To); n != 0 {
		if err := delivery.RegisterSent(filepath.Join(s.dir, "sessions", strconv.Itoa(n)), id); err != nil {
			return fmt.Errorf("cannot register message: %w", err)
		}
	}
	if _, err := s.out.Add(delivery.OutboxItem{ID: id, Kind: delivery.OutboxText, Req: r, Queued: now}); err != nil {
		return fmt.Errorf("cannot queue: %w", err)
	}
	s.wakeOutbox()
	return nil
}

// warnEmoji ends an item no agent message answers, so it goes on the user's own message.
const warnEmoji = "⚠️"

// closeOrders ends the given orders of session n where each one stands: ⚠️ on the user's own
// message, ✅ and ❓ on the message that holds the item's 💭.
func (s *server) closeOrders(n int, emoji string, done []orderbook.OpenOrder) {
	s.closeOrdersAt(n, emoji, done, "", "")
}

// closeOrdersAt ends the given orders of session n: each leaves the file. With at set, the
// answer that ends them is that message: every old 💭 comes off and emoji goes once on at.
// Only those orders go, so one acked while the answer was on its way stays open for the next
// one. A message that an item still open uses for its 💭 is never touched, so that item keeps
// showing the agent holds it. The one exception is ⚠️ on a parked item's own message: an item
// still open that pointed its 💭 there, or reacted on it, gets orderbook.NoMark in the same write.
func (s *server) closeOrdersAt(n int, emoji string, done []orderbook.OpenOrder, at, chat string) {
	// Nothing to end: leave the file alone rather than write an empty one.
	if len(done) == 0 {
		return
	}
	gone := map[string]bool{}
	for _, o := range done {
		gone[o.ID] = true
	}
	// A parked item's ⚠️ covers its own message, so no 💭 removal needs to go there first.
	parked := map[string]bool{}
	if at == "" && emoji == warnEmoji {
		for _, o := range done {
			parked[o.Chat+" "+o.Message()] = true
		}
	}
	inUse := map[string]bool{}
	s.orders.Mu.Lock()
	var keep []orderbook.OpenOrder
	for _, o := range orderbook.ReadOrders(s.dir, n) {
		if gone[o.ID] {
			continue
		}
		// An item still open whose 💭 sat on a parked message, or that reacted on one, now
		// has its 💭 nowhere. Its own message never held one either, so it gets orderbook.NoMark.
		if parked[o.Chat+" "+o.MarkMsg()] || parked[o.Chat+" "+o.Message()] {
			o.Mark = orderbook.NoMark
		}
		keep = append(keep, o)
		inUse[o.Chat+" "+o.MarkMsg()] = true
	}
	err := orderbook.WriteOrders(s.dir, n, keep)
	s.orders.Mu.Unlock()
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: open orders:", err)
	}
	seen := map[string]bool{}
	put := func(chat, target, e string) {
		if key := chat + " " + target; target != orderbook.NoMark && !inUse[key] && !seen[key] {
			seen[key] = true
			s.react(chat, target, e)
		}
	}
	for _, o := range done {
		switch {
		case at != "":
			put(o.Chat, o.MarkMsg(), orderbook.NoEmoji)
		case emoji == warnEmoji:
			if o.MarkMsg() != o.Message() && !parked[o.Chat+" "+o.MarkMsg()] {
				put(o.Chat, o.MarkMsg(), orderbook.NoEmoji)
			}
			// A park must show, even on a message that holds the 💭 of items still open:
			// otherwise the user never learns the reply was parked.
			if key := o.Chat + " " + o.Message(); !seen[key] {
				seen[key] = true
				s.react(o.Chat, o.Message(), emoji)
			}
		default:
			put(o.Chat, o.MarkMsg(), emoji)
		}
	}
	if at != "" {
		// The answer is one message in chat, so its ✅ or ❓ goes there once whatever chat each
		// order came from; their 💭 came off in their own chats above.
		put(chat, at, emoji)
	}
}

// moveThinking puts the 💭 of every open item of session n in chat on newID, the agent's
// latest message there, and takes it off each message that held it. Held items of chat move
// too: they keep their 💭 until the turn ends. A full move budget skips the move, so the 💭
// stays where it is and every mark still matches what the phone shows.
func (s *server) moveThinking(n int, chat, newID string) {
	s.orders.Mu.Lock()
	var old []string
	seen := map[string]bool{}
	count := 0
	move := func(o *orderbook.OpenOrder) {
		if o.Chat != chat {
			return
		}
		count++
		if m := o.MarkMsg(); m != orderbook.NoMark && !seen[m] {
			seen[m] = true
			old = append(old, m)
		}
		o.Mark = newID
	}
	var moved []orderbook.OpenOrder
	for _, o := range orderbook.ReadOrders(s.dir, n) {
		move(&o)
		moved = append(moved, o)
	}
	held := orderbook.ReadHeld(s.dir, n)
	for i := range held {
		move(&held[i].OpenOrder)
	}
	if count == 0 || !s.orders.TakeMoves(time.Now(), len(old)+1) {
		s.orders.Mu.Unlock()
		return
	}
	err := orderbook.WriteOrders(s.dir, n, moved)
	if err == nil && len(held) > 0 {
		err = orderbook.WriteHeld(s.dir, n, held)
	}
	if err == nil {
		// Queued before the lock goes, so a new order recorded right after this reaches the
		// phone after it too. Queueing never waits.
		for _, m := range old {
			s.queueReaction(orderbook.ReactJob{Chat: chat, Target: m, Emoji: orderbook.NoEmoji, Move: true})
		}
		s.queueReaction(orderbook.ReactJob{Chat: chat, Target: newID, Emoji: orderbook.ThinkingEmoji, Move: true})
	}
	s.orders.Mu.Unlock()
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: open orders:", err)
	}
}

// answerStatus ends every open "?" of session n in chat once the agent's message there, id,
// went out: that message is the status the user asked for. The "?" gets ✅. The 💭 already
// moved to id; when no open item is left to hold it there, it comes off, since nothing would
// ever take it off later.
func (s *server) answerStatus(n int, chat, id string) {
	s.orders.Mu.Lock()
	var kept, answered []orderbook.OpenOrder
	for _, o := range orderbook.ReadOrders(s.dir, n) {
		if o.IsStatus() && o.Chat == chat {
			answered = append(answered, o)
			continue
		}
		kept = append(kept, o)
	}
	if len(answered) == 0 {
		s.orders.Mu.Unlock()
		return
	}
	err := orderbook.WriteOrders(s.dir, n, kept)
	if err == nil {
		for _, o := range answered {
			s.queueReaction(orderbook.ReactJob{Chat: chat, Target: o.Message(), Emoji: "✅"})
		}
		held := false
		for _, o := range kept {
			held = held || (o.Chat == chat && o.MarkMsg() == id)
		}
		if !held {
			s.queueReaction(orderbook.ReactJob{Chat: chat, Target: id, Emoji: orderbook.NoEmoji, Move: true})
		}
	}
	s.orders.Mu.Unlock()
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: open orders:", err)
	}
}

// selfJID is the linked account in the phone number form a quote names as the sender.
func (s *server) selfJID() string {
	user, _ := s.wa.Self()
	if u, _, ok := userOf(user); ok {
		return u + "@s.whatsapp.net"
	}
	return ""
}

// settleReactions closes the open reactions of session n with ✅ and leaves its orders open.
// It is for a reaction that needs no answer, so nothing else closes its 💭.
func (s *server) settleReactions(n int) {
	var done []orderbook.OpenOrder
	for _, o := range s.orders.Open(s.dir, n) {
		if !o.IsOrder() {
			done = append(done, o)
		}
	}
	s.closeOrders(n, "✅", done)
}

// dropOrder ends one order of session n with ⚠️, when a watcher parked it.
func (s *server) dropOrder(n int, id string) {
	for _, o := range s.orders.Open(s.dir, n) {
		if o.ID == id {
			s.closeOrders(n, warnEmoji, []orderbook.OpenOrder{o})
			return
		}
	}
}
