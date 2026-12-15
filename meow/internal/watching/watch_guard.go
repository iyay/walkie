package watching

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"walkie/internal/delivery"
)

// hintChars is how much of a reply's text a recovery hint shows, enough to know the order.
const hintChars = 80

// QuotedReply is a reply's text as one short quoted line. Line breaks and control characters
// become spaces and the quotes escape the rest, so the text can never pass for an item line.
func QuotedReply(text string) string {
	flat := strings.Join(strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	if r := []rune(flat); len(r) > hintChars {
		flat = string(r[:hintChars])
	}
	return strconv.Quote(flat)
}

// WriteSettleSteps tells the agent how to settle each uncertain reply. It shows the text first,
// so an agent that never saw the order does not accept it unread and lose it. Accept stays the
// answer for a reply read now or before, so one halfway done is not handed over twice.
func WriteSettleSteps(text *strings.Builder, n int, recs []delivery.Record) {
	for _, rec := range recs {
		if rec.Unreadable {
			fmt.Fprintf(text, " reply %s: its file cannot be read; check it by hand;", rec.Source)
			continue
		}
		fmt.Fprintf(text, " reply %s said %s: read it in full with walkie replies %d show %s, then run walkie replies %d accepted %s when you have read it, now or before, or walkie replies %d retry %s only when it never reached you;",
			rec.Source, QuotedReply(rec.Text), n, rec.Source, n, rec.Source, n, rec.Source)
	}
}
