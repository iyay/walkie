package app

import (
	"errors"
	"fmt"
	"os"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"walkie/internal/delivery"
)

// WhatsApp gives linked devices a scheduled message at the moment the user schedules it, locked.
// The user's own devices get the key with it. So walkie opens it, keeps it on disk, and hands it
// on when WhatsApp says it was posted, or a while after its time when no word comes
// (scheduled_overdue.go).

// scheduledPosted is the status of a scheduled message that WhatsApp did post.
const scheduledPosted = "SUCCESS"

const scheduledUnreadable = "walkie could not read the message you scheduled. Send it as a normal message instead."

// holdScheduled opens a message the user just scheduled and saves it. Nobody hears of it yet.
func (s *server) holdScheduled(chat string, info types.MessageInfo, locked *waE2E.ConditionalRevealMessage) {
	if keep, st := s.keepMessage(chat); !keep {
		if st.NotKept {
			s.tellNotKept(chat)
		}
		return
	}
	held, openErr := openScheduled(info, locked)
	held.Chat, held.ID = chat, info.ID
	if openErr != nil {
		// The id is kept as finished, so the same message coming again is not reported twice.
		held.Finished = time.Now().Unix()
	}
	fresh, saveErr := s.keepScheduled(held)
	if openErr == nil && saveErr == nil {
		return
	}
	fmt.Fprintln(os.Stderr, "walkie: a scheduled message was not kept:", errors.Join(openErr, saveErr))
	if fresh || saveErr != nil {
		s.background(func() { s.groupNote(chat, scheduledUnreadable) })
	}
}

// keepScheduled saves a message, or only the id of a finished one. After a logout, which another
// worker may run meanwhile, it saves nothing.
func (s *server) keepScheduled(m delivery.ScheduledMessage) (fresh bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ours() {
		return false, nil
	}
	return delivery.HoldScheduled(s.dir, m)
}

// openScheduled unlocks the message with the key WhatsApp sent beside it.
func openScheduled(info types.MessageInfo, locked *waE2E.ConditionalRevealMessage) (delivery.ScheduledMessage, error) {
	meta := info.MsgMetaInfo.ScheduledMessage
	if meta == nil {
		return delivery.ScheduledMessage{}, errors.New("it came without a key")
	}
	if meta.RevealKeyID == "" {
		return delivery.ScheduledMessage{}, errors.New("its key has no name")
	}
	msg, err := whatsmeow.DecryptConditionalRevealMessage(locked, meta.RevealKey)
	if err != nil {
		return delivery.ScheduledMessage{}, err
	}
	data, err := proto.Marshal(msg)
	if err != nil {
		return delivery.ScheduledMessage{}, err
	}
	return delivery.ScheduledMessage{RevealID: meta.RevealKeyID, Written: info.Timestamp.Unix(), Due: meta.ScheduledTimestamp.Unix(), Message: data}, nil
}

// dropScheduled forgets a message the user took back before its time. The message itself can
// come later than that, when it had to be asked for again. So an unknown id is kept as finished.
func (s *server) dropScheduled(chat, id string) {
	if held, ok := s.heldScheduled(chat, sameID(id)); ok {
		s.finishScheduled(held)
		return
	}
	if keep, _ := s.keepMessage(chat); !keep {
		return
	}
	if _, err := s.keepScheduled(delivery.ScheduledMessage{Chat: chat, ID: id, Finished: time.Now().Unix()}); err != nil {
		s.unsavedEnd.Store([2]string{chat, id}, true)
		fmt.Fprintln(os.Stderr, "walkie: a scheduled message was taken back, but that was not saved:", err)
	}
}

// onScheduledPost gets WhatsApp's word on a scheduled message at its time.
func (s *server) onScheduledPost(cli *whatsmeow.Client, chat string, v *events.ScheduledMessagePost) {
	held, ok := s.heldScheduled(chat, func(m delivery.ScheduledMessage) bool { return m.RevealID == v.RevealKeyID })
	if !ok {
		return
	}
	if v.Status == scheduledPosted {
		s.releaseScheduled(cli, held)
		return
	}
	s.finishScheduled(held)
	at := time.Unix(held.Due, 0).Format("15:04")
	s.background(func() {
		s.groupNote(chat, "WhatsApp could not send the message you scheduled for "+at+", so the agent did not get it.")
	})
}

// releaseScheduled hands a held message on as if the user had sent it now. It is finished only
// after that, so a crash in between can bring it twice but never lose it. No defer here: a
// defer runs in a crash too.
func (s *server) releaseScheduled(cli *whatsmeow.Client, held delivery.ScheduledMessage) {
	var inner waE2E.Message
	if err := proto.Unmarshal(held.Message, &inner); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: a held scheduled message cannot be read:", err)
		s.finishScheduled(held)
		s.background(func() { s.groupNote(held.Chat, scheduledUnreadable) })
		return
	}
	m := messageContent(cli, (&events.Message{RawMessage: &inner}).UnwrapRaw())
	m.Chat, m.ID, m.Time, m.Written = held.Chat, held.ID, held.Due, held.Written
	s.onMessage(m)
	s.finishScheduled(held)
}

// heldScheduled finds the message of this chat that still waits and that is the one meant.
func (s *server) heldScheduled(chat string, meant func(delivery.ScheduledMessage) bool) (delivery.ScheduledMessage, bool) {
	for _, m := range delivery.HeldScheduled(s.dir, time.Now()) {
		if _, done := s.unsavedEnd.Load([2]string{m.Chat, m.ID}); !done && m.Chat == chat && meant(m) {
			return m, true
		}
	}
	return delivery.ScheduledMessage{}, false
}

func sameID(id string) func(delivery.ScheduledMessage) bool {
	return func(m delivery.ScheduledMessage) bool { return m.ID == id }
}

func (s *server) finishScheduled(held delivery.ScheduledMessage) {
	if err := delivery.FinishScheduled(s.dir, held, time.Now()); err != nil {
		s.unsavedEnd.Store([2]string{held.Chat, held.ID}, true)
		fmt.Fprintln(os.Stderr, "walkie: scheduled message:", err)
	}
}
