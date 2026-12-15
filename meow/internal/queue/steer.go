package queue

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"walkie/internal/wire"
)

// steerWord starts a message that should cut the agent's running turn.
const steerWord = "steer"

// SteerOrder says whether m is a steer, and gives the text after the word. The word is /steer,
// steer or steer: as the first word, in any case. The text may start on the next line. A photo,
// voice note, file or forward is a normal order: the user meant to pass it on, not to cut.
// An empty steer is still a steer, so the caller can tell the user how to use it.
func SteerOrder(m wire.InMsg) (string, bool) {
	if m.Forwarded || m.Image != nil || m.Voice != nil || m.Media != nil || m.Attachment != nil {
		return "", false
	}
	text := strings.TrimPrefix(strings.TrimSpace(m.Text), "/")
	if len(text) < len(steerWord) || !strings.EqualFold(text[:len(steerWord)], steerWord) {
		return "", false
	}
	rest := text[len(steerWord):]
	if strings.HasPrefix(rest, ":") {
		rest = rest[1:]
	} else if r, _ := utf8.DecodeRuneInString(rest); rest != "" && !unicode.IsSpace(r) {
		// "steering" is a word of its own, not the steer word.
		return "", false
	}
	return strings.TrimSpace(rest), true
}

// SteerUsage answers a steer with nothing after the word.
const SteerUsage = `steer: write the message after the word, like "steer stop and run the tests first".`
