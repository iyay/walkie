package app

import (
	"errors"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/wire"
)

const (
	noteSelfChat  = "62800000001@s.whatsapp.net"
	noteSelfGroup = "120363000000000003@g.us"
)

// noteRig is a linked daemon with one session group, so a test can see that a note never goes
// to the group.
func noteRig(t *testing.T) (*server, *fakeWA) {
	t.Helper()
	s, wa, _ := newTestServer(t)
	if err := clienv.SaveGroups(s.dir, map[string]bool{noteSelfGroup: true}, ""); err != nil {
		t.Fatal(err)
	}
	return s, wa
}

// The note goes to the account's own chat whatever target the request carries: none, a group
// walkie made, another person, or a broadcast.
func TestNoteSelfGoesOnlyToTheOwnChat(t *testing.T) {
	for name, to := range map[string]string{
		"no target":      "",
		"a walkie group": noteSelfGroup,
		"another person": "62812345678@s.whatsapp.net",
		"a broadcast":    "status@broadcast",
	} {
		t.Run(name, func(t *testing.T) {
			s, wa := noteRig(t)
			got := s.handle(wire.Request{Cmd: "note-self", To: to, Text: "hello there"})
			if !got.OK {
				t.Fatalf("note-self answered %+v", got)
			}
			if len(wa.sent) != 1 || wa.sent[0] != "text "+noteSelfChat+" hello there" {
				t.Fatalf("sent %q, want one text to the own chat", wa.sent)
			}
		})
	}
}

// A text with nothing in it, one too long, an unlinked or other account and a refused send all end
// with NOT SENT, and only the refused send reached WhatsApp at all.
func TestNoteSelfRefusals(t *testing.T) {
	cases := map[string]struct {
		tune  func(wa *fakeWA)
		text  string
		tried int
	}{
		"empty text":          {text: "  \n"},
		"too long":            {text: strings.Repeat("a", wire.MaxText+1)},
		"unlinked account":    {tune: func(wa *fakeWA) { wa.user = "" }, text: "hi"},
		"another account":     {tune: func(wa *fakeWA) { wa.user = "62812345678@s.whatsapp.net" }, text: "hi"},
		"WhatsApp refuses it": {tune: func(wa *fakeWA) { wa.sendErr = errors.New("refused") }, text: "hi", tried: 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, wa := noteRig(t)
			if tc.tune != nil {
				tc.tune(wa)
			}
			got := s.handle(wire.Request{Cmd: "note-self", Text: tc.text})
			if got.OK || !strings.Contains(got.Error, "NOT SENT") {
				t.Fatalf("answered %+v, want NOT SENT", got)
			}
			if len(wa.sent) != tc.tried {
				t.Fatalf("sent %q, want %d tries", wa.sent, tc.tried)
			}
		})
	}
}

// A note takes a send slot like any other text, so the eleventh in a burst is refused.
func TestNoteSelfRefusesPastTheSendLimit(t *testing.T) {
	s, wa := noteRig(t)
	for i := 0; i < 10; i++ {
		if got := s.handle(wire.Request{Cmd: "note-self", Text: "hello"}); !got.OK {
			t.Fatalf("note %d answered %+v", i+1, got)
		}
	}
	got := s.handle(wire.Request{Cmd: "note-self", Text: "hello"})
	if got.OK || got.Error != "NOT SENT: too many messages just now, try again soon" {
		t.Fatalf("note past the limit answered %+v", got)
	}
	if len(wa.sent) != 10 {
		t.Fatalf("sent %d texts, want 10", len(wa.sent))
	}
}

// The note request opens nothing else: a plain send to the own chat is still refused, and a
// message in the own chat is still dropped before the inbox.
func TestNoteSelfLeavesTheOwnChatClosedOtherwise(t *testing.T) {
	s, wa := noteRig(t)
	if got := s.handle(wire.Request{Cmd: "send", To: noteSelfChat, Text: "arbitrary"}); got.OK {
		t.Fatalf("a plain send to the own chat was taken: %+v", got)
	}
	if len(wa.sent) != 0 {
		t.Fatalf("sent %q", wa.sent)
	}
	if delivery.KeepIncoming(noteSelfChat, map[string]bool{noteSelfGroup: true}) {
		t.Fatal("a message in the own chat would be kept")
	}
}

// The old announce request is gone, so nothing can send to the Announcement through it.
func TestAnnounceRequestIsGone(t *testing.T) {
	s, wa := noteRig(t)
	if got := s.handle(wire.Request{Cmd: "announce", Text: "hello"}); got.OK {
		t.Fatalf("announce still answered %+v", got)
	}
	if len(wa.sent) != 0 {
		t.Fatalf("sent %q", wa.sent)
	}
}

// A linked device reports its own JID with a device part. The note still goes to the plain
// own chat, the one the phone shows as Message yourself.
func TestNoteSelfDropsTheDevicePart(t *testing.T) {
	s, wa := noteRig(t)
	wa.user = "62800000001:12@s.whatsapp.net"
	if got := s.handle(wire.Request{Cmd: "note-self", Text: "hello"}); !got.OK {
		t.Fatalf("note-self answered %+v", got)
	}
	if len(wa.sent) != 1 || wa.sent[0] != "text "+noteSelfChat+" hello" {
		t.Fatalf("sent %q, want the own chat without the device part", wa.sent)
	}
}
