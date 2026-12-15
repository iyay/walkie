// Package whatsapp holds what walkie knows about WhatsApp and whatsmeow that needs no
// server: the words a user types in a group, the whatsmeow log, the one-time fill of the
// app state, and small group names.
package whatsapp

import (
	"strings"

	"walkie/internal/wire"
)

// whatsappWords are the words the daemon answers itself, with or without a slash and in any case.
// keluar is exit in Indonesian; it has no slash form.
var whatsappWords = map[string]string{"hold": "hold", "send": "send", "cancel": "cancel", "help": "help", "exit": "exit", "close": "close", "stop": "stop"}

// HoldWords kept working with a slash in a swipe-reply before the short forms came, so they still do.
var HoldWords = map[string]bool{"hold": true, "send": true, "cancel": true}

// WordText is a whole message read as a word: outer spaces gone, lower case, and one leading
// slash dropped, since every daemon word works with or without its slash.
func WordText(text string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(text)), "/")
}

// Word is the daemon word a message is, or "". Only a whole message counts: a forward,
// a message with media, or a longer text is an order for the agent. A swipe-reply answers the
// message it quotes, so a bare word there goes on to the agent too.
func Word(m wire.InMsg) string {
	if m.Forwarded || m.Image != nil || m.Voice != nil || m.Attachment != nil {
		return ""
	}
	text := strings.ToLower(strings.TrimSpace(m.Text))
	if text == "keluar" {
		if m.Quoted != "" {
			return ""
		}
		return "exit"
	}
	slash := strings.HasPrefix(text, "/")
	word, ok := whatsappWords[strings.TrimPrefix(text, "/")]
	if !ok {
		return ""
	}
	if m.Quoted != "" && !(slash && HoldWords[word]) {
		return ""
	}
	return word
}
