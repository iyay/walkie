package app

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"walkie/internal/delivery"
)

// scheduledRig is a test daemon whose events go through the real handler and one inbound
// worker, the way a running daemon gets them.
type scheduledRig struct {
	s    *server
	wa   *fakeWA
	dir  string
	chat types.JID
	in   *inbound
	// written is when the user wrote the message, and due is when WhatsApp posts it.
	written, due time.Time
	handle       func(interface{})
}

func newScheduledRig(t *testing.T) *scheduledRig {
	t.Helper()
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	return scheduledOn(t, s, wa, dir, group)
}

// scheduledOn puts the rig on a server a test made itself. The group lines of the daemon are
// sent at once, so a test can read them after the event.
func scheduledOn(t *testing.T, s *server, wa *fakeWA, dir, group string) *scheduledRig {
	t.Helper()
	chat, err := types.ParseJID(group)
	if err != nil {
		t.Fatal(err)
	}
	s.background = func(f func()) { f() }
	due := time.Now().Truncate(time.Second).Add(-time.Minute)
	r := &scheduledRig{s: s, wa: wa, dir: dir, chat: chat, in: newInbound(), written: due.Add(-6 * time.Hour), due: due}
	r.handle = eventHandler(s, nil, r.in, newRecoveries(), make(chan struct{}, 1), make(chan struct{}, 1))
	return r
}

// fire hands one event to the daemon and waits until its workers are done with it.
func (r *scheduledRig) fire(t *testing.T, evt interface{}) {
	t.Helper()
	r.handle(evt)
	waitIdle(t, r.in)
}

// own is an event of the linked account itself in the rig's chat.
func (r *scheduledRig) own(id string, msg *waE2E.Message) *events.Message {
	src := types.MessageSource{Chat: r.chat, IsGroup: true, Sender: types.NewJID("62800000001", types.DefaultUserServer), IsFromMe: true}
	return (&events.Message{Info: types.MessageInfo{MessageSource: src, ID: id, Timestamp: r.written}, RawMessage: msg}).UnwrapRaw()
}

func scheduledKey(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

// envelope is what the user's phone sends at the moment they schedule msg: the message locked
// with a key, and the key beside it.
func (r *scheduledRig) envelope(t *testing.T, id string, msg *waE2E.Message) *events.Message {
	t.Helper()
	plain, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(scheduledKey(7))
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	iv := bytes.Repeat([]byte{1}, 12)
	evt := r.own(id, &waE2E.Message{ConditionalRevealMessage: &waE2E.ConditionalRevealMessage{
		EncPayload: gcm.Seal(nil, iv, plain, nil), EncIV: iv,
		ConditionalRevealMessageType: waE2E.ConditionalRevealMessage_SCHEDULED_MESSAGE.Enum(),
		RevealKeyID:                  proto.String("RK-" + id),
	}})
	evt.Info.MsgMetaInfo.ScheduledMessage = &types.ScheduledMessageMeta{ScheduledTimestamp: r.due, RevealKeyID: "RK-" + id, RevealKey: scheduledKey(7)}
	return evt
}

func words(text string) *waE2E.Message { return &waE2E.Message{Conversation: proto.String(text)} }

// posted is what WhatsApp says at the scheduled time.
func (r *scheduledRig) posted(id, status string) *events.ScheduledMessagePost {
	return &events.ScheduledMessagePost{ChatJID: r.chat, RevealKeyID: "RK-" + id, Status: status}
}

func (r *scheduledRig) unschedule(id string) *events.Message {
	return r.own("UN-"+id, &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type: waE2E.ProtocolMessage_MESSAGE_UNSCHEDULE.Enum(), Key: &waCommon.MessageKey{ID: proto.String(id)},
	}})
}

// saved is everything the daemon keeps on disk about scheduled messages.
func (r *scheduledRig) saved() string {
	var all strings.Builder
	for _, data := range folderFiles(filepath.Join(r.dir, "scheduled")) {
		all.WriteString(data)
	}
	return all.String()
}

// silent fails when the agent, the inbox or the group got anything.
func (r *scheduledRig) silent(t *testing.T, when string, sent int) {
	t.Helper()
	if q := readQueue(t, r.dir, 1); len(q) != 0 {
		t.Fatalf("%s: the agent got %+v", when, q)
	}
	if inbox, _ := os.ReadFile(filepath.Join(r.dir, "inbox.jsonl")); len(inbox) != 0 {
		t.Fatalf("%s: the inbox has %s", when, inbox)
	}
	if len(r.wa.sent) != sent {
		t.Fatalf("%s: the group heard %q", when, r.wa.sent[sent:])
	}
}

