package chatgroups

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

// announceWA names the linked account, the one thing a reaction asks the connection.
type announceWA struct {
	whatsapp.Service
	user, lid string
}

func (f announceWA) Self() (string, string) { return f.user, f.lid }

// announceDecoder stands in for WhatsApp's own reaction decryption. calls counts the tries,
// and limit keeps how long the last try was given.
type announceDecoder struct {
	reaction *waE2E.ReactionMessage
	err      error
	calls    *int
	limit    *time.Duration
}

func (f announceDecoder) DecryptReaction(ctx context.Context, _ *events.Message) (*waE2E.ReactionMessage, error) {
	*f.calls++
	if deadline, ok := ctx.Deadline(); ok && f.limit != nil {
		*f.limit = time.Until(deadline)
	}
	return f.reaction, f.err
}

const (
	announceChat = "120363000000000903"
	announceMe   = "62800000001@s.whatsapp.net"
)

// announceState is a state folder whose workspace binds announceChat to dispatcher session 2.
func announceState(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	w := workspaces.Workspace{ID: "ws_ab12cd34ef56ab79", Root: t.TempDir(), Name: "proj", Kind: "dir", Community: "120363000000000901@g.us", Announcement: announceChat + "@g.us", DispatcherSession: 2}
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	d := statedir.SessionDir(dir, 2)
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{workspaces.File: w.ID + "\n", "group": "120363000000000905@g.us\n", "role": "dispatcher\n"} {
		if err := statedir.WriteFile(filepath.Join(d, name), body); err != nil {
			t.Fatal(err)
		}
	}
	clienv.TouchSeen(d)
	return dir
}

// encryptedReaction builds the envelope WhatsApp hands over for an encrypted reaction. The id
// of the message it answers rides outside the encrypted part.
func encryptedReaction(chat, sender, target string) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: types.NewJID(chat, types.GroupServer), Sender: types.NewJID(sender, types.DefaultUserServer)},
			ID:            "RX1",
			Timestamp:     time.Now(),
		},
		Message: &waE2E.Message{EncReactionMessage: &waE2E.EncReactionMessage{TargetMessageKey: &waCommon.MessageKey{ID: proto.String(target)}}},
	}
}

func TestEncryptedReactionDecodesOnlyAnAnnouncementReaction(t *testing.T) {
	ctx := context.Background()
	dir := announceState(t)
	wa := announceWA{user: announceMe}
	calls := 0
	var limit time.Duration
	good := announceDecoder{reaction: &waE2E.ReactionMessage{Text: proto.String("👍")}, calls: &calls, limit: &limit}

	m, ok := EncryptedReaction(ctx, wa, dir, good, encryptedReaction(announceChat, "62800000001", "OWN1"))
	if !ok || m.Chat != announceChat+"@g.us" || m.ID != "RX1" || m.Target != "OWN1" || m.Text != "👍" || m.Other {
		t.Fatalf("own reaction %+v %v", m, ok)
	}
	// One decode may wait at most reactionTimeout, so a stuck one cannot hold the worker forever.
	if limit <= 0 || limit > reactionTimeout {
		t.Fatalf("the decode was given %v, want at most %v", limit, reactionTimeout)
	}
	if m, ok := EncryptedReaction(ctx, wa, dir, good, encryptedReaction(announceChat, "628111111111", "OWN1")); !ok || !m.Other {
		t.Fatalf("a member's reaction %+v %v", m, ok)
	}
	if _, ok := EncryptedReaction(ctx, wa, dir, good, encryptedReaction(announceChat, "62800000001", "")); ok {
		t.Fatal("a reaction with no target was accepted")
	}
	plain := encryptedReaction(announceChat, "62800000001", "OWN1")
	plain.Message = &waE2E.Message{Conversation: proto.String("hello")}
	if _, ok := EncryptedReaction(ctx, wa, dir, good, plain); ok {
		t.Fatal("a message that is no encrypted reaction was accepted")
	}
	broken := announceDecoder{err: errors.New("secret not found"), calls: &calls}
	if _, ok := EncryptedReaction(ctx, wa, dir, broken, encryptedReaction(announceChat, "62800000001", "OWN1")); ok {
		t.Fatal("a reaction that cannot be decoded was accepted")
	}
	before := calls
	if _, ok := EncryptedReaction(ctx, wa, dir, good, encryptedReaction("120363000000000905", "62800000001", "OWN1")); ok || calls != before {
		t.Fatalf("a reaction outside the Announcement was decoded: %v, %d tries", ok, calls-before)
	}
}

func TestFromOtherKnowsTheLinkedAccountByNumberOrLID(t *testing.T) {
	const user, lid = "62800000001@s.whatsapp.net", "1234@lid"
	me := types.NewJID("62800000001", types.DefaultUserServer)
	other := types.NewJID("628111111111", types.DefaultUserServer)
	myLID := types.NewJID("1234", types.HiddenUserServer)
	for _, tc := range []struct {
		name string
		src  types.MessageSource
		want bool
	}{
		{"marked from me", types.MessageSource{IsFromMe: true, Sender: other}, false},
		{"my number", types.MessageSource{Sender: me}, false},
		{"my LID as the other id", types.MessageSource{Sender: other, SenderAlt: myLID}, false},
		{"someone else", types.MessageSource{Sender: other}, true},
		{"no sender at all", types.MessageSource{}, true},
	} {
		if got := FromOther(tc.src, user, lid); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
