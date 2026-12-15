package queue

import (
	"slices"
	"strings"

	"walkie/internal/delivery"
	"walkie/internal/launcher"
	"walkie/internal/orderbook"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"
)

// NewWord is the exact text that asks for a new conversation.
const NewWord = "/new"

// IsNewWord says whether an item is a /new request: new or /new alone, in any case, as an order
// with no photo, voice note or file.
func IsNewWord(m wire.InMsg, r delivery.Routed) bool {
	if r.Kind != "ORDER" || m.Image != nil || m.Voice != nil || m.Attachment != nil {
		return false
	}
	return whatsapp.WordText(r.Text) == strings.TrimPrefix(NewWord, "/")
}

// ModelPrefix starts the pin line of the model, which /new sets again on a saved pin text.
const ModelPrefix = "- *Model:* "

// WithLine sets the value of every line that starts with prefix. Other lines are not touched; a
// text with no such line comes back as it was. A value the saved pin showed as code stays code.
func WithLine(text, prefix, value string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if old, ok := strings.CutPrefix(line, prefix); ok {
			if len(old) > 1 && strings.HasPrefix(old, "`") && strings.HasSuffix(old, "`") {
				lines[i] = prefix + launcher.PinCode(value)
				continue
			}
			lines[i] = prefix + value
		}
	}
	return strings.Join(lines, "\n")
}

// WithModelOnly drops the effort from the model line of a pin text.
func WithModelOnly(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if value, ok := strings.CutPrefix(line, ModelPrefix); ok {
			return WithLine(text, ModelPrefix, launcher.PinModel(value))
		}
	}
	return text
}

// SessionBusy says whether session n's agent still works: an order is open, or the queue still
// holds an item the agent has not taken.
func SessionBusy(dir string, orders *orderbook.OrderBook, q *Queues, n int) bool {
	return len(orders.Open(dir, n)) > 0 || q.Busy(dir, n)
}

// Busy says whether items wait in session n's queue. A queue that cannot be read counts
// as busy, since walkie cannot tell it is empty. Quiet peer items alone are not work: they
// wait for the next real item and never go out by themselves.
func (q *Queues) Busy(dir string, n int) bool {
	q.Mu.Lock()
	items, err := delivery.ReadQueueFile(dir, n)
	q.Mu.Unlock()
	return err != nil || slices.ContainsFunc(items, func(r delivery.Routed) bool { return !r.Quiet })
}

func (q *Queues) WakeCodex(n int) {
	q.Mu.Lock()
	defer q.Mu.Unlock()
	if ch, ok := q.Wake[n]; ok {
		close(ch)
		delete(q.Wake, n)
	}
}
