package lifecycle

import (
	"math/rand/v2"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
)

// PickName picks a random word that no session holding its number has, or "" when every word
// is taken. A dead session gives its word back, the same moment it gives its number back.
func PickName(c *clienv.Env, words []string) string {
	held := map[string]bool{}
	for n := 1; n <= statedir.MaxSession; n++ {
		if !c.SessionExists(n) {
			continue
		}
		// Read the word first. The dead check can be slow, so only run it when there is a word to hold.
		w := strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "name"))
		if w != "" && !Dead(c, n) {
			held[w] = true
		}
	}
	var free []string
	for _, w := range words {
		if !held[w] {
			free = append(free, w)
		}
	}
	if len(free) == 0 {
		return ""
	}
	return free[rand.IntN(len(free))]
}

// NameHolder is the other session that holds this name, compared without case, or 0. A session
// holds its name while it holds its number, paused or not, the same test PickName uses.
func NameHolder(c *clienv.Env, text string, self int) int {
	for m := 1; m <= statedir.MaxSession; m++ {
		if m == self || !c.SessionExists(m) {
			continue
		}
		// Read the name first. The dead check can be slow, so only run it on a match.
		if strings.EqualFold(strings.TrimSpace(statedir.SessionFile(c.SessionDir(m), "name")), text) && !Dead(c, m) {
			return m
		}
	}
	return 0
}
