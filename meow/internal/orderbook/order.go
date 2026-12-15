package orderbook

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"

	"walkie/internal/delivery"
)

// OpenOrder is one order an agent got and has not answered yet. Text is what a quote of it
// shows: its first 200 characters, or a word for a picture, a voice note or a file.
type OpenOrder struct {
	ID   string `json:"id"`
	Chat string `json:"chat"`
	Text string `json:"text"`
	// Kind is "reaction" for a reaction the agent got, and "status" for a "?" asking for a
	// short status. An old line has none and is an order.
	Kind string `json:"kind,omitempty"`
	// Target is the message a reaction is on. Emojis go there, since the item id is not a
	// message the user can see.
	Target string `json:"target,omitempty"`
	// Mark is the message that holds this item's 💭 now: the agent's latest message, or a
	// newer order from the user. It is empty while the item's own message holds it, and on
	// lines written before marks existed. It is NoMark once a ⚠️ took over the message that
	// held it.
	Mark string `json:"mark,omitempty"`
	// QueuedAnswer is the id of an answer that waits in the outbox to close this order. The
	// Stop hook counts the order as answered while it is set; the phone mark waits for the send.
	QueuedAnswer string `json:"queued_answer,omitempty"`
}

// NoMark is the mark of an item whose 💭 a ⚠️ replaced. No message holds its 💭, so no
// move or close sends a reaction for it: an empty one would take off the ⚠️, or a reaction
// the user put on with this same account.
const NoMark = "-"

func (o OpenOrder) IsOrder() bool { return o.Kind != "reaction" }

// IsStatus says the item is a "?". It holds the 💭 like an order, but it asks for no new work
// and an answer never quotes it.
func (o OpenOrder) IsStatus() bool { return o.Kind == "status" }

// Message is the message the user sent or reacted on.
func (o OpenOrder) Message() string {
	if o.Target != "" {
		return o.Target
	}
	return o.ID
}

// MarkMsg is the message that holds this item's 💭: the agent's latest message once it sent one,
// else the user's own message.
func (o OpenOrder) MarkMsg() string {
	if o.Mark != "" {
		return o.Mark
	}
	return o.Message()
}

// ThinkingEmoji shows on a message while the agent holds it.
const ThinkingEmoji = "💭"

// NoEmoji takes walkie's own reaction off a message.
const NoEmoji = ""

// quoteChars is how much of an order a quote keeps. The phone shows only a line or two.
const quoteChars = 200

// mediaWords say what a quote shows for a media order that has no caption.
var mediaWords = map[string]string{"image": "photo", "voice": "voice note", "video": "video", "document": "file"}

// ReadOrdersFile reads one open-orders file. The Stop hook reads it too, so both sides agree
// on which lines count: a line that is not JSON or has no id is skipped.
func ReadOrdersFile(path string) []OpenOrder {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []OpenOrder
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var o OpenOrder
		if json.Unmarshal(sc.Bytes(), &o) == nil && o.ID != "" {
			out = append(out, o)
		}
	}
	return out
}

// withMarks returns copies of items with every item in chat pointing its 💭 at x. An item whose
// own message is x stores no mark, so MarkMsg() finds x without it.
func withMarks(items []OpenOrder, chat, x string) []OpenOrder {
	out := make([]OpenOrder, 0, len(items))
	for _, o := range items {
		if o.Chat == chat {
			o.Mark = x
			if x == o.Message() {
				o.Mark = ""
			}
		}
		out = append(out, o)
	}
	return out
}

// QuoteText is what a quote of an order shows.
func QuoteText(text string) string {
	if m := delivery.MediaTag.FindStringSubmatch(text); m != nil {
		if caption := strings.TrimSpace(text[len(m[0]):]); caption != "" {
			text = caption
		} else {
			return mediaWords[m[1]]
		}
	}
	if r := []rune(text); len(r) > quoteChars {
		return string(r[:quoteChars])
	}
	return text
}

// CloseEmojis maps the close part of a send to the emoji its orders end with.
var CloseEmojis = map[string]string{"done": "✅", "ask": "❓"}

// NewestOrder is the order an answer in chat quotes. A reaction has no text to quote, and an
// order from another chat is not quoted: the answer's chat never saw its message.
func NewestOrder(open []OpenOrder, chat string) (OpenOrder, bool) {
	for i := len(open) - 1; i >= 0; i-- {
		if open[i].IsOrder() && !open[i].IsStatus() && open[i].Chat == chat {
			return open[i], true
		}
	}
	return OpenOrder{}, false
}
