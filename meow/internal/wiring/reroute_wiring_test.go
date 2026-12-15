package wiring

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRerouteWiringInSkill keeps the agent's part of a reroute in SKILL.md: the agent picks
// the exact item and offer, runs the helper, and settles an unclear attempt by hand.
func TestRerouteWiringInSkill(t *testing.T) {
	skill := readDoc(t, "SKILL.md")
	for _, want := range []string{
		"walkie reroute <item-id> --offer <offer-id> --to <n>",
		"walkie reroute list",
		"never run `codex queue` yourself",
		"ask which held reply",
		"walkie replies <n> accepted <item-id>",
		"is not a promise it ran",
	} {
		if !strings.Contains(skill, want) {
			t.Errorf("SKILL.md is missing %q", want)
		}
	}
}

// Skill checks cover the linked bundle; the separate budget check reads only the core.
func readDoc(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("../../..", name))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if name == "SKILL.md" {
		seen := map[string]bool{}
		for _, match := range SkillLink.FindAllStringSubmatch(text, -1) {
			rel := filepath.ToSlash(filepath.Clean(match[1]))
			if strings.HasPrefix(rel, "references/") && filepath.Ext(rel) == ".md" && !seen[rel] {
				seen[rel] = true
				data = append(data, []byte("\n"+readDoc(t, rel))...)
			}
		}
	}
	return string(data)
}
