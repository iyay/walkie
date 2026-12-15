package outbound

import (
	"strings"

	"walkie/internal/delivery"
)

// LongOrderLimit is the most bytes an ordinary order's text may take inside its record, as JSON.
// It is half the record, so the queue item copy and every later history line still fit.
const LongOrderLimit = delivery.MaxRecordBytes / 2

// OneLine cuts text to its first line, so a listing stays one line per attempt.
func OneLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	if r := []rune(line); len(r) > 60 {
		return string(r[:60])
	}
	return line
}
