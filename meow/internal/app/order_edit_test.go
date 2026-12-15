package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
)

// orderRigAt is the time every order and every change event in these tests carries, so a
// printed item can be compared as a whole line.
var orderRigAt = time.Date(2026, 11, 16, 9, 30, 0, 0, time.UTC)

// orderRig is a test daemon with session 1 bound to a group it owns. The user's edits and
// deletes go in through the real event handler, built with whatsmeow's own builders.
type orderRig struct {
	s     *server
	dir   string
	group types.JID
	cli   *whatsmeow.Client
	last  int
}

func newOrderRig(t *testing.T) *orderRig {
	t.Helper()
	s, _, dir := newTestServer(t)
	chat := ownGroup(t, s)
	liveSession(t, dir, 1, chat)
	group, err := types.ParseJID(chat)
	if err != nil {
		t.Fatal(err)
	}
	return &orderRig{s: s, dir: dir, group: group, cli: &whatsmeow.Client{}}
}

// queue puts orders of the user in session 1's queue, as the router would.
func (r *orderRig) queue(t *testing.T, items ...delivery.Routed) {
	t.Helper()
	for _, it := range items {
		it.N, it.Chat, it.Time = 1, r.group.String(), orderRigAt.Unix()
		if it.Kind == "" {
			it.Kind = "ORDER"
		}
		if err := r.s.q.Append(r.s.dir, it); err != nil {
			t.Fatal(err)
		}
	}
}

// holdAll makes a watcher connection hold everything queued now, as an open wait does.
func (r *orderRig) holdAll() { r.s.q.Take(r.s.dir, 1, 99) }

// delivered writes the record the watcher leaves when it hands an order to the agent.
func (r *orderRig) delivered(t *testing.T, it delivery.Routed) {
	t.Helper()
	it.N, it.Chat, it.Time = 1, r.group.String(), orderRigAt.Unix()
	if it.Kind == "" {
		it.Kind = "ORDER"
	}
	text := it.Text
	it.Text = ""
	rec := delivery.Record{Session: 1, Source: it.ID, Group: r.group.String(), Harness: "Claude Code", Text: text, Item: &it}
	if err := delivery.NewStore(r.dir).Begin(rec); err != nil {
		t.Fatal(err)
	}
}

// fire runs one event through the handler and the inbound worker. It returns what the daemon
// logged meanwhile.
func (r *orderRig) fire(t *testing.T, msg *waE2E.Message, fromUser bool) string {
	t.Helper()
	r.last++
	id := "EV" + strconv.Itoa(r.last)
	src := types.MessageSource{Chat: r.group, IsGroup: true, Sender: types.NewJID("62800000001", types.DefaultUserServer), IsFromMe: true}
	if !fromUser {
		src = types.MessageSource{Chat: r.group, IsGroup: true, Sender: types.NewJID("stranger", types.DefaultUserServer)}
	}
	evt := (&events.Message{Info: types.MessageInfo{MessageSource: src, ID: id, Timestamp: orderRigAt}, RawMessage: msg}).UnwrapRaw()
	return captureStderr(t, func() {
		in := newInbound()
		handle := eventHandler(r.s, nil, in, newRecoveries(), make(chan struct{}, 1), make(chan struct{}, 1))
		handle(evt)
		in.finish(time.Now().Add(10*time.Second), false)
	})
}

func (r *orderRig) edit(t *testing.T, target, text string) string {
	t.Helper()
	return r.fire(t, r.cli.BuildEdit(r.group, target, &waE2E.Message{Conversation: proto.String(text)}), true)
}

func (r *orderRig) remove(t *testing.T, target string) string {
	t.Helper()
	return r.fire(t, r.cli.BuildRevoke(r.group, types.EmptyJID, target), true)
}

// printed is the queue as the watcher would print it, one line for each item.
func (r *orderRig) printed(t *testing.T) []string {
	t.Helper()
	out := []string{}
	for _, it := range readQueue(t, r.dir, 1) {
		out = append(out, harnesskit.ReplyLine(it, delivery.Record{Source: it.ID, Text: it.Text}))
	}
	return out
}

