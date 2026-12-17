package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/outbound"
	"walkie/internal/statedir"
	"walkie/internal/watching"
	"walkie/internal/wire"
)

// reactionsSoon waits until the fake holds want reactions. The reaction worker runs on its
// own goroutine, so a test reads its result once it has caught up.
func reactionsSoon(t *testing.T, wa *fakeWA, want int) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		wa.mu.Lock()
		got := slices.Clone(wa.reactions)
		wa.mu.Unlock()
		if len(got) >= want || time.Now().After(deadline) {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// ackBatch hands session 1 everything queued and acks it, the way a watcher does.
func ackBatch(t *testing.T, sock string) []delivery.Routed {
	t.Helper()
	c, r := waitConn(t, sock, "wait", 1)
	got := nextLine(t, c, r)
	json.NewEncoder(c).Encode(wire.Request{Cmd: "ack"})
	if ack := nextLine(t, c, r); !ack.OK {
		t.Fatalf("ack %+v", ack)
	}
	return got.Items
}

// delivered is the request a watcher sends once it has the batch in the agent's hands.
func delivered(to string, ids ...string) wire.Request {
	return wire.Request{Cmd: "delivered", To: to, Parts: map[string]string{"ids": strings.Join(ids, ",")}}
}

func TestDeliveredRecordsOrdersAndReactsThinkingBeforeTheAck(t *testing.T) {
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	sock := serveTest(t, s, dir)
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "O1", Text: "fix the build"})
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "O2", Text: "then deploy"})
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "S1", Text: "?"})
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "F1", Text: "forwarded note", Forwarded: true})

	if got := s.handle(delivered("1", "O1", "O2", "S1", "F1")); !got.OK {
		t.Fatalf("delivered %+v", got)
	}
	got := reactionsSoon(t, wa, 1)
	open := s.orders.Open(s.dir, 1)
	// The "?" waits for an answer too, so it is kept and, as the newest, holds the 💭. The
	// forwarded note asks for nothing.
	if len(open) != 3 || open[0].ID != "O1" || open[0].Chat != group || open[0].Text != "fix the build" || open[1].ID != "O2" || open[2].ID != "S1" || !open[2].IsStatus() {
		t.Fatalf("open orders %+v, want O1, O2 and the status S1", open)
	}
	if !slices.Equal(got, []string{group + " S1 💭"}) {
		t.Fatalf("reactions %q, want one 💭, on the newest message", got)
	}

	// The ack ends the wait and adds nothing: no new record and no second 💭.
	if items := ackBatch(t, sock); len(items) != 4 {
		t.Fatalf("items %+v", items)
	}
	time.Sleep(50 * time.Millisecond)
	wa.mu.Lock()
	got = slices.Clone(wa.reactions)
	wa.mu.Unlock()
	if len(got) != 1 || len(s.orders.Open(s.dir, 1)) != 3 {
		t.Fatalf("after ack: reactions %q, open %+v", got, s.orders.Open(s.dir, 1))
	}
	// A new server on the same folder, like a daemon restart, still knows the orders.
	again := newServer(dir, "62800000001", wa, delivery.NewLimiter(60, 10, 60))
	if open := again.orders.Open(again.dir, 1); len(open) != 3 {
		t.Fatalf("after restart %+v", open)
	}
}

func TestAckAloneRecordsNothing(t *testing.T) {
	s, wa, dir := newTestServer(t)
	liveSession(t, dir, 1, ownGroup(t, s))
	sock := serveTest(t, s, dir)
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "O1", Text: "fix the build"})

	ackBatch(t, sock)
	time.Sleep(50 * time.Millisecond)
	if open := s.orders.Open(s.dir, 1); len(open) != 0 {
		t.Fatalf("open %+v, want none: only delivered records", open)
	}
	if got := reactionsSoon(t, wa, 0); len(got) != 0 {
		t.Fatalf("reactions %q", got)
	}
}

func TestDeliveredTwiceRecordsAndReactsOnce(t *testing.T) {
	s, wa, dir := newTestServer(t)
	liveSession(t, dir, 1, ownGroup(t, s))
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "O1", Text: "fix the build"})
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "O2", Text: "then deploy"})

	s.handle(delivered("1", "O1"))
	// O1 is already in the file; only O2 is new.
	s.handle(delivered("1", "O1", "O2"))
	s.handle(delivered("1", "O2"))
	reactionsSoon(t, wa, 3)
	time.Sleep(50 * time.Millisecond)
	wa.mu.Lock()
	got := slices.Clone(wa.reactions)
	wa.mu.Unlock()
	// O2 takes the 💭 over from O1 once; the batches told again add nothing.
	want := []string{firstGroup + " O1 💭", firstGroup + " O1 ", firstGroup + " O2 💭"}
	if !slices.Equal(got, want) || len(s.orders.Open(s.dir, 1)) != 2 {
		t.Fatalf("reactions %q, open %+v, want %q and two open", got, s.orders.Open(s.dir, 1), want)
	}
}

