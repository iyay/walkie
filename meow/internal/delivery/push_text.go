package delivery

import (
	"regexp"
	"strings"
)

// The first line of a push can show on a locked phone and passes through the push server, so a
// text that looks like a secret or a private name never goes there. The WhatsApp message itself
// is not changed: only the push text is.

// PushTextPlain is what a push carries in place of a text that matched.
const PushTextPlain = "New message"

// pushTextRisks is the one table of risky shapes, checked in order. A new shape is one line.
var pushTextRisks = []struct {
	kind string
	re   *regexp.Regexp
	// allow lets one match through. A rule without it replaces every match.
	allow func(string) bool
}{
	{"a link", regexp.MustCompile(`(?i)\bhttps?://\S+`), nil},
	{"an e-mail address", regexp.MustCompile(`[\w.+-]+@[\w-]+\.[\w.-]+`), nil},
	{"an IP address", regexp.MustCompile(`\b\d{1,3}(\.\d{1,3}){3}\b`), nil},
	{"a host name", regexp.MustCompile(`(?i)\b[a-z0-9-]+(\.[a-z0-9-]+)*\.(com|org|net|io|dev|internal|local|lan|cloud)\b`), nil},
	// Client domains here often end in a two-part .id name or sit on a hosting service.
	{"a host name", regexp.MustCompile(`(?i)\b[a-z0-9-]+(\.[a-z0-9-]+)*\.((co|go|ac|or|web|my|sch|biz|net)\.id|vercel\.app|netlify\.app|web\.app|fly\.dev)\b`), nil},
	{"a key", regexp.MustCompile(`\b(sk-|ghp_|xox[a-z]?-|AKIA|eyJ)`), nil},
	// A long run looks like a key, unless it is a word slug such as a dated file name.
	{"a key", regexp.MustCompile(`\b[A-Za-z0-9_-]{32,}\b`), isWordSlug},
}

// slugDate is the date a word slug starts with.
var slugDate = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-`)

// SafePushText gives back the text to push, and the kind of shape it matched, or "" when it
// matched none.
func SafePushText(text string) (string, string) {
	for _, risk := range pushTextRisks {
		for _, match := range risk.re.FindAllString(text, -1) {
			if risk.allow == nil || !risk.allow(match) {
				return PushTextPlain, risk.kind
			}
		}
	}
	return text, ""
}

// isWordSlug says whether a long run is lower-case words and numbers joined by single hyphens,
// like 2026-11-19-running-copy-reports-its-commit. Each part is short, and at least two parts
// hold a letter from g to z, so a UUID or a hex id (only 0-9 and a-f) never counts as one.
// At least two parts must also be real words: only letters, 5 or more of them.
// It must start with a YYYY-MM-DD date, the way acta names its files. Random letter groups often
// look like words, but a seed, recovery code or licence key never starts with a date.
func isWordSlug(run string) bool {
	if !slugDate.MatchString(run) {
		return false
	}
	parts := strings.Split(run, "-")
	words, longWords := 0, 0
	for _, part := range parts {
		if part == "" || len(part) > 12 {
			return false
		}
		for _, r := range part {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
				return false
			}
		}
		if strings.IndexFunc(part, func(r rune) bool { return r >= 'g' && r <= 'z' }) >= 0 {
			words++
		}
		if len(part) >= 5 && strings.Trim(part, "abcdefghijklmnopqrstuvwxyz") == "" {
			longWords++
		}
	}
	return words >= 2 && longWords >= 2
}