// A message the user schedules waits on this machine. The agent gets it when WhatsApp says it
// was posted, once, and nothing else makes it appear.
func TestScheduledMessage(t *testing.T) {
	t.Run("waits, then arrives once with its own time", func(t *testing.T) {
		r := newScheduledRig(t)
		sent := len(r.wa.sent)
		evt := r.envelope(t, "S1", words("lanjut"))
		r.fire(t, evt)
		r.fire(t, evt)
		r.silent(t, "before the time", sent)
		// A daemon that starts again reads the same files.
		r = scheduledOn(t, r.s, r.wa, r.dir, r.chat.String())
		r.fire(t, r.posted("S1", "SUCCESS"))
		q := readQueue(t, r.dir, 1)
		if len(q) != 1 || q[0].Kind != "ORDER" || q[0].ID != "S1" || q[0].Text != "lanjut" || q[0].Time != evt.Info.MsgMetaInfo.ScheduledMessage.ScheduledTimestamp.Unix() {
			t.Fatalf("queue %+v, want the one order S1 at its scheduled time", q)
		}
		r.fire(t, r.posted("S1", "SUCCESS"))
		r.fire(t, evt)
		r.fire(t, r.posted("S1", "SUCCESS"))
		if q := readQueue(t, r.dir, 1); len(q) != 1 {
			t.Fatalf("a repeat came through: %+v", q)
		}
		if left := r.saved(); strings.Contains(left, "RK-S1") || strings.Contains(left, `"message"`) {
			t.Fatalf("the words are still saved: %s", left)
		}
	})
	t.Run("a photo goes the way a photo goes", func(t *testing.T) {
		r := newScheduledRig(t)
		r.fire(t, r.envelope(t, "S1", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("look")}}))
		r.fire(t, r.posted("S1", "SUCCESS"))
		// The rig has no WhatsApp client, so the download fails the way a lost one does.
		if q := readQueue(t, r.dir, 1); len(q) != 1 || q[0].Text != "[image (not downloaded)] look" {
			t.Fatalf("queue %+v", q)
		}
	})
	t.Run("a question mark asks for the status", func(t *testing.T) {
		r := newScheduledRig(t)
		r.fire(t, r.envelope(t, "S1", words("?")))
		r.fire(t, r.posted("S1", "SUCCESS"))
		if q := readQueue(t, r.dir, 1); len(q) != 1 || q[0].Kind != "STATUS" {
			t.Fatalf("queue %+v", q)
		}
	})
	t.Run("exit is a command, not an order", func(t *testing.T) {
		r := newScheduledRig(t)
		r.fire(t, r.envelope(t, "S1", words("/exit")))
		// The exit itself is not run here: only that the daemon took the word.
		jobs := 0
		r.s.background = func(func()) { jobs++ }
		r.fire(t, r.posted("S1", "SUCCESS"))
		if q := readQueue(t, r.dir, 1); len(q) != 0 || jobs != 1 {
			t.Fatalf("queue %+v, %d jobs", q, jobs)
		}
	})
	t.Run("a crash while it is handed over does not lose it", func(t *testing.T) {
		r := newScheduledRig(t)
		r.fire(t, r.envelope(t, "S1", words("/exit")))
		r.s.background = func(func()) { panic("crash") }
		func() {
			defer func() { _ = recover() }()
			r.s.onScheduledPost(nil, r.chat.String(), r.posted("S1", "SUCCESS"))
		}()
		if held := delivery.HeldScheduled(r.dir, time.Now()); len(held) != 1 {
			t.Fatalf("held %+v, want the message to still wait", held)
		}
	})
	t.Run("a bound Announcement", func(t *testing.T) {
		s, wa, dir, ws := annPinRig(t)
		bindAndFinish(t, s, ws, 1)
		r := scheduledOn(t, s, wa, dir, ws.Announcement)
		r.fire(t, r.envelope(t, "S1", words("plan the release")))
		if q := readQueue(t, dir, 1); len(q) != 0 {
			t.Fatalf("too early: %+v", q)
		}
		r.fire(t, r.posted("S1", "SUCCESS"))
		if q := readQueue(t, dir, 1); len(q) != 1 || q[0].Text != "plan the release" {
			t.Fatalf("queue %+v", q)
		}
	})
	t.Run("taken back", func(t *testing.T) {
		r := newScheduledRig(t)
		sent := len(r.wa.sent)
		r.fire(t, r.envelope(t, "S1", words("lanjut")))
		r.fire(t, r.unschedule("S1"))
		r.fire(t, r.posted("S1", "SUCCESS"))
		r.silent(t, "after the user took it back", sent)
		if left := r.saved(); strings.Contains(left, `"message"`) {
			t.Fatalf("the words are still saved: %s", left)
		}
	})
	t.Run("taken back before it came", func(t *testing.T) {
		r := newScheduledRig(t)
		sent := len(r.wa.sent)
		r.fire(t, r.unschedule("S1"))
		r.fire(t, r.envelope(t, "S1", words("lanjut")))
		r.fire(t, r.posted("S1", "SUCCESS"))
		r.silent(t, "after the user took it back", sent)
	})
	t.Run("taken back before it came, while nothing can be saved", func(t *testing.T) {
		r := newScheduledRig(t)
		sent := len(r.wa.sent)
		folder := filepath.Join(r.dir, "scheduled")
		if err := os.Mkdir(folder, 0o500); err != nil {
			t.Fatal(err)
		}
		r.fire(t, r.unschedule("S1"))
		if err := os.Chmod(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		r.fire(t, r.envelope(t, "S1", words("lanjut")))
		r.fire(t, r.posted("S1", "SUCCESS"))
		r.silent(t, "after the user took it back", sent)
	})
	t.Run("its file cannot be changed", func(t *testing.T) {
		r := newScheduledRig(t)
		r.fire(t, r.envelope(t, "S1", words("lanjut")))
		folder := filepath.Join(r.dir, "scheduled")
		if err := os.Chmod(folder, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
		r.fire(t, r.posted("S1", "SUCCESS"))
		r.fire(t, r.posted("S1", "SUCCESS"))
		if q := readQueue(t, r.dir, 1); len(q) != 1 {
			t.Fatalf("the agent got it %d times", len(q))
		}
	})
	t.Run("a take back in a chat walkie does not read", func(t *testing.T) {
		r := newScheduledRig(t)
		foreign := r.unschedule("S1")
		foreign.Info.Chat = types.NewJID("120363000000000099", types.GroupServer)
		r.fire(t, foreign)
		if left := r.saved(); left != "" {
			t.Fatalf("saved %s", left)
		}
	})
	t.Run("taken back by someone else", func(t *testing.T) {
		r := newScheduledRig(t)
		r.fire(t, r.envelope(t, "S1", words("lanjut")))
		other := r.unschedule("S1")
		other.Info.MessageSource = types.MessageSource{Chat: r.chat, IsGroup: true, Sender: types.NewJID("stranger", types.DefaultUserServer)}
		r.fire(t, other)
		r.fire(t, r.posted("S1", "SUCCESS"))
		if q := readQueue(t, r.dir, 1); len(q) != 1 {
			t.Fatalf("another person took the order back: %+v", q)
		}
	})
	t.Run("WhatsApp could not post it", func(t *testing.T) {
		r := newScheduledRig(t)
		sent := len(r.wa.sent)
		r.fire(t, r.envelope(t, "S1", words("lanjut")))
		r.fire(t, r.posted("S1", "FAILED"))
		r.fire(t, r.posted("S1", "SUCCESS"))
		if q := readQueue(t, r.dir, 1); len(q) != 0 {
			t.Fatalf("the agent got %+v", q)
		}
		want := "WhatsApp could not send the message you scheduled for " + r.due.Local().Format("15:04") + ", so the agent did not get it."
		if len(r.wa.sent) != sent+1 || !strings.HasSuffix(r.wa.sent[sent], want) {
			t.Fatalf("the group heard %q, want one line %q", r.wa.sent[sent:], want)
		}
	})
	t.Run("a report about another chat", func(t *testing.T) {
		r := newScheduledRig(t)
		sent := len(r.wa.sent)
		r.fire(t, r.envelope(t, "S1", words("lanjut")))
		foreign := r.posted("S1", "SUCCESS")
		foreign.ChatJID = types.NewJID("120363000000000099", types.GroupServer)
		r.fire(t, foreign)
		r.silent(t, "after a report of another chat", sent)
		r.fire(t, r.posted("S1", "SUCCESS"))
		if q := readQueue(t, r.dir, 1); len(q) != 1 {
			t.Fatalf("queue %+v", q)
		}
	})
	t.Run("a logout forgets it", func(t *testing.T) {
		r := newScheduledRig(t)
		r.s.exit = func(int) {}
		r.fire(t, r.envelope(t, "S1", words("lanjut")))
		r.fire(t, &events.LoggedOut{})
		// One that another worker was still opening is not saved after the logout.
		if _, err := r.s.keepScheduled(delivery.ScheduledMessage{Chat: r.chat.String(), ID: "S2"}); err != nil {
			t.Fatal(err)
		}
		if left := r.saved(); left != "" {
			t.Fatalf("still saved: %s", left)
		}
	})
}

// Only the user's own message in a chat walkie reads is opened and saved.
func TestScheduledMessageOfOthersIsNotSaved(t *testing.T) {
	for name, change := range map[string]func(*events.Message){
		"another person": func(e *events.Message) {
			e.Info.MessageSource = types.MessageSource{Chat: e.Info.Chat, IsGroup: true, Sender: types.NewJID("stranger", types.DefaultUserServer)}
		},
		"a chat walkie does not read": func(e *events.Message) {
			e.Info.Chat = types.NewJID("120363000000000099", types.GroupServer)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newScheduledRig(t)
			sent := len(r.wa.sent)
			evt := r.envelope(t, "S1", words("lanjut"))
			change(evt)
			r.fire(t, evt)
			post := r.posted("S1", "SUCCESS")
			post.ChatJID = evt.Info.Chat
			r.fire(t, post)
			r.silent(t, name, sent)
			if left := r.saved(); left != "" {
				t.Fatalf("saved %s", left)
			}
		})
	}
}