func TestDeliveredWithUnknownIDOrBadSessionChangesNothing(t *testing.T) {
	s, wa, dir := newTestServer(t)
	liveSession(t, dir, 1, ownGroup(t, s))
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "O1", Text: "fix the build"})

	for _, r := range []wire.Request{
		delivered("1", "NOPE"),
		delivered("1", ""),
		delivered("7", "O1"),
		delivered("../1", "O1"),
		delivered("", "O1"),
		{Cmd: "delivered", To: "1"},
	} {
		got := s.handle(r)
		// A bad number is refused; an id nobody has is a quiet no-op.
		if bad := !statedir.SessionNumber.MatchString(r.To); got.OK == bad {
			t.Fatalf("%+v: %+v", r, got)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if open := s.orders.Open(s.dir, 1); len(open) != 0 {
		t.Fatalf("open %+v", open)
	}
	if got := reactionsSoon(t, wa, 0); len(got) != 0 {
		t.Fatalf("reactions %q", got)
	}
}

func TestRecordOrdersQuotesMediaByCaptionOrTagWord(t *testing.T) {
	s, _, dir := newTestServer(t)
	liveSession(t, dir, 1, ownGroup(t, s))
	long := strings.Repeat("é", 250)
	s.recordOrders(1, []delivery.Routed{
		{Kind: "ORDER", ID: "A", Text: "[image /x/a.jpg] look at this"},
		{Kind: "ORDER", ID: "B", Text: "[voice /x/b.opus]"},
		{Kind: "ORDER", ID: "C", Text: "[document /x/c.pdf]"},
		{Kind: "ORDER", ID: "D", Text: long},
		{Kind: "PEER", ID: "E", Text: "from another agent"},
		{Kind: "REACTION", ID: "F", Text: "👍", Target: "X"},
		{Kind: "STATUS", ID: "G", Text: "?"},
		{Kind: "REFERENCE", ID: "H", Text: "forwarded"},
	})
	var got []string
	for _, o := range s.orders.Open(s.dir, 1) {
		got = append(got, o.ID+"="+o.Text)
	}
	want := []string{"A=look at this", "B=voice note", "C=file", "D=" + string([]rune(long)[:200]), "F=", "G=?"}
	if !slices.Equal(got, want) {
		t.Fatalf("open orders %q\nwant %q", got, want)
	}
}

// A "?" asks for status. The user must see the agent has it, so it takes the 💭 like an order,
// also when an order is already open.
func TestStatusQuestionTakesTheThinkingMark(t *testing.T) {
	for _, before := range [][]delivery.Routed{nil, {{Kind: "ORDER", ID: "O1", Text: "go"}}} {
		s, wa, dir := newTestServer(t)
		group := ownGroup(t, s)
		liveSession(t, dir, 1, group)
		if before != nil {
			s.recordOrders(1, before)
		}
		if err := s.recordOrders(1, []delivery.Routed{{Kind: "STATUS", ID: "Q1", Text: "?"}}); err != nil {
			t.Fatal(err)
		}
		var kind string
		for _, o := range s.orders.Open(s.dir, 1) {
			if o.ID == "Q1" {
				kind = o.Kind
			}
		}
		if kind != "status" {
			t.Fatalf("with %d open before: status kind %q, want status", len(before), kind)
		}
		want := group + " Q1 💭"
		deadline := time.Now().Add(2 * time.Second)
		for !slices.Contains(reactionsNow(wa), want) {
			if time.Now().After(deadline) {
				t.Fatalf("with %d open before: no 💭 on the ?: %q", len(before), reactionsNow(wa))
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestReactionsSkipTheSendLimiterAndStopAtTheirOwnCap(t *testing.T) {
	s, wa, dir := newTestServer(t)
	// The reaction cap is the hourly send limit, so 10 an hour stops reactions at 10.
	const perHour = 10
	s.limit = delivery.NewLimiter(perHour, 1, 60)
	s.orders.PerHour = perHour
	liveSession(t, dir, 1, ownGroup(t, s))
	for i := 0; i < perHour+5; i++ {
		s.react("g@g.us", "T", "✅")
	}
	reactionsSoon(t, wa, perHour)
	time.Sleep(50 * time.Millisecond)
	wa.mu.Lock()
	got := slices.Clone(wa.reactions)
	wa.mu.Unlock()
	if len(got) != perHour {
		t.Fatalf("%d reactions went out, want the cap %d", len(got), perHour)
	}
	// The one send this minute allows is still free: reactions took no slot.
	if ok, _ := s.limit.Allow(time.Now(), "g@g.us"); !ok {
		t.Fatal("reactions spent a send limiter slot")
	}
}

func TestReactionsLeaveInTheOrderTheyWereQueued(t *testing.T) {
	s, wa, _ := newTestServer(t)
	// A slow send holds the lock, so both reactions queue up behind it.
	s.mu.Lock()
	s.react("g@g.us", "O1", "💭")
	s.react("g@g.us", "O1", "✅")
	time.Sleep(20 * time.Millisecond)
	s.mu.Unlock()
	got := reactionsSoon(t, wa, 2)
	if !slices.Equal(got, []string{"g@g.us O1 💭", "g@g.us O1 ✅"}) {
		t.Fatalf("reactions %q, want the hourglass first", got)
	}
}

func TestFailedReactionKeepsTheRecordAndTheAck(t *testing.T) {
	s, wa, dir := newTestServer(t)
	wa.reactErr = errors.New("refused")
	liveSession(t, dir, 1, ownGroup(t, s))
	sock := serveTest(t, s, dir)
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "O1", Text: "go"})
	s.handle(delivered("1", "O1"))
	ackBatch(t, sock)
	reactionsSoon(t, wa, 1)
	if open := s.orders.Open(s.dir, 1); len(open) != 1 || open[0].ID != "O1" {
		t.Fatalf("open orders %+v", open)
	}
	if ids := queueIDs(t, dir, 1); ids != "" {
		t.Fatalf("queue still holds %q", ids)
	}
}

// openTwo gives session 1 two open orders, O1 then O2, each showing its own 💭, the way a
// full move budget leaves them. It writes the record straight, so no reaction goes out.
func openTwo(t *testing.T) (*server, *fakeWA, string, string) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	if err := orderbook.WriteOrders(s.dir, 1, []orderbook.OpenOrder{{ID: "O1", Chat: group, Text: "first"}, {ID: "O2", Chat: group, Text: "second"}}); err != nil {
		t.Fatal(err)
	}
	// A closing send only closes what the agent surely read, so both orders have a confirmed record.
	putDelivery(t, dir, 1, "O1", delivery.AdmissionConfirmed)
	putDelivery(t, dir, 1, "O2", delivery.AdmissionConfirmed)
	wa.sent = nil
	return s, wa, dir, group
}

// putDelivery writes the delivery record of one order of session n in the given state.
func putDelivery(t *testing.T, dir string, n int, id string, state delivery.Admission) {
	t.Helper()
	rec := delivery.Record{Session: n, Source: id, State: state}
	if err := delivery.NewStore(dir).Save(rec); err != nil {
		t.Fatal(err)
	}
}

// recordReadOrders records orders the way recordOrders does, and gives each a confirmed delivery
// record, as if the agent had read it. A closing send only closes entries it surely read.
func recordReadOrders(t *testing.T, s *server, n int, items []delivery.Routed) error {
	t.Helper()
	err := s.recordOrders(n, items)
	for _, it := range items {
		putDelivery(t, s.dir, n, it.ID, delivery.AdmissionConfirmed)
	}
	return err
}

// deliveryStates are the ways an open entry's record can say the agent may not have read it.
var deliveryStates = []struct {
	name  string
	setup func(t *testing.T, dir string)
}{
	{"uncertain", func(t *testing.T, dir string) { putDelivery(t, dir, 1, "O2", delivery.AdmissionUncertain) }},
	{"inflight", func(t *testing.T, dir string) { putDelivery(t, dir, 1, "O2", delivery.AdmissionInflight) }},
	{"refused", func(t *testing.T, dir string) { putDelivery(t, dir, 1, "O2", delivery.AdmissionRefused) }},
	{"parked", func(t *testing.T, dir string) {
		rec := delivery.Record{Session: 1, Source: "O2", State: delivery.AdmissionRefused, Parked: true}
		if err := delivery.NewStore(dir).Save(rec); err != nil {
			t.Fatal(err)
		}
	}},
	{"missing", func(t *testing.T, dir string) {
		os.Remove(delivery.NewStore(dir).DonePath(1, "O2"))
	}},
	{"unreadable", func(t *testing.T, dir string) {
		store := delivery.NewStore(dir)
		os.Remove(store.DonePath(1, "O2"))
		if err := os.MkdirAll(filepath.Dir(store.Path(1, "O2")), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(store.Path(1, "O2"), []byte("not json"), 0600); err != nil {
			t.Fatal(err)
		}
	}},
}

// A closing send ends only the orders whose record is confirmed. The newest of those is
// quoted, and the answer names the others as left open.
func TestClosingSendClosesAndQuotesOnlyConfirmedOrders(t *testing.T) {
	for _, state := range deliveryStates {
		for _, tc := range []struct{ part, emoji string }{{"done", "✅"}, {"ask", "❓"}} {
			t.Run(state.name+"/"+tc.part, func(t *testing.T) {
				s, wa, dir, group := openTwo(t)
				state.setup(t, dir)
				got := s.handle(wire.Request{Cmd: "send", To: group, Text: "answer", Parts: map[string]string{"close": tc.part}})
				if !got.OK {
					t.Fatalf("send %+v", got)
				}
				if len(wa.quotes) != 1 || wa.quotes[0].ID != "O1" {
					t.Fatalf("quotes %+v, want the confirmed order O1", wa.quotes)
				}
				if open := s.orders.Open(s.dir, 1); len(open) != 1 || open[0].ID != "O2" {
					t.Fatalf("open %+v, want only O2 left", open)
				}
				if got.Parts["closed"] != "1" || got.Parts["left"] != "O2" {
					t.Fatalf("parts %v, want closed 1 and left O2", got.Parts)
				}
				if r := reactionsSoon(t, wa, 1); !slices.Equal(r, []string{group + " O1 " + tc.emoji}) {
					t.Fatalf("reactions %q, want only O1 closed", r)
				}
			})
		}
	}
}

// An answer that waits in the outbox names the same orders: the confirmed one closes with it,
// the unread one stays open and shows no queued mark.
func TestQueuedClosingSendCarriesOnlyConfirmedOrders(t *testing.T) {
	s, _, dir, group := openTwo(t)
	deliveryStates[0].setup(t, dir)
	s.limit = delivery.NewLimiter(0, 0, 0)
	got := s.handle(wire.Request{Cmd: "send", To: group, Text: "answer", Parts: map[string]string{"close": "done"}})
	if !got.OK || got.Status != "queued" || got.Parts["closed"] != "1" || got.Parts["left"] != "O2" {
		t.Fatalf("send %+v, want queued, closed 1, left O2", got)
	}
	items, _ := s.out.Items(group)
	if len(items) != 1 || !slices.Equal(items[0].Closes, []string{"O1"}) {
		t.Fatalf("outbox %+v, want it to close only O1", items)
	}
	open := s.orders.Open(s.dir, 1)
	if len(open) != 2 || open[0].QueuedAnswer == "" || open[1].QueuedAnswer != "" {
		t.Fatalf("open %+v, want only O1 marked as answered", open)
	}
}

// The CLI line says which orders the send left open, and says nothing when it left none.
func TestClosingSendLineNamesTheOrdersLeftOpen(t *testing.T) {
	s, _, dir, _ := sendTestSession(t)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "read"}, {Kind: "ORDER", ID: "O2", Text: "unread"}})
	putDelivery(t, dir, 1, "O1", delivery.AdmissionConfirmed)
	putDelivery(t, dir, 1, "O2", delivery.AdmissionUncertain)
	code, out, errOut := runTestCLI(t, dir, "send", "1", "--done", "answer")
	if line := strings.TrimSpace(out); code != 0 || !strings.Contains(line, "; closed 1 order") || !strings.HasSuffix(line, "; left open: O2") {
		t.Fatalf("exit %d out %q (%q), want the left open suffix", code, out, errOut)
	}
	putDelivery(t, dir, 1, "O2", delivery.AdmissionConfirmed)
	_, out, _ = runTestCLI(t, dir, "send", "1", "--done", "second answer")
	if strings.Contains(out, "left open") || !strings.Contains(out, "; closed 1 order") {
		t.Fatalf("out %q, want a plain closed line", out)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 0 {
		t.Fatalf("open %+v, want none", open)
	}
}

func TestDoneQuotesNewestAndClosesAllOpen(t *testing.T) {
	for _, tc := range []struct{ part, emoji string }{{"done", "✅"}, {"ask", "❓"}} {
		s, wa, _, group := openTwo(t)
		got := s.handle(wire.Request{Cmd: "send", To: group, Text: "answer", Parts: map[string]string{"close": tc.part}})
		if !got.OK {
			t.Fatalf("%s: send %+v", tc.part, got)
		}
		if len(wa.quotes) != 1 || wa.quotes[0].ID != "O2" || wa.quotes[0].Text != "second" || wa.quotes[0].Sender != "62800000001@s.whatsapp.net" {
			t.Fatalf("%s: quotes %+v, want the newest order O2", tc.part, wa.quotes)
		}
		if open := s.orders.Open(s.dir, 1); len(open) != 0 {
			t.Fatalf("%s: still open %+v", tc.part, open)
		}
		want := []string{group + " O1 " + tc.emoji, group + " O2 " + tc.emoji}
		if r := reactionsSoon(t, wa, 2); !slices.Equal(r, want) {
			t.Fatalf("%s: reactions %q, want %q", tc.part, r, want)
		}
	}
}

func TestSendsThatEndNoOrderLeaveTheRecordAlone(t *testing.T) {
	s, wa, _, group := openTwo(t)
	// A plain send, like an ack or a status, is not an answer.
	if got := s.handle(wire.Request{Cmd: "send", To: group, Text: "on it"}); !got.OK || len(wa.quotes) != 0 {
		t.Fatalf("send %+v quotes %+v, want a plain send", got, wa.quotes)
	}
	// A send WhatsApp refuses for another reason goes out as NOT SENT and ends nothing.
	wa.quoteErr = errors.New("socket closed")
	got := s.handle(wire.Request{Cmd: "send", To: group, Text: "answer", Parts: map[string]string{"close": "done"}})
	if got.OK || !strings.HasPrefix(got.Error, "NOT SENT") {
		t.Fatalf("send %+v, want NOT SENT", got)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 2 {
		t.Fatalf("open %+v, want both orders still open", open)
	}
	time.Sleep(50 * time.Millisecond)
	if r := reactionsSoon(t, wa, 0); len(r) != 0 {
		t.Fatalf("reactions %q, want none", r)
	}
}

func TestDoneWithNoOpenOrderSendsAsToday(t *testing.T) {
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	if got := s.handle(wire.Request{Cmd: "send", To: group, Text: "answer", Parts: map[string]string{"close": "done"}}); !got.OK {
		t.Fatalf("send %+v", got)
	}
	if len(wa.quotes) != 0 || len(wa.ids) != 1 {
		t.Fatalf("quotes %+v ids %v, want one plain send", wa.quotes, wa.ids)
	}
}

func TestRefusedQuoteIsSentOnceWithoutIt(t *testing.T) {
	s, wa, _, group := openTwo(t)
	wa.quoteErr = &whatsmeow.IQError{Code: 400}
	got := s.handle(wire.Request{Cmd: "send", To: group, Text: "answer", Parts: map[string]string{"close": "done"}})
	if !got.OK {
		t.Fatalf("send %+v", got)
	}
	if len(wa.sent) != 1 || !strings.HasSuffix(wa.sent[0], " answer") {
		t.Fatalf("sent %q, want the answer once, without the quote", wa.sent)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 0 {
		t.Fatalf("still open %+v", open)
	}
}

func TestAnswerThatMayHaveGoneOutClosesItsOrders(t *testing.T) {
	s, wa, _, group := openTwo(t)
	old := sendBudget
	sendBudget = 0
	t.Cleanup(func() { sendBudget = old })
	wa.hang = true
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	got := s.handleCtx(ctx, wire.Request{Cmd: "send", To: group, Text: "answer", Parts: map[string]string{"close": "done"}})
	cancel()
	if got.ID == "" || !strings.Contains(got.Error, "may have gone out") {
		t.Fatalf("send %+v", got)
	}
	if len(wa.sent) != 1 {
		t.Fatalf("sent %q, want one try only", wa.sent)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 0 {
		t.Fatalf("still open %+v", open)
	}
}

func TestCloseKeepsAnOrderAckedWhileTheAnswerWasOnItsWay(t *testing.T) {
	s, _, _, _ := openTwo(t)
	answered := s.orders.Open(s.dir, 1)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O3", Text: "late"}})
	s.closeOrders(1, "✅", answered)
	if open := s.orders.Open(s.dir, 1); len(open) != 1 || open[0].ID != "O3" {
		t.Fatalf("open %+v, want only the late order", open)
	}
}

func TestSendDoneAndAskTellTheDaemonToCloseOrders(t *testing.T) {
	s, wa, dir, _ := sendTestSession(t)
	for _, flag := range []string{"--done", "--ask"} {
		recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O" + flag, Text: "go"}})
		if code, out, errOut := runTestCLI(t, dir, "send", "1", flag, "answer"); code != 0 {
			t.Fatalf("send %s: exit %d (%q %q)", flag, code, out, errOut)
		}
		if open := s.orders.Open(s.dir, 1); len(open) != 0 {
			t.Fatalf("send %s left %+v open", flag, open)
		}
	}
	if len(wa.quotes) != 2 {
		t.Fatalf("quotes %+v, want one per answer", wa.quotes)
	}
}

func TestDoneWithAFilePutsTheQuoteOnTheText(t *testing.T) {
	s, wa, dir, _ := sendTestSession(t)
	doc := filepath.Join(dir, "note.md")
	os.WriteFile(doc, []byte("x"), 0o600)
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "send the note"}})
	if code, out, errOut := runTestCLI(t, dir, "send", "1", "--done", "--doc", doc, "here it is"); code != 0 {
		t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
	}
	if len(wa.quotes) != 1 || wa.quotes[0].ID != "O1" || len(wa.sent) != 2 || !strings.HasPrefix(wa.sent[1], "doc ") {
		t.Fatalf("quotes %+v sent %q, want the quoted text, then the file", wa.quotes, wa.sent)
	}
}

func TestHarnessNoticeTurnsOpenOrdersToWarning(t *testing.T) {
	r := newCheckRig(t)
	wa := &fakeWA{user: "62800000001@s.whatsapp.net"}
	r.s.wa = wa
	group := strings.TrimSpace(statedir.SessionFile(r.sd, "group"))
	r.s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "go"}})
	r.failAt(checkBase.Add(-2*time.Minute), false)
	r.s.checkHarnesses(checkBase)
	if open := r.s.orders.Open(r.s.dir, 1); len(open) != 0 {
		t.Fatalf("still open %+v", open)
	}
	want := []string{group + " O1 💭", group + " O1 ⚠️"}
	if got := reactionsSoon(t, wa, 2); !slices.Equal(got, want) {
		t.Fatalf("reactions %q, want %q", got, want)
	}
}

