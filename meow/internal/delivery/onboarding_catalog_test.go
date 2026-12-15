package delivery

import (
	"strings"
	"testing"

	"walkie/internal/wire"
)

func TestOnboardingLocalizedText(t *testing.T) {
	for _, tc := range []struct {
		id, language, text, want string
		bad                      bool
	}{
		{"pause", "id", "Jeda dulu kalau perlu.", "Jeda dulu kalau perlu.", false},
		{"pause", "es-419", "Pausa cuando quieras.", "Pausa cuando quieras.", false},
		{"pause", "", "localized text", OnboardingCatalog["pause"], false},
		{"pause", "fr", "", "", true},
		{"unknown", "en", "hello", "", true},
		{"pause", "en", "bad\x00text", "", true},
		{"pause", "en", strings.Repeat("a", wire.MaxText+1), "", true},
		{"pause", "../../en", "hello", "", true},
	} {
		got, err := OnboardingText(tc.id, tc.language, tc.text)
		if (err != nil) != tc.bad || (!tc.bad && got != tc.want) {
			t.Fatalf("%q/%q: %q %v", tc.id, tc.language, got, err)
		}
	}
}

func TestOnboardingCatalogPrerequisitesAndUsedFeatures(t *testing.T) {
	for _, tc := range []struct {
		id   string
		caps OnboardingContext
		want bool
	}{
		{"peer", OnboardingContext{}, false}, {"peer", OnboardingContext{Peer: true}, true},
		{"voice", OnboardingContext{}, false}, {"voice", OnboardingContext{Voice: true}, true},
		{"fresh", OnboardingContext{}, false}, {"fresh", OnboardingContext{Fresh: true}, true},
		{"phone-group", OnboardingContext{}, false}, {"phone-group", OnboardingContext{ByProject: true}, true},
		{"workers", OnboardingContext{}, false}, {"projects", OnboardingContext{}, false},
		{"workers", OnboardingContext{ByProject: true}, true},
		{"workers", OnboardingContext{ByProject: true, NoDispatcher: true}, false},
		{"phone-group", OnboardingContext{ByProject: true, NoDispatcher: true}, true},
		{"projects", OnboardingContext{ByProject: true, NoDispatcher: true}, true},
		{"pause", OnboardingContext{Used: map[string]bool{"pause": true}}, false},
		{"pause", OnboardingContext{}, true},
	} {
		if got := OnboardingEligible(tc.id, tc.caps); got != tc.want {
			t.Fatalf("%s eligibility=%v", tc.id, got)
		}
	}
}

// The tips name the WhatsApp words the way the help writes them, with the slash.
func TestOnboardingTipsNameTheSlashWords(t *testing.T) {
	for key, want := range map[string]string{"pause": "Send /stop", "resume": "Send /resume"} {
		if !strings.Contains(OnboardingCatalog[key], want) {
			t.Errorf("%s tip %q lacks %q", key, OnboardingCatalog[key], want)
		}
	}
}

// The first tip every user gets carries the telemetry line, but only in a build that sends.
func TestOnboardingQuickStartTellsAboutTelemetry(t *testing.T) {
	sends := QuickStartText(telemetryTestEndpoint)
	if !strings.Contains(sends, "walkie telemetry off") || !strings.Contains(sends, "DO_NOT_TRACK=1") || !strings.HasPrefix(sends, OnboardingBaseQuickStart) {
		t.Fatalf("quick-start in a sending build = %q", sends)
	}
	if quiet := QuickStartText(""); quiet != OnboardingBaseQuickStart || strings.Contains(quiet, "telemetry") {
		t.Fatalf("quick-start in a build that sends nothing = %q", quiet)
	}
}

const telemetryTestEndpoint = "https://telemetry.example.workers.dev/"
