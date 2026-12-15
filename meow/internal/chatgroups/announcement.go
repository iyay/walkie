package chatgroups

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"

	"walkie/internal/brief"
	"walkie/internal/delivery"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// AnnouncementSecret is the 32 random bytes WhatsApp wants in MessageContextInfo before the
// iPhone offers a reaction on a message. It is fresh for every message: reusing one would let
// an earlier key decode a later message.
func AnnouncementSecret() ([]byte, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	return secret, nil
}

// WorkspaceAnnouncement says whether chat is the Announcement of any workspace, bound to a
// dispatcher or not. A record nobody can read is skipped; a leave uses checkAnnouncement.
func WorkspaceAnnouncement(state, chat string) bool {
	isAnn, _ := checkAnnouncement(state, chat)
	return isAnn
}

// checkAnnouncement is WorkspaceAnnouncement with the reason it cannot tell. A missing folder
// means no workspace exists, which is a clear no.
func checkAnnouncement(state, chat string) (bool, error) {
	_, isAnn, err := AnnouncementWorkspace(state, chat)
	return isAnn, err
}

// AnnouncementWorkspace is checkAnnouncement that also hands back the workspace the chat is the
// Announcement of, so a caller can read its record.
func AnnouncementWorkspace(state, chat string) (workspaces.Workspace, bool, error) {
	entries, err := os.ReadDir(filepath.Join(state, workspaces.DirName))
	if os.IsNotExist(err) {
		return workspaces.Workspace{}, false, nil
	}
	if err != nil {
		return workspaces.Workspace{}, false, err
	}
	var broken error
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok {
			continue
		}
		w, err := workspaces.LoadIn(state, id)
		if err != nil {
			broken = err
			continue
		}
		if w.Announcement == chat {
			return w, true, nil
		}
	}
	return workspaces.Workspace{}, false, broken
}

// Announcement is the default subgroup WhatsApp makes for a community, and it is the
// dispatcher's channel. Only plain text and encrypted reactions were verified there, so this
// release sends text with a message secret, decodes those reactions, and leaves threaded
// replies and media inert instead of guessing at them. It never renames Announcement: the
// rename spike answered 400 bad-request, and the built-in subject is not a requirement.

// isAnnouncement says whether a chat is a workspace's bound Announcement channel.
func isAnnouncement(state, chat string) bool {
	st := delivery.ReadSessions(state, time.Now())
	return st.Announcement[chat] != 0
}

// ReactionDecoder is the part of WhatsApp an encrypted reaction needs.
type ReactionDecoder interface {
	DecryptReaction(ctx context.Context, m *events.Message) (*waE2E.ReactionMessage, error)
}

// reactionTimeout bounds one decryption. The inbound worker waits it out, so a stuck
// decryption delays later items instead of stopping them forever.
const reactionTimeout = 30 * time.Second

// EncryptedReaction turns an encrypted Announcement reaction into the plain reaction item the
// rest of the daemon already routes. It refuses anything it cannot decode, and it says so
// without the key, the secret or the sender. Whether the target is a message this daemon
// recorded is decided by routing, which reads the same records it always did.
func EncryptedReaction(ctx context.Context, wa whatsapp.Service, dir string, d ReactionDecoder, v *events.Message) (wire.InMsg, bool) {
	chat := v.Info.Chat.ToNonAD().String()
	if !isAnnouncement(dir, chat) {
		return wire.InMsg{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, reactionTimeout)
	defer cancel()
	reaction, err := d.DecryptReaction(ctx, v)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: encrypted reaction could not be decoded:", brief.Line(err.Error()))
		return wire.InMsg{}, false
	}
	// The sender clears the key before it encrypts and sends it beside the encrypted part, so
	// the decoded reaction never says which message it answers. The outer key does.
	target := v.Message.GetEncReactionMessage().GetTargetMessageKey().GetID()
	text := reaction.GetText()
	if strings.TrimSpace(target) == "" || strings.TrimSpace(text) == "" {
		return wire.InMsg{}, false
	}
	// A reaction from another member of the community is never the user's answer, the same rule
	// the plain reaction path applies.
	user, lid := wa.Self()
	return wire.InMsg{Chat: chat, ID: v.Info.ID, Time: v.Info.Timestamp.Unix(), Text: text, Target: target, Other: FromOther(v.Info.MessageSource, user, lid)}, true
}