func TestParkedOrderTurnsWarningAndLeavesRecord(t *testing.T) {
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	serveTest(t, s, dir)
	recordReadOrders(t, s, 1, []delivery.Routed{
		{Kind: "ORDER", ID: "U1", Text: "maybe there"},
		{Kind: "ORDER", ID: "R1", Text: "refused"},
		{Kind: "ORDER", ID: "K1", Text: "kept"},
	})
	// One 💭 for the batch, on its newest order K1.
	reactionsSoon(t, wa, 1)
	var out strings.Builder
	c := &cli{Env: clienv.Env{Dir: dir, Out: &out, Err: &out}}
	quiet := watching.DetachSeams{Notify: func(int, string, bool) {}}
	watching.NoticeParked(&c.Env, 1, "Codex", watching.ParkedNow{Uncertain: []string{"U1"}, Refused: []watching.WatchRefusal{{ID: "R1", Reason: "busy"}}}, quiet)
	if open := s.orders.Open(s.dir, 1); len(open) != 1 || open[0].ID != "K1" {
		t.Fatalf("open %+v, want only the order nobody parked", open)
	}
	got := quietReactions(t, wa, 3)
	if len(got) != 3 || !slices.Contains(got, group+" U1 ⚠️") || !slices.Contains(got, group+" R1 ⚠️") || slices.Contains(got, group+" K1 ⚠️") || slices.Contains(got, group+" K1 ") {
		t.Fatalf("reactions %q", got)
	}
	// A later answer neither quotes nor closes a parked order.
	s.handle(wire.Request{Cmd: "send", To: group, Text: "answer", Parts: map[string]string{"close": "done"}})
	if len(wa.quotes) != 1 || wa.quotes[0].ID != "K1" {
		t.Fatalf("quotes %+v, want K1 only", wa.quotes)
	}
}

func TestOrderDropOfUnknownSessionOrIDChangesNothing(t *testing.T) {
	s, wa, _, _ := openTwo(t)
	for _, r := range []wire.Request{
		{Cmd: "orderdrop", To: "1", Text: "NOPE"},
		{Cmd: "orderdrop", To: "7", Text: "O1"},
		{Cmd: "orderdrop", To: "../1", Text: "O1"},
	} {
		if got := s.handle(r); !got.OK && r.To != "../1" {
			t.Fatalf("%+v: %+v", r, got)
		}
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 2 {
		t.Fatalf("open %+v", open)
	}
	time.Sleep(50 * time.Millisecond)
	if got := reactionsSoon(t, wa, 0); len(got) != 0 {
		t.Fatalf("reactions %q", got)
	}
}

// Only an answer the agent sends with --done or --ask ends an order. walkie's own notices and
// the permission prompt also ask loud, but the agent is still at work on the order.
func TestSendsThatAreNotAnAnswerLeaveOrdersOpen(t *testing.T) {
	s, wa, dir, _ := sendTestSession(t)
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "K1", Text: "still working"}})
	c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
	if !watching.SendNotice(&c.Env, 1, "WATCHER PARKED: a reply", true) {
		t.Fatal("the watcher notice did not go out")
	}
	if code := outbound.SendOpt(&c.Env, context.Background(), outbound.SendOptions{N: 1, Ask: true, KeepThinking: true, Text: "Allow Bash?"}); code != 0 {
		t.Fatalf("the permission prompt did not go out: exit %d", code)
	}
	if code, out, errOut := runTestCLI(t, dir, "send", "1", "--ask", "--keep-thinking", "Allow Bash?"); code != 0 {
		t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 1 || open[0].ID != "K1" {
		t.Fatalf("open %+v, want K1 still open", open)
	}
	if len(wa.quotes) != 0 {
		t.Fatalf("quotes %+v, want none", wa.quotes)
	}
	// The real answer still quotes and closes it.
	if code, out, errOut := runTestCLI(t, dir, "send", "1", "--done", "fixed"); code != 0 {
		t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
	}
	if len(wa.quotes) != 1 || wa.quotes[0].ID != "K1" || len(s.orders.Open(s.dir, 1)) != 0 {
		t.Fatalf("quotes %+v open %+v, want the answer to close K1", wa.quotes, s.orders.Open(s.dir, 1))
	}
}

// A "?" is answered by the agent's next message in its chat. That message gets the 💭 of the
// open orders as before, the "?" gets ✅, and only the status leaves the record.
func TestPlainAgentSendAnswersTheStatusQuestion(t *testing.T) {
	s, wa, dir, group := sendTestSession(t)
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "K1", Text: "still working"}, {Kind: "STATUS", ID: "S1", Text: "?"}})
	if code, out, errOut := runTestCLI(t, dir, "send", "1", "Lagi jalanin test."); code != 0 {
		t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 1 || open[0].ID != "K1" {
		t.Fatalf("open %+v, want K1 only", open)
	}
	want := group + " S1 ✅"
	deadline := time.Now().Add(2 * time.Second)
	for !slices.Contains(reactionsNow(wa), want) {
		if time.Now().After(deadline) {
			t.Fatalf("reactions %q, want %q", reactionsNow(wa), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(wa.quotes) != 0 {
		t.Fatalf("quotes %+v: a status answer quotes nothing", wa.quotes)
	}
}

// A send that does not go out answers nothing, so the 💭 stays on the "?".
func TestFailedSendLeavesTheStatusQuestionOpen(t *testing.T) {
	s, wa, dir, _ := sendTestSession(t)
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "STATUS", ID: "S1", Text: "?"}})
	wa.mu.Lock()
	wa.sendErr = errors.New("socket closed")
	wa.mu.Unlock()
	if code, _, _ := runTestCLI(t, dir, "send", "1", "status"); code == 0 {
		t.Fatal("send went out, want NOT SENT")
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 1 || open[0].ID != "S1" {
		t.Fatalf("open %+v, want the status still open", open)
	}
}

// A "?" with nothing else open: its answer must not keep a 💭, since no item is left to explain it.
func TestLoneStatusAnswerLeavesNoThinkingMark(t *testing.T) {
	s, wa, dir, group := sendTestSession(t)
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "STATUS", ID: "S1", Text: "?"}})
	if code, out, errOut := runTestCLI(t, dir, "send", "1", "Lagi idle."); code != 0 {
		t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
	}
	want := group + " S1 ✅"
	deadline := time.Now().Add(2 * time.Second)
	for !slices.Contains(reactionsNow(wa), want) {
		if time.Now().After(deadline) {
			t.Fatalf("reactions %q, want %q", reactionsNow(wa), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	// The last reaction on every message decides what the phone shows.
	last := map[string]string{}
	for _, r := range reactionsNow(wa) {
		f := strings.SplitN(r, " ", 3)
		emoji := ""
		if len(f) == 3 {
			emoji = f[2]
		}
		last[f[1]] = emoji
	}
	for msg, emoji := range last {
		if emoji == orderbook.ThinkingEmoji {
			t.Fatalf("message %s still shows 💭: %q", msg, reactionsNow(wa))
		}
	}
}

// The answer to an open "?" must reach the user even inside the five-minute window, or the
// status never closes and the session looks busy for good.
func TestStatusAnswerSkipsTheProgressWindow(t *testing.T) {
	s, wa, dir, _ := sendTestSession(t)
	if code, out, errOut := runTestCLI(t, dir, "send", "1", "--done", "finished"); code != 0 {
		t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
	}
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "STATUS", ID: "S1", Text: "?"}})
	before := len(wa.sent)
	code, out, errOut := runTestCLI(t, dir, "send", "1", "Udah beres, lagi idle.")
	if code != 0 || strings.Contains(out+errOut, "held back") || len(wa.sent) != before+1 {
		t.Fatalf("send: exit %d (%q %q), sent %d new, want the answer out now", code, out, errOut, len(wa.sent)-before)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 0 {
		t.Fatalf("open %+v, want the status answered", open)
	}
}

