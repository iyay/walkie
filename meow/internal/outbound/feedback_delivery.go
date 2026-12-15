package outbound

import (
	"walkie/internal/orderbook"
	"walkie/internal/report"
	"walkie/internal/wire"
)

// FeedbackQuote is the quote a feedback thank-you carries: the user's own /feedback message.
// An item saved before the message ID was kept, or one that cannot be read, goes unquoted.
func FeedbackQuote(dir, sender string, r wire.Request) (wire.QuoteRef, bool) {
	id := r.Parts["feedback-sent"]
	if id == "" {
		return wire.QuoteRef{}, false
	}
	item, err := report.NewFeedbackStore(dir).Load(id)
	if err != nil || item.MessageID == "" {
		return wire.QuoteRef{}, false
	}
	return wire.QuoteRef{ID: item.MessageID, Text: orderbook.QuoteText(item.Text), Sender: sender}, true
}
