package chatgroups

import (
	"regexp"
	"testing"

	"walkie/internal/statedir"
)

// The list must give every one of the 99 session numbers its own short, plain word.
func TestSessionNameListHasEnoughPlainWords(t *testing.T) {
	plain := regexp.MustCompile(`^[a-z]{4,8}$`)
	seen := map[string]bool{}
	for _, w := range SessionWords {
		if !plain.MatchString(w) {
			t.Errorf("word %q is not 4 to 8 letters a-z", w)
		}
		if seen[w] {
			t.Errorf("word %q is in the list twice", w)
		}
		seen[w] = true
	}
	if len(SessionWords) <= statedir.MaxSession {
		t.Fatalf("the list has %d words, want more than %d", len(SessionWords), statedir.MaxSession)
	}
}
