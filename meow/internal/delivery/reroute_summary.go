package delivery

import (
	"strings"
	"unicode/utf8"
)

// RerouteSummary is the start of a reply on one line, cut near max characters.
func RerouteSummary(text string, max int) string {
	text = strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(text) <= max {
		return text
	}
	r := []rune(text)
	return string(r[:max]) + "…"
}
