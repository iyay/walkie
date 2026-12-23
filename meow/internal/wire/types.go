package wire

import (
	"context"
	"fmt"
	"time"

	"go.mau.fi/whatsmeow"
)

type Attachment struct {
	Kind  string `json:"kind"`
	Name  string `json:"name,omitempty"`
	MIME  string `json:"mime,omitempty"`
	Path  string `json:"path,omitempty"`
	Error string `json:"error,omitempty"`
}

type Request struct {
	Cmd  string `json:"cmd"`
	To   string `json:"to,omitempty"`
	Text string `json:"text,omitempty"`
	File string `json:"file,omitempty"`
	Name string `json:"name,omitempty"`
	// Parts are the status parts to change: mark, task or repo.
	Parts map[string]string `json:"parts,omitempty"`
	// Pin is the whole pinned message, line breaks and all. It is not a part: a part holds one
	// line and is saved as a status file.
	Pin string `json:"pin,omitempty"`
	// ID is the message a permission prompt sent, for permwait.
	ID string `json:"id,omitempty"`
	// Chat is the chat that message went to, for permwait: the session group, or the
	// Announcement when the group would not take the prompt.
	Chat string `json:"chat,omitempty"`
	// Code is the short code printed on an Announcement prompt, for send and permwait. An older hook
	// sends none, and its prompt then takes only the shortcut answer.
	Code string `json:"code,omitempty"`
	// Unread asks the daemon to mark the message this request sends as new on the phone. It runs
	// after the answer is written, so the sender never waits on it.
	Unread bool `json:"unread,omitempty"`
	// Push is the finished push for a sent text. The sender decided to push and built it; the
	// daemon only posts it, after the answer is written.
	Push *PushRequest `json:"push,omitempty"`
	// CallerPID is the process that sent the request, read from the socket by the daemon. It
	// has no JSON name, so no caller can set it.
	CallerPID int `json:"-"`
	// Media is the file of a senddoc or sendimage, already read and uploaded before s.mu is
	// taken. It has no JSON name, so no caller can set it.
	Media *UploadedFile `json:"-"`
	// Read is the file of a senddoc or sendimage as queueFileIfWaiting read it, so the upload
	// sends those bytes and the file is read once. It has no JSON name, so no caller can set it.
	Read *FileRead `json:"-"`
	// SlotAt is when queueFileIfWaiting took the send slot for this file, zero when it took
	// none. The file then takes no second slot after its upload, and gives this one back when
	// it is refused before WhatsApp has it. It has no JSON name, so no caller can set it.
	SlotAt time.Time `json:"-"`
	// ParkFallback marks the leave a park falls back to. That park already found the group in
	// state/groups and not parked, so the leave may go on when the parked list cannot be read.
	// It has no JSON name, so no caller can set it.
	ParkFallback bool `json:"-"`
	// ParkedLeave is the community a parked group's entry names, set only by the parkedleave
	// request. It lets that one leave go through for a group in the parked list. It has no JSON
	// name, so no caller can set it.
	ParkedLeave string `json:"-"`
}

// InMsg is one line of inbox.jsonl.
type InMsg struct {
	Attachment *Attachment                           `json:"attachment,omitempty"`
	Media      func(context.Context) ([]byte, error) `json:"-"`
	MediaSize  uint64                                `json:"-"`
	Forwarded  bool                                  `json:"forwarded,omitempty"`
	Kind       string                                `json:"kind"`
	Chat       string                                `json:"chat,omitempty"`
	ID         string                                `json:"id,omitempty"`
	Time       int64                                 `json:"time,omitempty"`
	Text       string                                `json:"text,omitempty"`
	// Written is when the user wrote a message they scheduled. Time is then when it was due. It
	// is 0 for every other message.
	Written int64 `json:"written,omitempty"`
	// Target is the id of the message a reaction is on.
	Target string `json:"target,omitempty"`
	// Quoted is the stanza id of the message a reply quotes, so a swipe-reply finds its session.
	Quoted string `json:"quoted,omitempty"`
	// Image fetches a photo's bytes. It runs only after the chat check, so a photo from a chat
	// that is not ours is never downloaded.
	Image func(context.Context) ([]byte, error) `json:"-"`
	// Voice fetches a voice note's bytes, under the same rule as Image.
	Voice func(context.Context) ([]byte, error) `json:"-"`
	// Other is true when someone other than the linked account sent it. Only the user may give
	// orders, so such an item is dropped once it is known to be from a session group.
	Other bool `json:"-"`
	// Steer says the user sent this order to cut the agent's running turn. Text then holds
	// only the words after the steer word.
	Steer bool `json:"-"`
}

// FileRead is what readFileSend gave back: the file, its bytes and the kind of upload.
type FileRead struct {
	M    *UploadedFile       `json:"-"`
	Data []byte              `json:"-"`
	Kind whatsmeow.MediaType `json:"-"`
}

// PushRequest is a push the sender already decided on: what to show and where a tap goes.
type PushRequest struct {
	Title string `json:"title"`
	Note  string `json:"note"`
	Click string `json:"click,omitempty"`
	High  bool   `json:"high,omitempty"`
	// URL is the push server the sender resolved. The daemon may run with another environment.
	URL string `json:"url,omitempty"`
	// Token is the token that goes with URL. It is read in the same process as URL, so the two
	// always match.
	Token string `json:"token,omitempty"`
}

// UploadedFile is a file that is already on WhatsApp's servers and waits for the message that
// names it. Pic is set for a picture, Name for a document.
type UploadedFile struct {
	Up   whatsmeow.UploadResponse `json:"-"`
	Pic  Picture                  `json:"-"`
	Name string                   `json:"-"`
}

// Format keeps the token out of every print of a request, so a log line can never leak it. The
// JSON form still carries it, since the daemon needs it.
func (p PushRequest) Format(f fmt.State, verb rune) {
	if p.Token != "" {
		p.Token = "<hidden>"
	}
	// plain has no methods, so printing it does not call Format again.
	type plain PushRequest
	fmt.Fprintf(f, fmt.FormatString(f, verb), plain(p))
}

// QuoteRef names the message an answer replies to. Sender is the account that wrote it; the
// live check of 2026-11-02 showed the phone number form shows the quote in a worker group and
// in the Announcement alike.
type QuoteRef struct {
	ID     string
	Text   string
	Sender string
}