// orderLine is how an ORDER item with this id and text prints at the rig's time.
func orderLine(id, text string) string {
	return "ORDER | " + id + " | " + orderRigAt.Local().Format("15:04") + " | " + text
}

// An edit or a delete of a message must reach the server as its own kind of item. It must
// never be read as a new order with empty text. The messages come from whatsmeow's own
// builders, and UnwrapRaw makes the event the way whatsmeow does when it receives one. Two
// orders are held by a watcher, so an edit or a delete of one of them shows up in the queue
// with the words and the original id the handler read.
func TestEditAndDeleteOfAMessageAreRead(t *testing.T) {
	cli := &whatsmeow.Client{}
	text := func(s string) *waE2E.Message { return &waE2E.Message{Conversation: proto.String(s)} }
	reaction := &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("👍"), Key: &waCommon.MessageKey{ID: proto.String("SENT1")}}}
	cases := []struct {
		name  string
		build func(group types.JID) *waE2E.Message
		// queued is the text of the item the event adds to the queue. Empty means it adds none.
		queued string
		// inbox says the message is still handled as an ordinary message.
		inbox bool
	}{
		{"edit with text",
			func(g types.JID) *waE2E.Message { return cli.BuildEdit(g, "ORDER1", text("new words")) },
			"new words (edit of ORDER1)", false},
		{"edit with extended text",
			func(g types.JID) *waE2E.Message {
				return cli.BuildEdit(g, "ORDER1", &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("new words")}})
			},
			"new words (edit of ORDER1)", false},
		{"edit with a caption",
			func(g types.JID) *waE2E.Message {
				return cli.BuildEdit(g, "PHOTO1", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("new caption")}})
			},
			"new caption (edit of PHOTO1)", false},
		{"delete for everyone",
			func(g types.JID) *waE2E.Message { return cli.BuildRevoke(g, types.EmptyJID, "ORDER1") },
			"(deleted ORDER1): the user took this order back", false},
		{"delete with no original id",
			func(g types.JID) *waE2E.Message { return cli.BuildRevoke(g, types.EmptyJID, "") },
			"", false},
		{"edit of a reaction",
			func(g types.JID) *waE2E.Message { return cli.BuildEdit(g, "REACT1", reaction) },
			"", false},
		{"protocol message of another type",
			func(types.JID) *waE2E.Message {
				return &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{Type: waE2E.ProtocolMessage_EPHEMERAL_SETTING.Enum()}}
			},
			"", true},
		{"plain message",
			func(types.JID) *waE2E.Message { return text("do it") },
			"do it", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rig := newOrderRig(t)
			rig.queue(t, delivery.Routed{ID: "ORDER1", Text: "old words"}, delivery.Routed{ID: "PHOTO1", Text: "old caption"})
			rig.holdAll()
			rig.last = 0
			rig.fire(t, c.build(rig.group), true)

			want := []string{orderLine("ORDER1", "old words"), orderLine("PHOTO1", "old caption")}
			if c.queued != "" {
				want = append(want, orderLine("EV1", c.queued))
			}
			if got := rig.printed(t); !slices.Equal(got, want) {
				t.Fatalf("the queue prints\n%q\nwant\n%q", got, want)
			}
			raw, _ := os.ReadFile(filepath.Join(rig.dir, "inbox.jsonl"))
			inbox := strings.Contains(string(raw), `"id":"EV1"`)
			if inbox != c.inbox {
				t.Fatalf("in the inbox: %v, want %v", inbox, c.inbox)
			}
		})
	}
}