// A closing answer quotes the newest real order, never a "?" that came after it.
func TestClosingAnswerNeverQuotesAStatus(t *testing.T) {
	s, wa, dir, _ := sendTestSession(t)
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "K1", Text: "fix the build"}, {Kind: "STATUS", ID: "S1", Text: "?"}})
	if code, out, errOut := runTestCLI(t, dir, "send", "1", "--done", "fixed"); code != 0 {
		t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
	}
	wa.mu.Lock()
	defer wa.mu.Unlock()
	if len(wa.quotes) != 1 || wa.quotes[0].ID != "K1" {
		t.Fatalf("quotes %+v, want only K1", wa.quotes)
	}
}

// A "?" asks for no new work, so it owes no start report: a --start after it is still held.
func TestStatusQuestionOwesNoStartReport(t *testing.T) {
	s, _, dir, _ := sendTestSession(t)
	// One order and its start report, so the chat owes nothing.
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "K1", Text: "fix"}})
	if code, out, errOut := runTestCLI(t, dir, "send", "1", "--start", "Mulai."); code != 0 || strings.Contains(out+errOut, "held back") {
		t.Fatalf("first start: exit %d (%q %q)", code, out, errOut)
	}
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "STATUS", ID: "S1", Text: "?"}})
	code, out, errOut := runTestCLI(t, dir, "send", "1", "--start", "Mulai lagi.")
	if code != 0 || !strings.Contains(out+errOut, "nothing sent") {
		t.Fatalf("send --start: exit %d (%q %q), want nothing sent with no new order", code, out, errOut)
	}
}

// A closing answer ends a "?" with the rest.
func TestDoneClosesTheStatusQuestion(t *testing.T) {
	s, _, dir, _ := sendTestSession(t)
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "K1", Text: "fix"}, {Kind: "STATUS", ID: "S1", Text: "?"}})
	if code, out, errOut := runTestCLI(t, dir, "send", "1", "--done", "fixed"); code != 0 {
		t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 0 {
		t.Fatalf("open %+v, want none", open)
	}
}

func TestQuotedAnswerInTheAnnouncementKeepsItsSecret(t *testing.T) {
	s, wa, _, ws := announcementRig(t)
	// The order arrived in the Announcement, so it is recorded there and the answer to that
	// same chat quotes it.
	recordReadOrders(t, s, 2, []delivery.Routed{{Kind: "ORDER", ID: "A1", Chat: ws.Announcement, Text: "plan the week"}})
	got := s.handle(wire.Request{Cmd: "send", To: ws.Announcement, Text: "done", Parts: map[string]string{"close": "done"}})
	if !got.OK {
		t.Fatalf("send %+v", got)
	}
	if len(wa.quotes) != 1 || wa.quotes[0].ID != "A1" || len(wa.secrets) != 1 || len(wa.secrets[0]) == 0 {
		t.Fatalf("quotes %+v secrets %d, want one quoted send with a secret", wa.quotes, len(wa.secrets))
	}
}

func TestDoneWithAPicturePutsTheQuoteOnTheText(t *testing.T) {
	s, wa, dir, _ := sendTestSession(t)
	pic := filepath.Join(dir, "shot.png")
	writePicture(t, pic, "png", 4, 4)
	recordReadOrders(t, s, 1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "show me"}})
	if code, out, errOut := runTestCLI(t, dir, "send", "1", "--done", "--image", pic, "here"); code != 0 {
		t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
	}
	if len(wa.quotes) != 1 || wa.quotes[0].ID != "O1" || len(wa.images) != 1 {
		t.Fatalf("quotes %+v images %d, want the picture, then the quoted text", wa.quotes, len(wa.images))
	}
}

func TestFailedRecordWriteSendsNoHourglass(t *testing.T) {
	s, wa, dir := newTestServer(t)
	liveSession(t, dir, 1, ownGroup(t, s))
	// A folder where the temp file goes makes the write fail.
	if err := os.Mkdir(orderbook.OrdersPath(s.dir, 1)+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "go"}})
	time.Sleep(50 * time.Millisecond)
	if got := reactionsSoon(t, wa, 0); len(got) != 0 || len(s.orders.Open(s.dir, 1)) != 0 {
		t.Fatalf("reactions %q open %+v, want neither", got, s.orders.Open(s.dir, 1))
	}
}

func TestClosingNothingWritesNoFile(t *testing.T) {
	s, _, dir := newTestServer(t)
	liveSession(t, dir, 1, ownGroup(t, s))
	s.closeOrders(1, "⚠️", nil)
	if _, err := os.Stat(orderbook.OrdersPath(s.dir, 1)); !os.IsNotExist(err) {
		t.Fatalf("open-orders exists after closing nothing: %v", err)
	}
}

// reactionsNow is what the fake holds this moment, without waiting for more.
func reactionsNow(wa *fakeWA) []string {
	wa.mu.Lock()
	defer wa.mu.Unlock()
	return slices.Clone(wa.reactions)
}

// An answer with an error and no clear state means the harness may hold the order. The
// detached watcher parks it, so the user must see the hourglass first and then the warning.
func TestDetachedParkOfAnUncertainOrderWithAnErrorShowsHourglassThenWarning(t *testing.T) {
	r, seams := newParkRig(t, func(delivery.Routed, int) (delivery.Admission, error) {
		return delivery.AdmissionUncertain, errors.New("timed out")
	})
	group := strings.TrimSpace(statedir.SessionFile(filepath.Join(r.dir, "sessions", "1"), "group"))
	if code := r.run(t, seams); code != 0 {
		t.Fatalf("exit %d (log %q)", code, r.out.String())
	}
	want := []string{group + " item-1 💭", group + " item-1 ⚠️"}
	if got := reactionsSoon(t, r.wa, 2); !slices.Equal(got, want) {
		t.Fatalf("reactions %q, want %q", got, want)
	}
	if open := r.s.orders.Open(r.s.dir, 1); len(open) != 0 {
		t.Fatalf("still open %+v", open)
	}
}

// A refused order stays queued and is tried again. It gets no hourglass while it is only
// waiting for a retry, then an hourglass and a warning the moment the watcher parks it.
func TestDetachedParkOfARefusedOrderShowsHourglassThenWarning(t *testing.T) {
	r, seams := newParkRig(t, func(delivery.Routed, int) (delivery.Admission, error) {
		return delivery.AdmissionQueued, errors.New("codex is not installed")
	})
	group := strings.TrimSpace(statedir.SessionFile(filepath.Join(r.dir, "sessions", "1"), "group"))
	r.stopAfter = 4
	r.before = func(run int) {
		if run == 4 {
			time.Sleep(50 * time.Millisecond)
			if got := reactionsNow(r.wa); len(got) != 0 {
				t.Errorf("reactions %q before the order was parked, want none", got)
			}
		}
	}
	if code := r.run(t, seams); code != 0 {
		t.Fatalf("exit %d (log %q)", code, r.out.String())
	}
	if got := r.state(t, "item-1"); got != delivery.AdmissionRefused {
		t.Fatalf("item-1 is %s, want refused", got)
	}
	want := []string{group + " item-1 💭", group + " item-1 ⚠️"}
	if got := reactionsSoon(t, r.wa, 2); !slices.Equal(got, want) {
		t.Fatalf("reactions %q, want %q", got, want)
	}
	if open := r.s.orders.Open(r.s.dir, 1); len(open) != 0 {
		t.Fatalf("still open %+v", open)
	}
}

