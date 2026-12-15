package app

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"walkie/internal/brief"
	"walkie/internal/daemonapi"
	"walkie/internal/wire"
)

// noteSelf sends one text to the account's own chat ("Message yourself"). The target comes
// from the linked account, never from the request, so this cannot reach any other chat. The
// install wizard uses it for the ntfy topic, which the user copies on the phone. Messages in
// the own chat are still never read: delivery.KeepIncoming drops them.
func (s *server) noteSelf(ctx context.Context, text string) daemonapi.Response {
	if !validNoteText(text) {
		return daemonapi.Fail("NOT SENT: the text is empty or too long")
	}
	if link := s.linkStatus(); link != "" {
		return daemonapi.RefuseLink(link)
	}
	target := s.selfJID()
	if target == "" {
		return daemonapi.Fail("NOT SENT: the linked account has no number")
	}
	if s.mustWait(time.Now(), target) {
		return daemonapi.Fail("NOT SENT: too many messages just now, try again soon")
	}
	id, err := s.wa.SendText(ctx, target, text)
	if err != nil {
		return daemonapi.Fail("NOT SENT: " + brief.Line(err.Error()))
	}
	return daemonapi.Response{OK: true, ID: id}
}

// validNoteText is the check before anything else: a text with nothing in it, or one longer
// than a send takes, goes nowhere.
func validNoteText(text string) bool {
	return strings.TrimSpace(text) != "" && utf8.RuneCountInString(text) <= wire.MaxText
}
