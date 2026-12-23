package wiring

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSkillInstructionBudgetAndLinks(t *testing.T) {
	core, err := os.ReadFile("../../../SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	if len(core) > 5696 {
		t.Fatalf("core is %d UTF-8 bytes; budget is 5696", len(core))
	}
	entries, err := os.ReadDir("../../../references")
	if err != nil {
		t.Fatal(err)
	}
	var refs []IntegrationFile
	reachable := map[string]bool{}
	for _, match := range SkillLink.FindAllStringSubmatch(string(core), -1) {
		reachable[match[1]] = true
	}
	for _, entry := range entries {
		name := "references/" + entry.Name()
		data, err := os.ReadFile(filepath.Join("../../..", name))
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, IntegrationFile{Rel: name, Content: string(data)})
		if !reachable[name] {
			t.Errorf("instruction reference has no core routing condition: %s", name)
		}
		if strings.Contains(entry.Name(), "codex") || strings.Contains(entry.Name(), "claude") || entry.Name() == "omp.md" || entry.Name() == "pi.md" || entry.Name() == "opencode.md" {
			t.Logf("routine %s: core %d + harness %d = %d bytes", entry.Name(), len(core), len(data), len(core)+len(data))
		}
	}
	if err := ValidateSkillLinks(string(core), refs); err != nil {
		t.Fatal(err)
	}
}