// An earlier run confirmed the order and stopped before the ack. The queue item comes back and
// is only acked now, but the order still needs its record and hourglass.
func TestWatchRecordsAnOrderAnEarlierRunAlreadyConfirmed(t *testing.T) {
	r, seams := newParkRig(t, func(delivery.Routed, int) (delivery.Admission, error) {
		t.Error("the harness must not be asked again for a confirmed order")
		return delivery.AdmissionConfirmed, nil
	})
	group := strings.TrimSpace(statedir.SessionFile(filepath.Join(r.dir, "sessions", "1"), "group"))
	store := delivery.NewStore(r.dir)
	if err := store.Begin(delivery.Record{Session: 1, Source: "item-1", Harness: "Claude Code", Text: "one"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Mark(1, "item-1", delivery.AdmissionConfirmed, "the harness took it"); err != nil {
		t.Fatal(err)
	}
	if code := r.run(t, seams); code != 0 {
		t.Fatalf("exit %d (log %q)", code, r.out.String())
	}
	if got := reactionsSoon(t, r.wa, 1); !slices.Equal(got, []string{group + " item-1 💭"}) {
		t.Fatalf("reactions %q, want one hourglass", got)
	}
	if ids := openOrderIDs(r.s); !slices.Equal(ids, []string{"item-1"}) {
		t.Fatalf("open orders %q", ids)
	}
	if ids := queuedIDs(t, r.dir); len(ids) != 0 {
		t.Fatalf("the queue still holds %v", ids)
	}
}

// The daemon cannot read the queue, so it cannot know the orders. It must say so, and the
// watcher then prints its warning.
func TestDeliveredFailsWhenTheQueueCannotBeRead(t *testing.T) {
	s, wa, dir := newTestServer(t)
	liveSession(t, dir, 1, ownGroup(t, s))
	// A folder where the queue file belongs makes every read of it fail.
	if err := os.MkdirAll(delivery.QueuePath(s.dir, 1), 0700); err != nil {
		t.Fatal(err)
	}
	got := s.handle(delivered("1", "O1"))
	if got.OK || got.Error == "" {
		t.Fatalf("delivered %+v, want a failure with a reason", got)
	}
	if reacts := reactionsSoon(t, wa, 0); len(reacts) != 0 || len(s.orders.Open(s.dir, 1)) != 0 {
		t.Fatalf("reactions %q, open %+v", reacts, s.orders.Open(s.dir, 1))
	}
}

// answeredOrderFlow runs the Claude Code round trip: the watcher prints the order, the agent
// answers it, and the same batch comes back because nothing acked it. With accepted the agent
// confirms the order before it answers, so the answer closes it. Without, the order is not
// confirmed yet: the answer leaves it open and says so. It returns what the phone saw once
// the reaction worker has caught up.
func answeredOrderFlow(t *testing.T, accepted bool) (*server, *fakeWA, string) {
	t.Helper()
	s, wa, dir, _ := watchTestSession(t, "print me")
	group := strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
	var printed bytes.Buffer

	if _, _, err := watchOnceWith(t, dir, 1, watching.StdoutAdapter{Out: &printed}); err != nil {
		t.Fatalf("first watch: %v", err)
	}
	if got := reactionsSoon(t, wa, 1); !slices.Equal(got, []string{group + " item-1 💭"}) {
		t.Fatalf("reactions %q after the first watch, want one hourglass", got)
	}
	if accepted {
		if code, out, errOut := runTestCLI(t, dir, "replies", "1", "accepted", "item-1"); code != 0 {
			t.Fatalf("replies accepted: exit %d (%q %q)", code, out, errOut)
		}
	}
	code, out, errOut := runTestCLI(t, dir, "send", "1", "--done", "all done")
	if code != 0 {
		t.Fatalf("send: exit %d (%q %q)", code, out, errOut)
	}
	if accepted {
		if got := reactionsSoon(t, wa, 3); len(got) != 3 {
			t.Fatalf("reactions %q after the answer, want hourglass, its removal and check", got)
		}
	} else if !strings.Contains(out, "; left open: item-1") {
		t.Fatalf("send printed %q, want the unread order named as left open", out)
	}
	// The watcher starts again and the queue still holds the batch.
	if _, _, err := watchOnceWith(t, dir, 1, watching.StdoutAdapter{Out: &printed}); err != nil {
		t.Fatalf("second watch: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	return s, wa, group
}

// answeredOnce says the order got its 💭, lost it, and the answer got the only ✅.
func answeredOnce(got []string, group string) bool {
	return len(got) == 3 && got[0] == group+" item-1 💭" && got[1] == group+" item-1 " &&
		strings.HasPrefix(got[2], group+" ") && strings.HasSuffix(got[2], " ✅") && got[2] != group+" item-1 ✅"
}

// The agent answered, so the order ended with a check. The batch coming back must not bring
// the hourglass back: it would never be closed, and the next answer would quote this order.
func TestAnsweredOrderGetsNoSecondHourglassWhenItsConfirmedBatchComesBack(t *testing.T) {
	s, wa, group := answeredOrderFlow(t, true)
	if got := reactionsNow(wa); !answeredOnce(got, group) {
		t.Fatalf("reactions %q, want the hourglass, its removal and one check on the answer", got)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 0 {
		t.Fatalf("still open %+v", open)
	}
}

// The agent answered before the order was confirmed, so it may not have read it. The order
// stays open with its one hourglass, and the batch coming back must not add a second one.
func TestUnreadOrderStaysOpenWithOneHourglassWhenItsUncertainBatchComesBack(t *testing.T) {
	s, wa, group := answeredOrderFlow(t, false)
	if got := reactionsNow(wa); !slices.Equal(got, []string{group + " item-1 💭"}) {
		t.Fatalf("reactions %q, want only the first hourglass", got)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 1 || open[0].ID != "item-1" {
		t.Fatalf("open %+v, want item-1 still open", open)
	}
}

// A write that fails means no order was kept. The daemon must answer with the failure, so the
// watcher warns and tells the order again on its next run.
func TestDeliveredFailsWhenTheOpenOrdersCannotBeWritten(t *testing.T) {
	s, wa, dir := newTestServer(t)
	liveSession(t, dir, 1, ownGroup(t, s))
	s.q.Append(s.dir, delivery.Routed{N: 1, Kind: "ORDER", ID: "O1", Time: time.Now().Unix(), Text: "go"})
	// A folder where the temp file goes makes the write fail.
	if err := os.Mkdir(orderbook.OrdersPath(s.dir, 1)+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	got := s.handle(delivered("1", "O1"))
	if got.OK || got.Error == "" {
		t.Fatalf("delivered %+v, want a failure with a reason", got)
	}
	time.Sleep(50 * time.Millisecond)
	if reacts := reactionsNow(wa); len(reacts) != 0 || len(s.orders.Open(s.dir, 1)) != 0 {
		t.Fatalf("reactions %q, open %+v", reacts, s.orders.Open(s.dir, 1))
	}
}

func TestDeliveredReactionShowsThinkingOnItsTargetAndClosesThere(t *testing.T) {
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "O1", Text: "fix the build"})
	s.q.Append(s.dir, delivery.Routed{N: 1, Kind: "REACTION", ID: "R1", Target: "M1", Text: "👍"})

	// Only the reaction is told, so nothing else is open and it shows its own 💭.
	if got := s.handle(delivered("1", "R1")); !got.OK {
		t.Fatalf("delivered %+v", got)
	}
	// A batch told again changes nothing.
	s.handle(delivered("1", "R1"))
	want := []string{group + " M1 💭"}
	if got := reactionsSoon(t, wa, 1); !slices.Equal(got, want) {
		t.Fatalf("reactions %q, want %q", got, want)
	}
	open := s.orders.Open(s.dir, 1)
	if len(open) != 1 || open[0].ID != "R1" || open[0].Kind != "reaction" || open[0].Target != "M1" {
		t.Fatalf("open %+v", open)
	}
	s.closeOrders(1, "✅", open)
	want = append(want, group+" M1 ✅")
	if got := reactionsSoon(t, wa, 2); !slices.Equal(got, want) {
		t.Fatalf("reactions %q, want %q", got, want)
	}
}

func TestParkedReactionIsFoundByItsItemID(t *testing.T) {
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	s.q.Append(s.dir, delivery.Routed{N: 1, Kind: "REACTION", ID: "R1", Target: "M1", Text: "👍"})
	s.handle(delivered("1", "R1"))
	s.dropOrder(1, "R1")
	want := []string{group + " M1 💭", group + " M1 ⚠️"}
	if got := reactionsSoon(t, wa, 2); !slices.Equal(got, want) {
		t.Fatalf("reactions %q, want %q", got, want)
	}
	if len(s.orders.Open(s.dir, 1)) != 0 {
		t.Fatalf("open %+v", s.orders.Open(s.dir, 1))
	}
}

func TestReactionWithNoTargetGetsNoRecord(t *testing.T) {
	s, _, dir := newTestServer(t)
	liveSession(t, dir, 1, ownGroup(t, s))
	s.q.Append(s.dir, delivery.Routed{N: 1, Kind: "REACTION", ID: "R1", Text: "👍"})
	s.handle(delivered("1", "R1"))
	if open := s.orders.Open(s.dir, 1); len(open) != 0 {
		t.Fatalf("open %+v", open)
	}
}

func TestDoneQuotesTheNewestOrderAndNeverAReaction(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ids   []string
		quote string
	}{
		{"order before a reaction", []string{"O1", "R1"}, "O1"},
		{"only a reaction", []string{"R1"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir := newTestServer(t)
			group := ownGroup(t, s)
			liveSession(t, dir, 1, group)
			s.onMessage(wire.InMsg{Chat: firstGroup, ID: "O1", Text: "fix the build"})
			s.q.Append(s.dir, delivery.Routed{N: 1, Kind: "REACTION", ID: "R1", Target: "M1", Text: "👍"})
			s.handle(delivered("1", tc.ids...))
			for _, id := range tc.ids {
				putDelivery(t, dir, 1, id, delivery.AdmissionConfirmed)
			}
			got := s.handle(wire.Request{Cmd: "send", To: group, Text: "done", Parts: map[string]string{"close": "done"}})
			if !got.OK {
				t.Fatalf("send %+v", got)
			}
			quoted := ""
			if len(wa.quotes) == 1 {
				quoted = wa.quotes[0].ID
			}
			if quoted != tc.quote {
				t.Fatalf("quotes %+v, want %q", wa.quotes, tc.quote)
			}
		})
	}
}

// The daemon copies the hourly send limit once when it starts, the same moment it reads the
// send limits, so the reaction caps follow the per_hour line of the config.
func TestReactionCapsTakeTheSendLimitTheServerStartsWith(t *testing.T) {
	s := newServer(t.TempDir(), "62800000001", &fakeWA{}, delivery.NewLimiter(7, 10, 7))
	if s.orders.PerHour != 7 {
		t.Fatalf("reaction cap %d, want the send limit 7", s.orders.PerHour)
	}
}

func TestThinkingStopsAtItsCapAndClosingMarksGoOnToTheirs(t *testing.T) {
	// Both caps follow the hourly send limit: 💭 stops at half of it, rounded down, and all
	// reactions together stop at the whole of it. 120 is the limit with no config, 7 checks
	// the rounding, and 1 leaves no room for 💭 at all.
	for _, perHour := range []int{10, 7, 1, 120} {
		t.Run(strconv.Itoa(perHour)+" an hour", func(t *testing.T) {
			s, wa, dir := newTestServer(t)
			s.orders.PerHour = perHour
			liveSession(t, dir, 1, ownGroup(t, s))
			for i := 0; i < perHour+5; i++ {
				s.react("g@g.us", "T", orderbook.ThinkingEmoji)
			}
			for i := 0; i < perHour+5; i++ {
				s.react("g@g.us", "T", "✅")
			}
			reactionsSoon(t, wa, perHour)
			time.Sleep(50 * time.Millisecond)
			wa.mu.Lock()
			got := slices.Clone(wa.reactions)
			wa.mu.Unlock()
			thinking, closing := 0, 0
			for _, r := range got {
				if strings.HasSuffix(r, orderbook.ThinkingEmoji) {
					thinking++
				} else {
					closing++
				}
			}
			if want := perHour / 2; thinking != want || closing != perHour-want {
				t.Fatalf("%d 💭 and %d ✅, want %d and %d", thinking, closing, want, perHour-want)
			}
		})
	}
}

func TestWalkiesOwnReactionEchoNeverBecomesAnItem(t *testing.T) {
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	sent := s.handle(wire.Request{Cmd: "send", To: group, Text: "status"})
	if !sent.OK {
		t.Fatalf("send %+v", sent)
	}
	// Two reactions on one message make walkie send the same 💭 twice. Closing them puts one ✅
	// on that message, since both items share it.
	s.onReaction(wire.InMsg{Chat: group, ID: "R1", Target: sent.ID, Text: "👍"})
	s.onReaction(wire.InMsg{Chat: group, ID: "R2", Target: sent.ID, Text: "❤️"})
	s.handle(delivered("1", "R1", "R2"))
	open := s.orders.Open(s.dir, 1)
	for _, emoji := range []string{"✅", "❓", "⚠️"} {
		s.react(group, sent.ID, emoji)
	}
	s.closeOrders(1, "✅", open)
	got := reactionsSoon(t, wa, 6)
	if len(got) != 6 {
		t.Fatalf("reactions %q", got)
	}

	// Every reaction walkie sent comes back like any reaction from this account.
	wa.mu.Lock()
	ids := slices.Clone(wa.reactionIDs)
	wa.mu.Unlock()
	if len(ids) != 6 || slices.Contains(ids, "") {
		t.Fatalf("reaction ids %q", ids)
	}
	for i, id := range ids {
		parts := strings.Fields(got[i])
		s.onReaction(wire.InMsg{Chat: group, ID: id, Target: sent.ID, Text: parts[len(parts)-1]})
	}
	if ids := queuedIDs(t, dir); !slices.Equal(ids, []string{"R1", "R2"}) {
		t.Fatalf("queue %q, an echo became an item", ids)
	}

	// The same emoji from the user is the user's, whatever walkie just sent.
	s.onReaction(wire.InMsg{Chat: group, ID: "R3", Target: sent.ID, Text: "✅"})
	if ids := queuedIDs(t, dir); !slices.Equal(ids, []string{"R1", "R2", "R3"}) {
		t.Fatalf("queue %q, the user's reaction was dropped", ids)
	}
}

func TestFailedReactionSendNeverHidesTheUsersOwnReaction(t *testing.T) {
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	sent := s.handle(wire.Request{Cmd: "send", To: group, Text: "status"})
	wa.mu.Lock()
	wa.reactErr = errors.New("no answer from WhatsApp")
	wa.mu.Unlock()
	s.react(group, sent.ID, "✅")
	reactionsSoon(t, wa, 1)
	s.onReaction(wire.InMsg{Chat: group, ID: "U1", Target: sent.ID, Text: "✅"})
	if ids := queuedIDs(t, dir); !slices.Equal(ids, []string{"U1"}) {
		t.Fatalf("queue %q, the user's reaction was dropped", ids)
	}
}

// clearReactions forgets what the fake recorded so far, so a test reads only what comes next.
func clearReactions(wa *fakeWA) {
	wa.mu.Lock()
	wa.reactions = nil
	wa.mu.Unlock()
}

// quietReactions waits a little longer than the worker needs, then returns all it sent. A test
// uses it when it must prove that nothing more went out.
func quietReactions(t *testing.T, wa *fakeWA, want int) []string {
	t.Helper()
	reactionsSoon(t, wa, want)
	time.Sleep(50 * time.Millisecond)
	wa.mu.Lock()
	defer wa.mu.Unlock()
	return slices.Clone(wa.reactions)
}

func TestMoveTakesThinkingOffTheOrderAndPutsItOnTheNewMessage(t *testing.T) {
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "go"}})
	reactionsSoon(t, wa, 1)
	clearReactions(wa)

	s.moveThinking(1, group, "M1")
	want := []string{group + " O1 ", group + " M1 💭"}
	if got := quietReactions(t, wa, 2); !slices.Equal(got, want) {
		t.Fatalf("first move %q, want %q", got, want)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 1 || open[0].Mark != "M1" {
		t.Fatalf("open orders %+v, want the mark on M1", open)
	}

	clearReactions(wa)
	s.moveThinking(1, group, "M2")
	want = []string{group + " M1 ", group + " M2 💭"}
	if got := quietReactions(t, wa, 2); !slices.Equal(got, want) {
		t.Fatalf("second move %q, want %q", got, want)
	}
}

func TestMoveOfTwoOrdersRemovesEachOldMarkOnceAndAddsOneThinking(t *testing.T) {
	s, wa, _, group := openTwo(t)
	s.moveThinking(1, group, "M1")
	want := []string{group + " O1 ", group + " O2 ", group + " M1 💭"}
	if got := quietReactions(t, wa, 3); !slices.Equal(got, want) {
		t.Fatalf("first move %q, want %q", got, want)
	}
	clearReactions(wa)
	s.moveThinking(1, group, "M2")
	want = []string{group + " M1 ", group + " M2 💭"}
	if got := quietReactions(t, wa, 2); !slices.Equal(got, want) {
		t.Fatalf("second move %q, want %q", got, want)
	}
}

func TestMoveInAnotherChatOrWithNoOpenItemSendsNothing(t *testing.T) {
	s, wa, _, _ := openTwo(t)
	s.moveThinking(1, "other@g.us", "M1")
	s.moveThinking(2, "other@g.us", "M2")
	if got := quietReactions(t, wa, 0); len(got) != 0 {
		t.Fatalf("reactions %q, want none", got)
	}
	for _, o := range s.orders.Open(s.dir, 1) {
		if o.Mark != "" {
			t.Fatalf("open order %+v got a mark", o)
		}
	}
}

func TestCloseAtPutsOneEmojiOnTheFinalMessageAndClearsOldMarks(t *testing.T) {
	s, wa, _, group := openTwo(t)
	s.closeOrdersAt(1, "✅", s.orders.Open(s.dir, 1), "D1", group)
	want := []string{group + " O1 ", group + " O2 ", group + " D1 ✅"}
	if got := quietReactions(t, wa, 3); !slices.Equal(got, want) {
		t.Fatalf("close with no move %q, want %q", got, want)
	}

	s, wa, _, group = openTwo(t)
	s.moveThinking(1, group, "M1")
	reactionsSoon(t, wa, 3)
	clearReactions(wa)
	s.closeOrdersAt(1, "❓", s.orders.Open(s.dir, 1), "D2", group)
	want = []string{group + " M1 ", group + " D2 ❓"}
	if got := quietReactions(t, wa, 2); !slices.Equal(got, want) {
		t.Fatalf("close after a move %q, want %q", got, want)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 0 {
		t.Fatalf("still open %+v", open)
	}
}

func TestParkedOrderSharingAMarkLeavesTheOtherOrdersThinking(t *testing.T) {
	s, wa, _, group := openTwo(t)
	s.moveThinking(1, group, "M1")
	reactionsSoon(t, wa, 3)
	clearReactions(wa)
	s.dropOrder(1, "O1")
	want := []string{group + " O1 ⚠️"}
	if got := quietReactions(t, wa, 1); !slices.Equal(got, want) {
		t.Fatalf("reactions %q, want only %q", got, want)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 1 || open[0].ID != "O2" || open[0].Mark != "M1" {
		t.Fatalf("open orders %+v", open)
	}

	// The last one parked takes the thinking emoji off the agent message with it.
	clearReactions(wa)
	s.dropOrder(1, "O2")
	want = []string{group + " M1 ", group + " O2 ⚠️"}
	if got := quietReactions(t, wa, 2); !slices.Equal(got, want) {
		t.Fatalf("reactions %q, want %q", got, want)
	}
}

func TestSettleLeavesASharedMarkAloneAndClosesAnOwnMark(t *testing.T) {
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "go"}, {Kind: "REACTION", ID: "R1", Target: "T1"}})
	// Only the newest order gets a thinking emoji, so one reaction goes out, not two.
	if got := quietReactions(t, wa, 1); len(got) != 1 {
		t.Fatalf("reactions %q, want only the order's thinking emoji", got)
	}
	s.moveThinking(1, group, "M1")
	// The move takes the emoji off O1 and puts it on M1: two more, three in all.
	if got := quietReactions(t, wa, 3); len(got) != 3 {
		t.Fatalf("reactions %q, want the first emoji and the move", got)
	}
	clearReactions(wa)
	s.settleReactions(1)
	if got := quietReactions(t, wa, 0); len(got) != 0 {
		t.Fatalf("reactions %q, the open order's thinking emoji was touched", got)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 1 || open[0].ID != "O1" {
		t.Fatalf("open orders %+v", open)
	}

	s, wa, dir = newTestServer(t)
	group = ownGroup(t, s)
	liveSession(t, dir, 1, group)
	s.recordOrders(1, []delivery.Routed{{Kind: "REACTION", ID: "R1", Target: "T1"}})
	reactionsSoon(t, wa, 1)
	s.moveThinking(1, group, "M1")
	reactionsSoon(t, wa, 3)
	clearReactions(wa)
	s.settleReactions(1)
	if got := quietReactions(t, wa, 1); !slices.Equal(got, []string{group + " M1 ✅"}) {
		t.Fatalf("reactions %q, want the check on M1", got)
	}
}

func TestOldLineWithNoMarkStillMovesAndParks(t *testing.T) {
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	line := `{"id":"O1","chat":"` + group + `","text":"go"}` + "\n"
	if err := os.WriteFile(orderbook.OrdersPath(s.dir, 1), []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	s.dropOrder(1, "O1")
	if got := quietReactions(t, wa, 1); !slices.Equal(got, []string{group + " O1 ⚠️"}) {
		t.Fatalf("park %q", got)
	}
	os.WriteFile(orderbook.OrdersPath(s.dir, 1), []byte(line), 0600)
	clearReactions(wa)
	s.moveThinking(1, group, "M1")
	if got := quietReactions(t, wa, 2); !slices.Equal(got, []string{group + " O1 ", group + " M1 💭"}) {
		t.Fatalf("move %q", got)
	}
}

func TestFullMoveBudgetSkipsTheMoveButNotANewOrdersThinking(t *testing.T) {
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	// The move budget is the hourly send limit, so 10 moves fill it.
	s.orders.PerHour = 10
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "go"}})
	reactionsSoon(t, wa, 1)
	clearReactions(wa)
	now := time.Now()
	s.orders.Mu.Lock()
	for i := 0; i < s.orders.PerHour; i++ {
		s.orders.Moves = append(s.orders.Moves, now)
	}
	s.orders.Mu.Unlock()

	s.moveThinking(1, group, "M1")
	if open := s.orders.Open(s.dir, 1); len(open) != 1 || open[0].Mark != "" {
		t.Fatalf("open orders %+v, a skipped move changed the mark", open)
	}
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O2", Text: "next"}})
	if got := quietReactions(t, wa, 1); !slices.Equal(got, []string{group + " O2 💭"}) {
		t.Fatalf("reactions %q, want only the new order's thinking emoji", got)
	}
}