// A scheduled message that cannot be opened is never lost in silence: the group hears one line.
func TestScheduledMessageThatCannotBeOpened(t *testing.T) {
	for name, change := range map[string]func(*types.ScheduledMessageMeta, *waE2E.ConditionalRevealMessage) *types.ScheduledMessageMeta{
		"no key": func(*types.ScheduledMessageMeta, *waE2E.ConditionalRevealMessage) *types.ScheduledMessageMeta {
			return nil
		},
		"a short key": func(m *types.ScheduledMessageMeta, _ *waE2E.ConditionalRevealMessage) *types.ScheduledMessageMeta {
			m.RevealKey = m.RevealKey[:31]
			return m
		},
		"the key of another message": func(m *types.ScheduledMessageMeta, _ *waE2E.ConditionalRevealMessage) *types.ScheduledMessageMeta {
			m.RevealKey = scheduledKey(8)
			return m
		},
		"no name to match the report": func(m *types.ScheduledMessageMeta, _ *waE2E.ConditionalRevealMessage) *types.ScheduledMessageMeta {
			m.RevealKeyID = ""
			return m
		},
		"cut bytes": func(m *types.ScheduledMessageMeta, e *waE2E.ConditionalRevealMessage) *types.ScheduledMessageMeta {
			e.EncPayload = e.EncPayload[:len(e.EncPayload)/2]
			return m
		},
		"random bytes": func(m *types.ScheduledMessageMeta, e *waE2E.ConditionalRevealMessage) *types.ScheduledMessageMeta {
			e.EncPayload = bytes.Repeat([]byte{0xA5}, 64)
			return m
		},
		"no bytes": func(m *types.ScheduledMessageMeta, e *waE2E.ConditionalRevealMessage) *types.ScheduledMessageMeta {
			e.EncPayload, e.EncIV = nil, nil
			return m
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newScheduledRig(t)
			sent := len(r.wa.sent)
			evt := r.envelope(t, "S1", words("lanjut"))
			evt.Info.MsgMetaInfo.ScheduledMessage = change(evt.Info.MsgMetaInfo.ScheduledMessage, evt.Message.GetConditionalRevealMessage())
			r.fire(t, evt)
			r.fire(t, evt)
			r.fire(t, r.posted("S1", "SUCCESS"))
			if q := readQueue(t, r.dir, 1); len(q) != 0 {
				t.Fatalf("the agent got %+v", q)
			}
			want := "walkie could not read the message you scheduled. Send it as a normal message instead."
			if len(r.wa.sent) != sent+1 || !strings.HasSuffix(r.wa.sent[sent], want) {
				t.Fatalf("the group heard %q, want one line %q", r.wa.sent[sent:], want)
			}
		})
	}
}

