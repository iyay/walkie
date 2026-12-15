package whatsapp

import (
	"context"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"

	"walkie/internal/wire"
)

// Service is the part of WhatsApp the server uses. The real one lives in internal/app/main.go;
// tests use a fake, so no test ever reaches the real service.
type Service interface {
	// NewID makes a fresh message id. Callers pick it before a send, so a send that times out
	// can still name the message it may have sent.
	NewID() string
	Self() (user, lid string)
	// Connected says the socket to WhatsApp is up. The device can be known while it is not,
	// right after a start or a wake.
	Connected() bool
	SendText(ctx context.Context, to, text string) (string, error)
	SendTextID(ctx context.Context, to, text, id string) (string, error)
	// SendTextSecret sends text with a MessageContextInfo message secret, which is what makes
	// an Announcement message reactable on the phone.
	SendTextSecret(ctx context.Context, to, text, id string, secret []byte) (string, error)
	// SendReaction puts one emoji on a message. A later emoji on the same message replaces it.
	// The id is the reaction's own message id, so its echo can be told from the user's.
	SendReaction(ctx context.Context, chat, target, emoji, id string) error
	// SendTextQuote sends text as a reply to an earlier message, so the phone shows which
	// message it answers. A nil secret sends none.
	SendTextQuote(ctx context.Context, to, text, id string, q wire.QuoteRef, secret []byte) (string, error)
	PinMessage(ctx context.Context, to, msgID, id string) error
	// UnpinMessage takes a pin down for everyone. A park uses it, so a free group shows no
	// old intro.
	UnpinMessage(ctx context.Context, to, msgID, id string) error
	// Upload puts a file's bytes on WhatsApp's servers. It sends no message and runs with no
	// lock held. SendDoc and SendImage then send the message that names the upload.
	Upload(ctx context.Context, data []byte, kind whatsmeow.MediaType) (whatsmeow.UploadResponse, error)
	SendDoc(ctx context.Context, to, name, mime, caption string, up whatsmeow.UploadResponse, id string) (string, error)
	SendImage(ctx context.Context, to string, pic wire.Picture, caption string, up whatsmeow.UploadResponse, id string) (string, error)
	MakeGroup(ctx context.Context, name, parent string, community bool) (string, error)
	Leave(ctx context.Context, jid string) error
	UnlinkGroup(ctx context.Context, parent, jid string) error
	Unlink() error
	ForgetSession() error
	DeleteChat(ctx context.Context, jid string) error
	// ClearChat empties a chat's messages and keeps the chat in the list.
	ClearChat(ctx context.Context, jid string) error
	InviteLink(ctx context.Context, jid string) (string, error)
	Rename(ctx context.Context, jid, name string) error
	// SetGroupPhoto sets one group's icon. WhatsApp wants a JPEG.
	SetGroupPhoto(ctx context.Context, jid string, icon []byte) (string, error)
	// RemoveGroupPhoto takes a group's icon away. A parked group now shows a walkie instead.
	RemoveGroupPhoto(ctx context.Context, jid string) error
	// Archive moves a chat to Archived on every device of the account.
	Archive(ctx context.Context, jid string) error
	// Unarchive brings a chat back from Archived, so a parked group a session takes shows in
	// the chat list again.
	Unarchive(ctx context.Context, jid string) error
	MarkUnread(ctx context.Context, jid, msgID string) error
	Recover(ctx context.Context, name appstate.WAPatchName) error
}