func TestMovesDoNotSpendTheThinkingCap(t *testing.T) {
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	// With 10 an hour, 💭 stops at 5, and 5 moves of two reactions each fill the move budget.
	s.orders.PerHour = 10
	moves := s.orders.PerHour / 2
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "go"}})
	reactionsSoon(t, wa, 1)
	for i := 0; i < moves; i++ {
		s.moveThinking(1, group, "M"+strconv.Itoa(i))
	}
	reactionsSoon(t, wa, 1+2*moves)
	clearReactions(wa)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O2", Text: "next"}})
	if got := quietReactions(t, wa, 1); !slices.Equal(got, []string{group + " O2 💭"}) {
		t.Fatalf("reactions %q, moves used up the thinking cap", got)
	}
}

func TestRemovalOfAThinkingEmojiTheCapDroppedIsNotSent(t *testing.T) {
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	// With 10 an hour, 💭 stops at 5.
	s.orders.PerHour = 10
	now := time.Now()
	s.react(group, "warm", "✅")
	reactionsSoon(t, wa, 1)
	clearReactions(wa)
	// The worker owns sent; it is idle now, so the test can fill it.
	for i := 1; i < s.orders.PerHour/2; i++ {
		s.orders.Sent = append(s.orders.Sent, now)
	}
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "go"}})
	s.moveThinking(1, group, "M1")
	if got := quietReactions(t, wa, 1); !slices.Equal(got, []string{group + " M1 💭"}) {
		t.Fatalf("reactions %q, want no removal on O1", got)
	}
}

