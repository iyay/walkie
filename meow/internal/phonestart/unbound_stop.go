package phonestart

import (
	"walkie/internal/workspaces"
)

// UnboundChoices is the harness question with only the installed harnesses in it.
func UnboundChoices(dir string, w workspaces.Workspace, installed []string, why string) string {
	terminals := TerminalChoices(dir)
	if len(installed) == 0 {
		return "No harness is installed here, so no agent can start."
	}
	if len(terminals) == 0 {
		return "No terminal walkie can open is installed here, so no agent can start."
	}
	return ChoiceQuestion(installed, terminals, SuggestedChoice(w, installed, terminals), why)
}
