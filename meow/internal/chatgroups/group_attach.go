package chatgroups

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"walkie/internal/statedir"
	"walkie/internal/whatsapp"
)

// AttachTarget finds the session a target names: #4, 4, or a session word. It gives 0 when
// none matches.
func AttachTarget(dir string, target string) int {
	if n, ok := statedir.ParseSession(strings.TrimPrefix(target, "#")); ok {
		if statedir.FileExists(filepath.Join(dir, "sessions", strconv.Itoa(n))) {
			return n
		}
		return 0
	}
	if !slices.Contains(SessionWords, target) {
		return 0
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "sessions"))
	for _, e := range entries {
		if n, ok := statedir.ParseSession(e.Name()); ok && strings.TrimSpace(statedir.SessionFile(filepath.Join(dir, "sessions", e.Name()), "name")) == target {
			return n
		}
	}
	return 0
}

// MovedGroup is what walkie keeps about a session group a session left by attach. Each dress
// step that worked is marked, so a second attach redoes only what is missing, and Replied says
// the old group already heard where the session went.
type MovedGroup struct {
	To      string `json:"to"`
	Session int    `json:"session"`
	Renamed bool   `json:"renamed"`
	// Cleared says the new group's old chat was cleared on the account's phone.
	Cleared bool `json:"cleared"`
	Pinned  bool `json:"pinned"`
	Told    bool `json:"told"`
	Dressed bool `json:"dressed"`
	Replied bool `json:"replied"`
}

func MovedGroupPath(dir, group string) (string, error) {
	if !whatsapp.GroupIDPattern.MatchString(group) {
		return "", fmt.Errorf("bad group id %q", group)
	}
	return filepath.Join(dir, "moved-groups", group+".json"), nil
}

func LoadMovedGroup(dir, group string) (MovedGroup, error) {
	path, err := MovedGroupPath(dir, group)
	if err != nil {
		return MovedGroup{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return MovedGroup{}, err
	}
	var g MovedGroup
	if err := json.Unmarshal(data, &g); err != nil {
		return MovedGroup{}, fmt.Errorf("moved group %s: %w", group, err)
	}
	return g, nil
}

// MovedUndressed finds the session a chat now belongs to through attach, while its dress is not
// finished, so an attach there finishes it instead of reaching the agent.
func MovedUndressed(dir string, chat string) (int, string, bool) {
	entries, _ := os.ReadDir(filepath.Join(dir, "sessions"))
	for _, e := range entries {
		n, ok := statedir.ParseSession(e.Name())
		if !ok {
			continue
		}
		d := filepath.Join(dir, "sessions", e.Name())
		if strings.TrimSpace(statedir.SessionFile(d, "group")) != chat {
			continue
		}
		old := strings.TrimSpace(statedir.SessionFile(d, "moved-from"))
		if rec, err := LoadMovedGroup(dir, old); err == nil && !rec.Dressed && rec.To == chat {
			return n, old, true
		}
	}
	return 0, "", false
}
