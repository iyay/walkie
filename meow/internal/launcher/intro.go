package launcher

import (
	"strings"
	"unicode"
)

// IntroValueOK says whether a value can go on one line of the pinned intro: not empty, no control
// character or line separator, and short.
func IntroValueOK(v string) bool {
	return strings.TrimSpace(v) != "" && len(v) <= 512 &&
		!strings.ContainsFunc(v, unicode.IsControl) && !strings.ContainsAny(v, "\u2028\u2029")
}
