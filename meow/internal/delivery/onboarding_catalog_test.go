package delivery

import (
	"strings"
	"testing"
)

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
