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

// The skill must tell every harness to report the work start, the final result, a question and
// a real blocker at once, and to keep routine progress to one useful update every five minutes.
// The daemon enforces the window; the text says what the agent owes the user.
func TestSkillInstructionMilestoneReports(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("../../..", name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(data)), " ")
	}
	core := read("SKILL.md")
	for _, want := range []string{
		"Report the work start once",
		"`--start`",
		"`--blocker`",
		"five minutes",
		"combine",
		"never repeat",
		"clock check",
		"held back",
		"do not retry",
		// A send prints the next progress time, so the agent no longer runs date.
		"each send prints when progress may go next",
		"Explain errors that stop WhatsApp delivery in the terminal",
		"No narration in the terminal",
		"15 quiet minutes on an open order",
	} {
		if !strings.Contains(core, want) {
			t.Errorf("SKILL.md lacks %q", want)
		}
	}
	claude := read("references/claude-code.md")
	if !strings.Contains(claude, "nudge") || !strings.Contains(claude, "clock check") {
		t.Errorf("claude-code.md does not say the nudge is only a clock check")
	}
	recovery := read("references/recovery.md")
	if !strings.Contains(recovery, "five minutes") || !strings.Contains(recovery, "`--start`") {
		t.Errorf("recovery.md does not carry the five-minute progress rule")
	}
	for name, text := range map[string]string{"SKILL.md": core, "references/recovery.md": recovery, "references/claude-code.md": claude} {
		for _, old := range []string{
			"ten minutes after the last send",
			"at most once between user items",
			"pushes at most once",
			"Periodic status below",
			"sends on its own only a question",
			"15 minutes since your last send",
			"15-minute",
			"reports each milestone on its own",
		} {
			if strings.Contains(text, old) {
				t.Errorf("%s still holds the old rule %q", name, old)
			}
		}
	}
}

// The first answer to a real request may carry one onboarding tip. The core points at the
// context lookup; the shared send reference carries the flow every harness follows.
func TestSkillInstructionOnboardingTips(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("../../..", name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(data)), " ")
	}
	core := read("SKILL.md")
	if !strings.Contains(core, "walkie onboarding") {
		t.Errorf("SKILL.md does not point at the onboarding tip context")
	}
	recovery := read("references/recovery.md")
	for _, want := range []string{
		"walkie onboarding",
		"--tip <id>",
		"--tip-language",
		"--tip-text",
		"verified Announcement",
		"never to the session group",
		"never retried",
	} {
		if !strings.Contains(recovery, want) {
			t.Errorf("references/recovery.md lacks %q", want)
		}
	}
}

// A bare /walkie must start walkie the same way in every harness, so no agent has to guess.
// Each harness calls the skill its own way. OpenCode's plugin already starts on a bare
// /walkie, so its reference needs no line.
func TestSkillReferencesBareWalkieMeansStart(t *testing.T) {
	calls := map[string]string{"claude-code.md": "/walkie", "codex.md": "$walkie", "omp.md": "/skill:walkie", "pi.md": "/skill:walkie"}
	for name, call := range calls {
		data, err := os.ReadFile(filepath.Join("../../..", "references", name))
		if err != nil {
			t.Fatal(err)
		}
		if want := "`" + call + "` with no word means `" + call + " start`"; !strings.Contains(string(data), want) {
			t.Errorf("references/%s does not say %q", name, want)
		}
	}
}