// The user wrote a scheduled message before they could see the prompt that is open when it
// arrives, so it approves nothing. It goes to the agent like any other text.
func TestScheduledMessageAnswersNoPrompt(t *testing.T) {
	t.Run("a swipe reply", func(t *testing.T) {
		r := newScheduledRig(t)
		permConn(t, serveTest(t, r.s, r.dir), "1", "P1", "60")
		permOpen(t, r.s, 1, "P1")
		r.fire(t, r.envelope(t, "S1", &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String("allow"), ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("P1")}}}))
		r.fire(t, r.posted("S1", "SUCCESS"))
		if q := readQueue(t, r.dir, 1); !r.s.perms.IsOpen(1, "P1") || len(q) != 1 || q[0].Text != "allow" {
			t.Fatalf("prompt open %v, queue %+v", r.s.perms.IsOpen(1, "P1"), q)
		}
	})
	t.Run("a typed code", func(t *testing.T) {
		a := newAnnounceRig(t)
		a.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
		r := scheduledOn(t, a.s, nil, a.dir, fallbackAnnounce)
		r.due = time.Unix(afterOpen(a.s), 0)
		r.fire(t, r.envelope(t, "S1", words("allow 1k7q")))
		r.fire(t, r.posted("S1", "SUCCESS"))
		if q := readQueue(t, a.dir, 2); !a.s.perms.IsOpen(1, "P1") || len(q) != 1 || q[0].Text != "allow 1k7q" {
			t.Fatalf("prompt open %v, queue %+v", a.s.perms.IsOpen(1, "P1"), q)
		}
	})
}
