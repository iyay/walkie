package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"walkie/internal/delivery"
	"walkie/internal/outbound"
)

func TestFeedbackTipConfiguredSelection(t *testing.T) {
	for _, kind := range []string{"configured", "inactive", "used"} {
		t.Run(kind, func(t *testing.T) {
			_, wa, dir, _ := feedbackRoutingRig(t, kind != "inactive")
			account, _ := wa.Self()
			if _, err := delivery.ReserveOnboarding(context.Background(), dir, account, "previous-binding", true, "", delivery.OnboardingContext{}); err != nil {
				t.Fatal(err)
			}
			if kind == "used" {
				delivery.NoteOnboardingUse(dir, account, "feedback")
			}
			r := outbound.OnboardingInfo(dir, account, "1")
			if !r.OK {
				t.Fatal(r.Error)
			}
			var result struct {
				Candidates map[string]string `json:"candidates"`
			}
			if err := json.Unmarshal([]byte(r.Parts["context"]), &result); err != nil {
				t.Fatal(err)
			}
			text, ok := result.Candidates["feedback"]
			if ok != (kind == "configured") {
				t.Fatalf("feedback tip %s: %q", kind, result.Candidates)
			}
			if ok && (!strings.Contains(text, "/feedback <text>") || !strings.Contains(text, "optional") || !strings.Contains(text, "version") || !strings.Contains(text, "harness") || !strings.Contains(text, "collector")) {
				t.Fatalf("missing consent guidance: %q", text)
			}
		})
	}
}
