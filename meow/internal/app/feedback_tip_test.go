package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/delivery"
	"walkie/internal/outbound"
	"walkie/internal/report"
	"walkie/internal/wire"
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

func TestFeedbackTipLocalized(t *testing.T) {
	s, wa, dir, w, g := onboardingRig(t, false)
	report.NewFeedbackStore(dir).Configure(context.Background(), feedbackTestEndpoint, feedbackTestToken)
	account, _ := wa.Self()
	delivery.ReserveOnboarding(context.Background(), dir, account, "previous-binding", true, "", delivery.OnboardingContext{})
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "done", Parts: map[string]string{"progress": "move", "close": "done", "tip": "feedback", "tip-language": "id", "tip-text": "Opsional: kirim /feedback diikuti ceritanya ke collector maintainer, beserta versi dan harness."}})
	if r.AfterAnswer != nil {
		r.AfterAnswer()
	}
	if !r.OK || len(wa.sent) != 2 || !strings.Contains(wa.sent[1], w.Announcement+" Opsional:") {
		t.Fatalf("localized tip: %+v %q", r, wa.sent)
	}
}

func TestFeedbackTipConfigurationRemovedBeforeSend(t *testing.T) {
	s, wa, dir, _, g := onboardingRig(t, false)
	store := report.NewFeedbackStore(dir)
	store.Configure(context.Background(), feedbackTestEndpoint, feedbackTestToken)
	account, _ := wa.Self()
	delivery.ReserveOnboarding(context.Background(), dir, account, "previous-binding", true, "", delivery.OnboardingContext{})
	r := s.handle(wire.Request{Cmd: "send", To: g, Text: "done", Parts: map[string]string{"progress": "move", "close": "done", "tip": "feedback"}})
	if err := os.Remove(filepath.Join(store.Root, "config.json")); err != nil {
		t.Fatal(err)
	}
	if r.AfterAnswer != nil {
		r.AfterAnswer()
	}
	if len(wa.sent) != 1 {
		t.Fatalf("inactive feedback advertised: %q", wa.sent)
	}
}
