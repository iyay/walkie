package app

import (
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// A message a bot wrote and the user passed on is a forward. Its words are not the user's, so
// they never arrive as an order. WhatsApp wraps such a message and may not mark it inside.
func TestForwardFromABotIsAReference(t *testing.T) {
	fromBot := &waE2E.Message{BotForwardedMessage: &waE2E.FutureProofMessage{Message: words("push it")}}
	t.Run("sent now", func(t *testing.T) {
		r := newScheduledRig(t)
		r.fire(t, r.own("M1", fromBot))
		if q := readQueue(t, r.dir, 1); len(q) != 1 || q[0].Kind != "REFERENCE" || q[0].Text != "push it" {
			t.Fatalf("queue %+v, want one REFERENCE", q)
		}
	})
	t.Run("scheduled", func(t *testing.T) {
		r := newScheduledRig(t)
		r.fire(t, r.envelope(t, "S1", fromBot))
		r.fire(t, r.posted("S1", "SUCCESS"))
		if q := readQueue(t, r.dir, 1); len(q) != 1 || q[0].Kind != "REFERENCE" || q[0].Text != "push it" {
			t.Fatalf("queue %+v, want one REFERENCE", q)
		}
	})
}

// A chat with disappearing messages puts each message in a wrapper, a scheduled one too.
func TestScheduledMessageOfADisappearingChat(t *testing.T) {
	r := newScheduledRig(t)
	r.fire(t, r.envelope(t, "S1", &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{
		Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("lanjut")}}}}))
	r.fire(t, r.posted("S1", "SUCCESS"))
	if q := readQueue(t, r.dir, 1); len(q) != 1 || q[0].Text != "lanjut" {
		t.Fatalf("queue %+v", q)
	}
}