// newestRig is session 1 with its group and nothing open yet.
func newestRig(t *testing.T) (*server, *fakeWA, string) {
	t.Helper()
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	return s, wa, group
}

// marksOf lists each open item's MarkMsg() in file order.
func marksOf(s *server) []string {
	var out []string
	for _, o := range s.orders.Open(s.dir, 1) {
		out = append(out, o.MarkMsg())
	}
	return out
}

func TestEachNewOrderTakesTheThinkingEmojiOverFromTheLastOne(t *testing.T) {
	s, wa, group := newestRig(t)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "one"}})
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O2", Text: "two"}})
	want := []string{group + " O1 💭", group + " O1 ", group + " O2 💭"}
	if got := quietReactions(t, wa, 3); !slices.Equal(got, want) {
		t.Fatalf("reactions %q, want %q", got, want)
	}
	if m := marksOf(s); !slices.Equal(m, []string{"O2", "O2"}) {
		t.Fatalf("marks %q, want both on O2", m)
	}
}

func TestABatchOfOrdersShowsOneThinkingEmojiOnTheLast(t *testing.T) {
	s, wa, group := newestRig(t)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "a"}, {Kind: "ORDER", ID: "O2", Text: "b"}, {Kind: "ORDER", ID: "O3", Text: "c"}})
	if got := quietReactions(t, wa, 1); !slices.Equal(got, []string{group + " O3 💭"}) {
		t.Fatalf("reactions %q, want one on O3", got)
	}
	if m := marksOf(s); !slices.Equal(m, []string{"O3", "O3", "O3"}) {
		t.Fatalf("marks %q", m)
	}
	// The newest item keeps no stored mark: its own message is its mark.
	if open := s.orders.Open(s.dir, 1); open[2].Mark != "" {
		t.Fatalf("O3 stored mark %q, want none", open[2].Mark)
	}
}

func TestAnOrderTakesTheThinkingEmojiOffTheAgentMessage(t *testing.T) {
	s, wa, group := newestRig(t)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "one"}})
	s.moveThinking(1, group, "M1")
	reactionsSoon(t, wa, 3)
	clearReactions(wa)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O2", Text: "two"}})
	want := []string{group + " M1 ", group + " O2 💭"}
	if got := quietReactions(t, wa, 2); !slices.Equal(got, want) {
		t.Fatalf("reactions %q, want %q", got, want)
	}
	if m := marksOf(s); !slices.Equal(m, []string{"O2", "O2"}) {
		t.Fatalf("marks %q", m)
	}
}

func TestAReactionNeverMovesTheThinkingEmoji(t *testing.T) {
	s, wa, group := newestRig(t)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "one"}})
	s.moveThinking(1, group, "M1")
	reactionsSoon(t, wa, 3)
	clearReactions(wa)
	s.recordOrders(1, []delivery.Routed{{Kind: "REACTION", ID: "R1", Target: "OLD"}})
	if got := quietReactions(t, wa, 0); len(got) != 0 {
		t.Fatalf("reactions %q, want none", got)
	}
	if m := marksOf(s); !slices.Equal(m, []string{"M1", "M1"}) {
		t.Fatalf("marks %q, want the reaction on M1 too", m)
	}
}

func TestAReactionThenAnOrderMovesTheThinkingEmojiToTheOrder(t *testing.T) {
	s, wa, group := newestRig(t)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "one"}})
	reactionsSoon(t, wa, 1)
	clearReactions(wa)
	s.recordOrders(1, []delivery.Routed{{Kind: "REACTION", ID: "R1", Target: "T1"}, {Kind: "ORDER", ID: "O2", Text: "two"}})
	want := []string{group + " O1 ", group + " O2 💭"}
	if got := quietReactions(t, wa, 2); !slices.Equal(got, want) {
		t.Fatalf("reactions %q, want %q", got, want)
	}
	if m := marksOf(s); !slices.Equal(m, []string{"O2", "O2", "O2"}) {
		t.Fatalf("marks %q", m)
	}
}

func TestFullMoveBudgetGivesTheNewOrderItsOwnThinkingEmoji(t *testing.T) {
	s, wa, group := newestRig(t)
	// The move budget is the hourly send limit, so 10 moves fill it.
	s.orders.PerHour = 10
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "one"}})
	reactionsSoon(t, wa, 1)
	clearReactions(wa)
	now := time.Now()
	s.orders.Mu.Lock()
	for i := 0; i < s.orders.PerHour; i++ {
		s.orders.Moves = append(s.orders.Moves, now)
	}
	s.orders.Mu.Unlock()
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O2", Text: "two"}})
	if got := quietReactions(t, wa, 1); !slices.Equal(got, []string{group + " O2 💭"}) {
		t.Fatalf("reactions %q, want only O2's own", got)
	}
	if m := marksOf(s); !slices.Equal(m, []string{"O1", "O2"}) {
		t.Fatalf("marks %q, want each on its own", m)
	}
}

func TestAParkedOrderShowsItsWarningEvenWhereOthersPointTheirThinking(t *testing.T) {
	s, wa, group := newestRig(t)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "one"}})
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O2", Text: "two"}})
	reactionsSoon(t, wa, 3)
	clearReactions(wa)
	s.dropOrder(1, "O2")
	if got := quietReactions(t, wa, 1); !slices.Equal(got, []string{group + " O2 ⚠️"}) {
		t.Fatalf("reactions %q, want the warning on O2", got)
	}
	if open := s.orders.Open(s.dir, 1); len(open) != 1 || open[0].ID != "O1" {
		t.Fatalf("open %+v, want O1 left", open)
	}
}

func TestAWarningForEveryOpenOrderShowsOnEachEvenWhenTheyShareAMark(t *testing.T) {
	s, wa, group := newestRig(t)
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "one"}})
	s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O2", Text: "two"}})
	reactionsSoon(t, wa, 3)
	clearReactions(wa)
	// The harness notice parks every open order at once.
	s.closeOrders(1, warnEmoji, s.orders.Open(s.dir, 1))
	got := quietReactions(t, wa, 2)
	slices.Sort(got)
	want := []string{group + " O1 ⚠️", group + " O2 ⚠️"}
	if !slices.Equal(got, want) {
		t.Fatalf("reactions %q, want only %q", got, want)
	}
}