// The agent must never act on words the user changed or took back without being told. An
// order still in the queue that no watcher holds changes in place, so no one ever sees the
// old words. Any other order the agent may already have gets a new item that says so. Every
// id the session does not own changes nothing.
func TestAnEditOrDeleteOfAnOrderIsAppliedOrQueued(t *testing.T) {
	const tookBack = "the user took this order back"
	old := delivery.Routed{ID: "ORDER1", Text: "old words"}
	edit := func(r *orderRig, t *testing.T) string { return r.edit(t, "ORDER1", "new words") }
	remove := func(r *orderRig, t *testing.T) string { return r.remove(t, "ORDER1") }
	cases := []struct {
		name  string
		setup func(r *orderRig, t *testing.T)
		act   func(r *orderRig, t *testing.T) string
		want  []string
		// logged is the number of log lines that say a queued order was dropped.
		logged int
	}{
		{"edit of a queued order nobody holds",
			func(r *orderRig, t *testing.T) { r.queue(t, old) }, edit,
			[]string{orderLine("ORDER1", "new words")}, 0},
		{"edit of an order a watcher holds",
			func(r *orderRig, t *testing.T) { r.queue(t, old); r.holdAll() }, edit,
			[]string{orderLine("ORDER1", "old words"), orderLine("EV1", "new words (edit of ORDER1)")}, 0},
		{"edit of an order the agent already has",
			func(r *orderRig, t *testing.T) { r.delivered(t, old) }, edit,
			[]string{orderLine("EV1", "new words (edit of ORDER1)")}, 0},
		{"edit of a queued order that was already handed over",
			func(r *orderRig, t *testing.T) { r.queue(t, old); r.delivered(t, old) }, edit,
			[]string{orderLine("ORDER1", "old words"), orderLine("EV1", "new words (edit of ORDER1)")}, 0},
		{"delete of a queued order nobody holds",
			func(r *orderRig, t *testing.T) { r.queue(t, old, delivery.Routed{ID: "ORDER2", Text: "other"}) }, remove,
			[]string{orderLine("ORDER2", "other")}, 1},
		{"delete of an order a watcher holds",
			func(r *orderRig, t *testing.T) { r.queue(t, old); r.holdAll() }, remove,
			[]string{orderLine("ORDER1", "old words"), orderLine("EV1", "(deleted ORDER1): "+tookBack)}, 0},
		{"delete of an order the agent already has",
			func(r *orderRig, t *testing.T) { r.delivered(t, old) }, remove,
			[]string{orderLine("EV1", "(deleted ORDER1): "+tookBack)}, 0},
		{"edit of an unknown id",
			func(r *orderRig, t *testing.T) { r.queue(t, old) },
			func(r *orderRig, t *testing.T) string { return r.edit(t, "NOPE", "new words") },
			[]string{orderLine("ORDER1", "old words")}, 0},
		{"delete of an unknown id",
			func(r *orderRig, t *testing.T) { r.queue(t, old) },
			func(r *orderRig, t *testing.T) string { return r.remove(t, "NOPE") },
			[]string{orderLine("ORDER1", "old words")}, 0},
		{"delete of a reaction",
			func(r *orderRig, t *testing.T) {
				r.queue(t, old, delivery.Routed{ID: "REACT1", Kind: "REACTION", Text: "👍", Target: "SENT1"})
				r.delivered(t, delivery.Routed{ID: "REACT2", Kind: "REACTION", Text: "👍", Target: "SENT1"})
			},
			func(r *orderRig, t *testing.T) string { return r.remove(t, "REACT1") + r.remove(t, "REACT2") },
			[]string{orderLine("ORDER1", "old words"), "REACTION | REACT1 | " + orderRigAt.Local().Format("15:04") + " | 👍 on SENT1"}, 0},
		{"edit and delete of a message the agent sent",
			func(r *orderRig, t *testing.T) {
				// A relayed order carries the id of the notice the daemon sent, which is the agent's own.
				r.queue(t, old, delivery.Routed{ID: "SENT1", Kind: "ORDER-VIA", Text: "relayed words"})
			},
			func(r *orderRig, t *testing.T) string {
				return r.edit(t, "SENT1", "new words") + r.remove(t, "SENT1")
			},
			[]string{orderLine("ORDER1", "old words"), "ORDER-VIA | SENT1 | " + orderRigAt.Local().Format("15:04") + " | from #0 | relayed words"}, 0},
		{"edit and delete by another sender",
			func(r *orderRig, t *testing.T) { r.queue(t, old) },
			func(r *orderRig, t *testing.T) string {
				return r.fire(t, r.cli.BuildEdit(r.group, "ORDER1", &waE2E.Message{Conversation: proto.String("new words")}), false) +
					r.fire(t, r.cli.BuildRevoke(r.group, types.EmptyJID, "ORDER1"), false)
			},
			[]string{orderLine("ORDER1", "old words")}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rig := newOrderRig(t)
			c.setup(rig, t)
			rig.last = 0
			log := c.act(rig, t)
			if got := rig.printed(t); !slices.Equal(got, c.want) {
				t.Fatalf("the queue prints\n%q\nwant\n%q", got, c.want)
			}
			if got := strings.Count(log, "took back"); got != c.logged {
				t.Fatalf("%d log lines say an order was dropped, want %d; log:\n%s", got, c.logged, log)
			}
			if c.logged == 1 && !strings.Contains(log, "ORDER1") {
				t.Fatalf("the log line does not name the order:\n%s", log)
			}
		})
	}
}

