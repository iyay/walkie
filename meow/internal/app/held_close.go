package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"walkie/internal/brief"
	"walkie/internal/daemonapi"
	"walkie/internal/orderbook"
	"walkie/internal/peers"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// turnSessionMax bounds the conversation id a Stop hook sends. Claude Code's ids are 36
// characters; anything far longer is not one.
const turnSessionMax = 200

// holdsDone says whether a --done answer of session n keeps the 💭 of what it closes until the
// turn really ends. Only Claude Code tells walkie when a turn ends, and only a turn end
// reported from the harness process running now proves its Stop hook runs. Without that proof
// the 💭 could stay forever, so the answer closes at once, as it always did.
func holdsDone(dir string, r wire.Request, n int, closing []orderbook.OpenOrder) bool {
	if r.Cmd != "send" || r.Parts["close"] != "done" || n == 0 || len(closing) == 0 {
		return false
	}
	d := statedir.SessionDir(dir, n)
	if strings.TrimSpace(statedir.SessionFile(d, "harness")) != "Claude Code" {
		return false
	}
	rec, ok := orderbook.ReadTurnEnd(dir, n)
	return ok && rec.SessionID == strings.TrimSpace(statedir.SessionFile(d, "harness-id")) &&
		rec.HarnessPID == strings.TrimSpace(statedir.SessionFile(d, "harness-pid"))
}

// withHeld tells walkie send that the answer went out but its items close when the turn ends,
// so it does not mark the session done yet.
func withHeld(resp daemonapi.Response, hold bool) daemonapi.Response {
	if !hold || !resp.OK {
		return resp
	}
	return peers.WithPart(resp, "held", "1")
}

// holdAnswer moves the items a --done answer closed out of open-orders into the held list.
// Items in the answer's chat move their 💭 onto the answer when moveMarks says it surely went
// out. Every other 💭 stays where it is, so no open item and no other chat loses its mark.
func (s *server) holdAnswer(n int, closing []orderbook.OpenOrder, at, chat string, moveMarks bool) {
	gone := map[string]bool{}
	for _, o := range closing {
		gone[o.ID] = true
	}
	s.orders.Mu.Lock()
	inUse := map[string]bool{}
	var keep []orderbook.OpenOrder
	for _, o := range orderbook.ReadOrders(s.dir, n) {
		if !gone[o.ID] {
			keep = append(keep, o)
			inUse[o.Chat+" "+o.MarkMsg()] = true
		}
	}
	held := orderbook.ReadHeld(s.dir, n)
	var old []string
	seen := map[string]bool{}
	moved := false
	for _, o := range closing {
		if moveMarks && o.Chat == chat {
			moved = true
			if m := o.MarkMsg(); m != orderbook.NoMark && !inUse[chat+" "+m] && !seen[m] {
				seen[m] = true
				old = append(old, m)
			}
			o.Mark = at
		}
		held = append(held, orderbook.HeldItem{OpenOrder: o, Answer: at, AnswerChat: chat})
	}
	// The held list goes first: if the second write fails, an item is in both files and still
	// gets a mark, instead of being in neither.
	err := orderbook.WriteHeld(s.dir, n, held)
	if err == nil {
		err = orderbook.WriteOrders(s.dir, n, keep)
	}
	s.orders.Mu.Unlock()
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: held orders:", err)
		return
	}
	for _, m := range old {
		s.react(chat, m, orderbook.NoEmoji)
	}
	if moved {
		s.react(chat, at, orderbook.ThinkingEmoji)
	}
}

// closeHeld ends every held item of session n with emoji: ✅ when the turn really ended or the
// conversation ends for good, ⚠️ when the turn failed. The emoji goes where each 💭 is now. A
// message that an open item still uses for its 💭 keeps it, and the emoji goes on the held
// answer instead. It returns how many items it ended.
func (s *server) closeHeld(n int, emoji string) int {
	s.orders.Mu.Lock()
	held := orderbook.ReadHeld(s.dir, n)
	inUse := map[string]bool{}
	for _, o := range orderbook.ReadOrders(s.dir, n) {
		inUse[o.Chat+" "+o.MarkMsg()] = true
	}
	var err error
	if len(held) > 0 {
		err = orderbook.WriteHeld(s.dir, n, nil)
	}
	s.orders.Mu.Unlock()
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: held orders:", err)
		return 0
	}
	seen := map[string]bool{}
	put := func(chat, target string) {
		key := chat + " " + target
		if target != orderbook.NoMark && !inUse[key] && !seen[key] {
			seen[key] = true
			s.react(chat, target, emoji)
		}
	}
	for _, h := range held {
		if inUse[h.Chat+" "+h.MarkMsg()] {
			put(h.AnswerChat, h.Answer)
		} else {
			put(h.Chat, h.MarkMsg())
		}
	}
	return len(held)
}

// endHeld gives session n's held items their ✅ because the session ends for good, so no turn
// end will come for them. walkie close, exit and prune ask for it before the folder goes. Any
// local caller may ask: at worst the user's own answered items get their ✅ a little early.
func (s *server) endHeld(r wire.Request) daemonapi.Response {
	n, err := strconv.Atoi(r.To)
	if err != nil || !statedir.SessionNumber.MatchString(r.To) {
		return daemonapi.Fail("endheld needs a session number")
	}
	s.closeHeld(n, "✅")
	return daemonapi.Response{OK: true}
}

// endTurn records that session n's turn really ended, then gives its held items their ✅.
// Only the session's own harness may say so: walkie's Stop hook runs inside that harness.
func (s *server) endTurn(r wire.Request) daemonapi.Response {
	n, err := strconv.Atoi(r.To)
	if err != nil || !statedir.SessionNumber.MatchString(r.To) {
		return daemonapi.Fail("turnend needs a session number")
	}
	if from, err := peers.PeerSender(s.dir, r.CallerPID, r.To); err != nil || from != n {
		return daemonapi.Fail("only session #" + r.To + "'s own harness may end its turn")
	}
	id := r.Parts["session"]
	if id == "" || len(id) > turnSessionMax || strings.ContainsFunc(id, unicode.IsControl) {
		return daemonapi.Fail("turnend needs the harness's conversation id")
	}
	d := statedir.SessionDir(s.dir, n)
	rec := orderbook.TurnEnd{SessionID: id, HarnessPID: strings.TrimSpace(statedir.SessionFile(d, "harness-pid")), At: time.Now()}
	if err := orderbook.WriteTurnEnd(s.dir, n, rec); err != nil {
		return daemonapi.Fail("cannot save the turn end: " + brief.Line(err.Error()))
	}
	// The session shows done only when this turn end closed something; a quiet session keeps
	// whatever mark it has, such as the 💤 of a new group.
	if s.closeHeld(n, "✅") > 0 {
		if err := statedir.WriteFile(filepath.Join(d, "status-mark"), "✅"); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: status mark:", err)
		}
	}
	return daemonapi.Response{OK: true}
}