func TestAWarningStaysWhenAnOrderThatPointedAtItIsClosedLater(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after func(s *server, group string)
	}{
		{"drop", func(s *server, _ string) { s.dropOrder(1, "O1") }},
		{"harness", func(s *server, _ string) { s.closeOrders(1, warnEmoji, s.orders.Open(s.dir, 1)) }},
		{"send", func(s *server, group string) { s.moveThinking(1, group, "A1") }},
		{"done", func(s *server, group string) { s.closeOrdersAt(1, "✅", s.orders.Open(s.dir, 1), "A1", group) }},
	} {
		s, wa, group := newestRig(t)
		s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "one"}})
		s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O2", Text: "two"}})
		reactionsSoon(t, wa, 3)
		clearReactions(wa)
		s.dropOrder(1, "O2")
		tc.after(s, group)
		for _, r := range quietReactions(t, wa, 2) {
			if r == group+" O2 " {
				t.Fatalf("%s: reactions %q, the warning on O2 was taken off", tc.name, reactionsNow(wa))
			}
		}
	}
}

func TestAParkLeavesTheUsersOwnReactionsAlone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target string // the message the user reacted on
		after  func(s *server, group string)
	}{
		{"old message then send", "A0", func(s *server, group string) { s.moveThinking(1, group, "A1") }},
		{"old message then done", "A0", func(s *server, group string) { s.closeOrdersAt(1, "✅", s.orders.Open(s.dir, 1), "A1", group) }},
		{"parked order then send", "O2", func(s *server, group string) { s.moveThinking(1, group, "A1") }},
		{"parked order then settle", "O2", func(s *server, _ string) { s.settleReactions(1) }},
	} {
		s, wa, group := newestRig(t)
		s.recordOrders(1, []delivery.Routed{{Kind: "ORDER", ID: "O2", Text: "two"}})
		s.recordOrders(1, []delivery.Routed{{Kind: "REACTION", ID: "R1", Target: tc.target}})
		reactionsSoon(t, wa, 1)
		clearReactions(wa)
		s.dropOrder(1, "O2")
		tc.after(s, group)
		for _, r := range quietReactions(t, wa, 1) {
			if r == group+" "+tc.target+" " || (r != group+" O2 ⚠️" && strings.HasPrefix(r, group+" "+tc.target+" ")) {
				t.Errorf("%s: reactions %q touched %s", tc.name, reactionsNow(wa), tc.target)
			}
		}
	}
}

func TestReactionCapTellsTheGroupOnce(t *testing.T) {
	s, wa, dir := newTestServer(t)
	a := ownGroup(t, s)
	liveSession(t, dir, 1, a)
	// The cap is the hourly send limit, so 10 an hour reaches it fast.
	s.orders.PerHour = 10
	b := makeGroup(t, s, "@2")
	notice := func(g string) []delivery.OutboxItem {
		items, _ := s.out.Items(g)
		return items
	}
	// Under the cap nothing is queued.
	s.react(a, "T0", "✅")
	reactionsSoon(t, wa, 1)
	if len(notice(a)) != 0 {
		t.Fatalf("a reaction under the cap queued %+v", notice(a))
	}
	for i := 0; i < s.orders.PerHour+5; i++ {
		s.react(a, "T", "✅")
	}
	waitFor(t, "the cap notice for a", func() bool { return len(notice(a)) == 1 })
	if text := notice(a)[0].Req.Text; !strings.HasPrefix(text, "*walkie:* reactions are paused for the hourly cap; 💭 and ✅ come back about ") {
		t.Fatalf("notice %q", text)
	}
	if it := notice(a)[0]; len(it.Closes) != 0 || it.Req.Parts["progress"] != "" || it.Req.Parts["close"] != "" {
		t.Fatalf("the notice closes or moves something: %+v", it)
	}
	// A drop in another group gets its own notice; by then the first group's later drops are done.
	s.react(b, "U", "✅")
	waitFor(t, "the cap notice for b", func() bool { return len(notice(b)) == 1 })
	if len(notice(a)) != 1 {
		t.Fatalf("group a was told twice in one hour: %+v", notice(a))
	}
}

func TestReactionCapTellsTheGroupAgainAnHourLater(t *testing.T) {
	s, wa, dir := newTestServer(t)
	a := ownGroup(t, s)
	liveSession(t, dir, 1, a)
	s.orders.PerHour = 10
	s.orders.Noticed = map[string]time.Time{a: time.Now().Add(-61 * time.Minute)}
	for i := 0; i < s.orders.PerHour+1; i++ {
		s.react(a, "T", "✅")
	}
	reactionsSoon(t, wa, s.orders.PerHour)
	waitFor(t, "a new notice", func() bool { return s.out.Count(a) == 1 })
}

func TestOrderKeepsItsChat(t *testing.T) {
	s, wa, _, ws := announcementRig(t)
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "A1", Text: "plan the week"})
	if got := s.handle(delivered("2", "A1")); !got.OK {
		t.Fatalf("delivered %+v", got)
	}
	open := s.orders.Open(s.dir, 2)
	if len(open) != 1 || open[0].Chat != ws.Announcement {
		t.Errorf("open orders %+v, want one order in the Announcement", open)
	}
	if got := quietReactions(t, wa, 1); !slices.Equal(got, []string{ws.Announcement + " A1 💭"}) {
		t.Errorf("reactions %q, want the 💭 in the Announcement", got)
	}
	// The start count goes to the session group, the chat the start gate reads, even when the
	// order arrived in the Announcement.
	group := strings.TrimSpace(statedir.SessionFile(filepath.Join(s.dir, "sessions", "2"), "group"))
	if st, err := orderbook.ReadProgress(s.dir, group); err != nil || st.Order != 1 {
		t.Fatalf("progress %+v err %v, want one order in the session group", st, err)
	}
	if st, err := orderbook.ReadProgress(s.dir, ws.Announcement); err != nil || st.Order != 0 {
		t.Fatalf("announcement progress %+v err %v, want none there", st, err)
	}

	// An old item with no chat on record still keeps the session group.
	s.recordOrders(2, []delivery.Routed{{Kind: "ORDER", ID: "O1", Text: "legacy"}})
	open = s.orders.Open(s.dir, 2)
	if len(open) != 2 || open[1].Chat != "120363000000000005@g.us" {
		t.Fatalf("open orders %+v, want the legacy order in the session group", open)
	}
}

// The answer goes to the session group, so its ✅ lands on the answer there while the order's 💭
// comes off the Announcement. A ✅ aimed at a foreign id would show nothing at all.
func TestOrderCloseMarkStaysInTheAnswersChat(t *testing.T) {
	s, wa, _, ws := announcementRig(t)
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "A1", Text: "plan the week"})
	if got := s.handle(delivered("2", "A1")); !got.OK {
		t.Fatalf("delivered %+v", got)
	}
	putDelivery(t, s.dir, 2, "A1", delivery.AdmissionConfirmed)
	reactionsSoon(t, wa, 1)
	clearReactions(wa)
	group := strings.TrimSpace(statedir.SessionFile(filepath.Join(s.dir, "sessions", "2"), "group"))
	if err := clienv.SaveGroups(s.dir, map[string]bool{group: true}, ws.Community); err != nil {
		t.Fatal(err)
	}
	got := s.handle(wire.Request{Cmd: "send", To: group, Text: "done", Parts: map[string]string{"progress": "move", "close": "done"}})
	if !got.OK {
		t.Fatal(got.Error)
	}
	want := []string{ws.Announcement + " A1 ", group + " " + got.ID + " ✅"}
	if r := quietReactions(t, wa, 2); !slices.Equal(r, want) {
		t.Fatalf("close marks %q, want %q", r, want)
	}
	wa.mu.Lock()
	quoted := slices.Clone(wa.quotes)
	wa.mu.Unlock()
	if len(quoted) != 0 {
		t.Fatalf("the answer quoted %+v, want no quote from another chat", quoted)
	}
}

// One answer closes orders from two chats: each 💭 comes off in its own chat and the answer
// takes the single ✅.
func TestOrderCloseMarkOnAMixedBatch(t *testing.T) {
	s, wa, _, ws := announcementRig(t)
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "A1", Text: "plan the week"})
	if got := s.handle(delivered("2", "A1")); !got.OK {
		t.Fatalf("delivered %+v", got)
	}
	putDelivery(t, s.dir, 2, "A1", delivery.AdmissionConfirmed)
	recordReadOrders(t, s, 2, []delivery.Routed{{Kind: "ORDER", ID: "G1", Text: "group task"}})
	reactionsSoon(t, wa, 2)
	clearReactions(wa)
	group := strings.TrimSpace(statedir.SessionFile(filepath.Join(s.dir, "sessions", "2"), "group"))
	if err := clienv.SaveGroups(s.dir, map[string]bool{group: true}, ws.Community); err != nil {
		t.Fatal(err)
	}
	got := s.handle(wire.Request{Cmd: "send", To: group, Text: "done", Parts: map[string]string{"progress": "move", "close": "done"}})
	if !got.OK {
		t.Fatal(got.Error)
	}
	want := []string{ws.Announcement + " A1 ", group + " G1 ", group + " " + got.ID + " ✅"}
	if r := quietReactions(t, wa, 3); !slices.Equal(r, want) {
		t.Fatalf("mixed close %q, want %q", r, want)
	}
}

// A second order in the Announcement admits its own start report: the count lives in the chat
// the start gate reads.
func TestOrderSecondStartPassesAfterAnnouncementOrders(t *testing.T) {
	s, _, _, ws := announcementRig(t)
	group := strings.TrimSpace(statedir.SessionFile(filepath.Join(s.dir, "sessions", "2"), "group"))
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "A1", Text: "plan the week"})
	if got := s.handle(delivered("2", "A1")); !got.OK {
		t.Fatalf("delivered %+v", got)
	}
	if ok, err := orderbook.StartAllowed(s.dir, group); !ok || err != nil {
		t.Fatalf("the first start: ok=%v err=%v", ok, err)
	}
	if err := orderbook.AckStart(s.dir, group); err != nil {
		t.Fatal(err)
	}
	s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "A2", Text: "and this too"})
	if got := s.handle(delivered("2", "A2")); !got.OK {
		t.Fatalf("delivered %+v", got)
	}
	if ok, err := orderbook.StartAllowed(s.dir, group); !ok || err != nil {
		t.Fatalf("the second start: ok=%v err=%v", ok, err)
	}
}
