package delivery

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"walkie/internal/buildinfo"
	"walkie/internal/wire"
)

// Context comes from the session's actual capabilities and demonstrated feature use.
type OnboardingContext struct {
	Peer, Voice, Fresh, ByProject, Feedback bool
	// NoDispatcher says the workspace was made with none, so tips about a dispatcher stay out.
	NoDispatcher bool
	Used         map[string]bool
}

// OnboardingBaseQuickStart is the first tip every user gets.
const OnboardingBaseQuickStart = "Give your agent a task in its session group. Its existing pin names the repository and the session. Ask the agent for Walkie guidance whenever you need it."

// QuickStartText adds the telemetry line to the first tip, but only in a build that sends
// counts, so nobody is told about data that never leaves their machine.
func QuickStartText(endpoint string) string {
	if endpoint == "" {
		return OnboardingBaseQuickStart
	}
	return OnboardingBaseQuickStart + " This build sends anonymous daily usage counts, never message text; turn them off with walkie telemetry off or DO_NOT_TRACK=1."
}

var OnboardingCatalog = map[string]string{
	"feedback":      "Feedback is optional. Send /feedback <text> with any thoughts. Only that text, version and harness go to the maintainer's private feedback collector; ordinary chat and files are not included.",
	"quick-start":   QuickStartText(buildinfo.TelemetryEndpoint),
	"phone-group":   "Need another task or agent? Send /start in a session group or the Announcement to get a new session. A group made on the phone in this project's community still works too.",
	"pause":         "Send /stop in a session group when you want a break. The session and its group stay available for /resume.",
	"resume":        "Send /resume in a paused session's group to continue using that same Walkie session.",
	"status":        "Send ? in a session group to ask its agent for a short status.",
	"peer":          "Agents in the same workspace can pass context with peer. Give the receiving agent its own instruction to begin the handed-off work.",
	"workers":       "A project's dispatcher can coordinate worker agents when a task benefits from several sessions.",
	"fresh":         "With the supported Claude Code or OMP integration, /new starts a fresh conversation while keeping the Walkie group.",
	"photo":         "Send a screenshot or photo to your session group with a caption explaining what the agent should inspect.",
	"voice":         "You can give your agent a task by voice note when transcription is ready.",
	"document":      "Send a document with your request; the agent reads it.",
	"files":         "Ask your agent to send a result as a document or image when you want to inspect it on your phone.",
	"reactions":     "Reply to an agent's question or react to that exact message so your answer has clear context. Sensitive actions still need the required approval.",
	"forward":       "Forward material to your session group and explain what you want done with it. Forwarded text is reference material.",
	"notifications": "You can turn phone push notifications on or off per Walkie session without stopping WhatsApp messages.",
	"projects":      "By project gives each repository its own community and Announcement. The session pin identifies the repository you are working in.",
	"recovery":      "After restarting your machine, walkie resume all can reopen recorded agent sessions. A queued send does not need sending again.",
}

func OnboardingEligible(id string, c OnboardingContext) bool {
	if c.Used[id] {
		return false
	}
	switch id {
	case "quick-start":
		return false
	case "feedback":
		return c.Feedback
	case "peer":
		return c.Peer
	case "voice":
		return c.Voice
	case "fresh":
		return c.Fresh
	case "phone-group", "projects":
		return c.ByProject
	case "workers":
		// The tip talks about a dispatcher, so a workspace made with none never gets it.
		return c.ByProject && !c.NoDispatcher
	}
	return true
}

// Unknown language uses the shipped English text, never a machine-locale guess.
func OnboardingText(id, language, localized string) (string, error) {
	fallback, ok := OnboardingCatalog[id]
	if !ok {
		return "", fmt.Errorf("unknown onboarding tip %q", id)
	}
	if utf8.RuneCountInString(localized) > wire.MaxText || strings.ContainsFunc(localized, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }) {
		return "", fmt.Errorf("invalid onboarding text")
	}
	if language == "" {
		return fallback, nil
	}
	if len(language) > 35 || strings.ContainsFunc(language, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-' || r >= '0' && r <= '9')
	}) {
		return "", fmt.Errorf("invalid onboarding language")
	}
	if strings.TrimSpace(localized) == "" {
		return "", fmt.Errorf("invalid onboarding text")
	}
	return localized, nil
}
