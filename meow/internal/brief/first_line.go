package brief

import "strings"

// FirstLine is the first line of a message, cut to 80 characters for a lock screen.
func FirstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	if r := []rune(line); len(r) > 80 {
		return string(r[:80])
	}
	return line
}