// record writes the line the router leaves in the order record when it queues a text order.
// The relay reads only that record, so the time is the real one, as the relay checks it.
func (r *orderRig) record(t *testing.T, it delivery.Routed) {
	t.Helper()
	it.N, it.Chat, it.Kind = 1, r.group.String(), "ORDER"
	if err := delivery.RecordOrder(r.dir, it, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// The order record is the only source of the words a relay sends. An edit that changes the
// queued order in place must change the record too, and a delete that drops it must drop the
// record, or the relay would hand another session words the user replaced or took back. An edit
// that queues a new item leaves the record as it was, since the agent got the old words.
func TestAnEditOrDeleteInPlaceAlsoChangesTheOrderRecord(t *testing.T) {
	old := delivery.Routed{ID: "ORDER1", Text: "deploy staging"}
	other := delivery.Routed{ID: "ORDER2", Text: "keep me"}
	cases := []struct {
		name  string
		held  bool
		act   func(r *orderRig, t *testing.T)
		want1 string // text the record gives for ORDER1; empty means no entry
	}{
		{"edit in place", false, func(r *orderRig, t *testing.T) { r.edit(t, "ORDER1", "deploy prod") }, "deploy prod"},
		{"delete in place", false, func(r *orderRig, t *testing.T) { r.remove(t, "ORDER1") }, ""},
		{"edit of an order a watcher holds", true, func(r *orderRig, t *testing.T) { r.edit(t, "ORDER1", "deploy prod") }, "deploy staging"},
		{"delete of an order a watcher holds", true, func(r *orderRig, t *testing.T) { r.remove(t, "ORDER1") }, "deploy staging"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rig := newOrderRig(t)
			rig.queue(t, old, other)
			rig.record(t, old)
			rig.record(t, other)
			if c.held {
				rig.holdAll()
			}
			c.act(rig, t)
			got, ok := delivery.DeliveredOrder(rig.dir, 1, "ORDER1", time.Now())
			if ok != (c.want1 != "") || got.Text != c.want1 {
				t.Fatalf("the record gives %q (found %v) for ORDER1, want %q", got.Text, ok, c.want1)
			}
			if got.Text != "" && (got.Chat != rig.group.String() || got.ID != "ORDER1") {
				t.Fatalf("the edited record entry lost its id or chat: %+v", got)
			}
			if o, ok := delivery.DeliveredOrder(rig.dir, 1, "ORDER2", time.Now()); !ok || o.Text != "keep me" {
				t.Fatalf("an order the user did not touch changed in the record: %+v (found %v)", o, ok)
			}
			// A relay of a dropped order is refused with no side effect.
			if c.want1 == "" {
				rig.s.mu.Lock()
				resp := rig.s.relayOrder(context.Background(), relayAsk{from: 1, to: 2, order: "ORDER1"})
				rig.s.mu.Unlock()
				if resp.OK || resp.After != nil || !strings.Contains(resp.Error, "no text order") {
					t.Fatalf("a relay of a deleted order was not refused: %+v", resp)
				}
			}
		})
	}
}

// A photo order keeps its saved-file tag when its caption changes, or the agent would lose the
// picture. A caption cleared to nothing is ignored, so an order never turns into an empty one.
// An event WhatsApp delivers twice tells the agent once.
func TestEditOfAPhotoOrderKeepsItsTagAndOddEventsAreSafe(t *testing.T) {
	t.Run("caption edit keeps the tag", func(t *testing.T) {
		rig := newOrderRig(t)
		rig.queue(t, delivery.Routed{ID: "PHOTO1", Text: "[image /media/p.jpg] old caption"})
		rig.edit(t, "PHOTO1", "new caption")
		if got, want := rig.printed(t), []string{orderLine("PHOTO1", "[image /media/p.jpg] new caption")}; !slices.Equal(got, want) {
			t.Fatalf("the queue prints\n%q\nwant\n%q", got, want)
		}
	})
	t.Run("an edit to no words changes nothing", func(t *testing.T) {
		rig := newOrderRig(t)
		rig.queue(t, delivery.Routed{ID: "ORDER1", Text: "old words"})
		rig.holdAll()
		log := rig.edit(t, "ORDER1", "")
		if got, want := rig.printed(t), []string{orderLine("ORDER1", "old words")}; !slices.Equal(got, want) {
			t.Fatalf("the queue prints\n%q\nwant\n%q", got, want)
		}
		if !strings.Contains(log, "ORDER1") {
			t.Fatalf("the ignored edit left no log line:\n%s", log)
		}
	})
	t.Run("one event twice queues one item", func(t *testing.T) {
		rig := newOrderRig(t)
		rig.queue(t, delivery.Routed{ID: "ORDER1", Text: "old words"})
		rig.holdAll()
		rig.edit(t, "ORDER1", "new words")
		rig.last--
		rig.edit(t, "ORDER1", "new words")
		want := []string{orderLine("ORDER1", "old words"), orderLine("EV1", "new words (edit of ORDER1)")}
		if got := rig.printed(t); !slices.Equal(got, want) {
			t.Fatalf("the queue prints\n%q\nwant\n%q", got, want)
		}
	})
}

// A held package is one item with the user's messages inside it. A member the user changes
// follows the same rule as a single order: in place while nothing holds the package, a new
// item once a watcher or the agent has it.
func TestEditOrDeleteOfAHeldPackageMember(t *testing.T) {
	pack := func() delivery.Routed {
		member := func(id, text string) delivery.Routed { return delivery.Routed{N: 1, Kind: "ORDER", ID: id, Text: text} }
		return delivery.Routed{ID: "C", Text: "third", Members: []delivery.Routed{member("A", "first"), member("B", "second"), member("C", "third")}}
	}
	// texts is each member's words, and the package's own words, from the queue file.
	texts := func(t *testing.T, r *orderRig) []string {
		t.Helper()
		var out []string
		for _, it := range readQueue(t, r.dir, 1) {
			for _, m := range it.Members {
				out = append(out, m.Text)
			}
			out = append(out, "="+it.Text)
		}
		return out
	}
	t.Run("edit of a middle member changes it in place", func(t *testing.T) {
		rig := newOrderRig(t)
		rig.queue(t, pack())
		rig.edit(t, "B", "better")
		if got, want := texts(t, rig), []string{"first", "better", "third", "=third"}; !slices.Equal(got, want) {
			t.Fatalf("the package holds %q, want %q", got, want)
		}
	})
	t.Run("edit of the last member changes the package words too", func(t *testing.T) {
		rig := newOrderRig(t)
		rig.queue(t, pack())
		rig.edit(t, "C", "last words")
		if got, want := texts(t, rig), []string{"first", "second", "last words", "=last words"}; !slices.Equal(got, want) {
			t.Fatalf("the package holds %q, want %q", got, want)
		}
	})
	t.Run("delete of a member takes it out and logs it", func(t *testing.T) {
		rig := newOrderRig(t)
		rig.queue(t, pack())
		log := rig.remove(t, "B")
		if got, want := texts(t, rig), []string{"first", "third", "=third"}; !slices.Equal(got, want) {
			t.Fatalf("the package holds %q, want %q", got, want)
		}
		if strings.Count(log, "took back") != 1 || !strings.Contains(log, "B") {
			t.Fatalf("log:\n%s", log)
		}
	})
	t.Run("delete of every member drops the package", func(t *testing.T) {
		rig := newOrderRig(t)
		rig.queue(t, pack())
		rig.remove(t, "A")
		rig.remove(t, "B")
		log := rig.remove(t, "C")
		if got := texts(t, rig); len(got) != 0 {
			t.Fatalf("the queue still holds %q", got)
		}
		if strings.Count(log, "took back") != 1 {
			t.Fatalf("log:\n%s", log)
		}
	})
	t.Run("delete of the last member keeps the package words in step", func(t *testing.T) {
		rig := newOrderRig(t)
		rig.queue(t, pack())
		rig.remove(t, "C")
		if got, want := texts(t, rig), []string{"first", "second", "=second"}; !slices.Equal(got, want) {
			t.Fatalf("the package holds %q, want %q", got, want)
		}
	})
	t.Run("a package a watcher holds gets a new item", func(t *testing.T) {
		rig := newOrderRig(t)
		rig.queue(t, pack())
		rig.holdAll()
		rig.edit(t, "B", "better")
		rig.remove(t, "A")
		if got, want := texts(t, rig), []string{"first", "second", "third", "=third", "=better (edit of B)", "=(deleted A): the user took this order back"}; !slices.Equal(got, want) {
			t.Fatalf("the queue holds %q, want %q", got, want)
		}
	})
	t.Run("a package the agent has gets a new item", func(t *testing.T) {
		rig := newOrderRig(t)
		rig.delivered(t, pack())
		rig.edit(t, "B", "better")
		rig.remove(t, "A")
		want := []string{orderLine("EV1", "better (edit of B)"), orderLine("EV2", "(deleted A): the user took this order back")}
		if got := rig.printed(t); !slices.Equal(got, want) {
			t.Fatalf("the queue prints\n%q\nwant\n%q", got, want)
		}
	})
}

// A message still pending in a /hold is in no queue and no watcher has it, so a change by the
// user lands in the hold, and the package sent later has the right words.
func TestEditOrDeleteOfAMessageStillPendingInAHold(t *testing.T) {
	setup := func(t *testing.T) *orderRig {
		t.Helper()
		rig := newOrderRig(t)
		pending := []delivery.Routed{
			{N: 1, Chat: rig.group.String(), Kind: "ORDER", ID: "A", Text: "first"},
			{N: 1, Chat: rig.group.String(), Kind: "ORDER", ID: "B", Text: "second"},
		}
		rig.s.mu.Lock()
		err := delivery.SaveHold(rig.s.dir, rig.group.String(), delivery.InboundHold{Active: true, Session: 1, Seen: map[string]bool{}, Pending: pending})
		rig.s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		return rig
	}
	pendingTexts := func(t *testing.T, r *orderRig) []string {
		t.Helper()
		h, err := r.s.q.ReadHold(r.s.dir, r.group.String())
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, p := range h.Pending {
			out = append(out, p.Text)
		}
		return out
	}
	t.Run("edit changes the pending message", func(t *testing.T) {
		rig := setup(t)
		rig.edit(t, "A", "better")
		if got, want := pendingTexts(t, rig), []string{"better", "second"}; !slices.Equal(got, want) {
			t.Fatalf("pending %q, want %q", got, want)
		}
		if got := rig.printed(t); len(got) != 0 {
			t.Fatalf("the edit reached the queue: %q", got)
		}
	})
	t.Run("delete takes the pending message out and logs it", func(t *testing.T) {
		rig := setup(t)
		log := rig.remove(t, "A")
		if got, want := pendingTexts(t, rig), []string{"second"}; !slices.Equal(got, want) {
			t.Fatalf("pending %q, want %q", got, want)
		}
		if strings.Count(log, "took back") != 1 || !strings.Contains(log, "A") {
			t.Fatalf("log:\n%s", log)
		}
		if got := rig.printed(t); len(got) != 0 {
			t.Fatalf("the delete reached the queue: %q", got)
		}
	})
	t.Run("an id the hold does not have changes nothing", func(t *testing.T) {
		rig := setup(t)
		rig.edit(t, "NOPE", "better")
		rig.remove(t, "NOPE")
		if got, want := pendingTexts(t, rig), []string{"first", "second"}; !slices.Equal(got, want) {
			t.Fatalf("pending %q, want %q", got, want)
		}
	})
}
