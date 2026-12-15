package delivery

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestOnboardingBudgetAcrossBindings(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	cases := []struct {
		binding   string
		qualified bool
		feature   string
		index     int
		tip       string
	}{
		{"120@ g.us", false, "", 0, ""},
		{"120@g.us", true, "peer", 1, "quick-start"},
		{"120@g.us", true, "pause", 0, ""},
		{"121@g.us", true, "pause", 2, "pause"},
		{"122@g.us", true, "pause", 3, ""},
		{"123@g.us", true, "status", 0, ""},
	}
	for _, tc := range cases {
		got, err := ReserveOnboarding(ctx, dir, "user", tc.binding, tc.qualified, tc.feature, OnboardingContext{})
		if err != nil || got.Index != tc.index || got.Tip != tc.tip {
			t.Fatalf("binding %q: %+v %v, want opportunity %d tip %q", tc.binding, got, err, tc.index, tc.tip)
		}
	}
}

func TestOnboardingCorruptStateDoesNotResetBudget(t *testing.T) {
	for _, data := range []string{"{broken", "null", "{}", `{"bindings":["a","a"],"seen":{}}`} {
		t.Run(data, func(t *testing.T) {
			dir := t.TempDir()
			path := OnboardingPath(dir, "user")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if got, err := ReserveOnboarding(context.Background(), dir, "user", "a", true, "", OnboardingContext{}); err == nil {
				t.Fatalf("corrupt state granted %+v", got)
			}
		})
	}
}

func TestOnboardingConcurrentClaimsAndRestart(t *testing.T) {
	dir := t.TempDir()
	ready := make(chan struct{}, 2)
	goNow := make(chan struct{})
	results := make(chan onboardingOpportunity, 2)
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			// Both previews see the same unused binding before either claims it.
			if _, err := os.Stat(OnboardingPath(dir, "user")); !os.IsNotExist(err) {
				errs <- fmt.Errorf("preview: %v", err)
				return
			}
			ready <- struct{}{}
			<-goNow
			got, err := ReserveOnboarding(context.Background(), dir, "user", "binding", true, "", OnboardingContext{})
			results <- got
			errs <- err
		}()
	}
	<-ready
	<-ready
	close(goNow)
	claimed := 0
	for range 2 {
		got := <-results
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
		if got.Index != 0 {
			claimed++
		}
	}
	if claimed != 1 {
		t.Fatalf("same binding claimed %d opportunities", claimed)
	}
	// No process-local state is kept; a new call reloads the consumed opportunity.
	got, err := ReserveOnboarding(context.Background(), dir, "user", "binding", true, "status", OnboardingContext{})
	if err != nil || got.Index != 0 {
		t.Fatalf("restart retried %+v %v", got, err)
	}
	other, err := ReserveOnboarding(context.Background(), dir, "other user", "binding", true, "status", OnboardingContext{})
	if err != nil || other.Index != 1 {
		t.Fatalf("account isolation %+v %v", other, err)
	}
}

func TestNoteOnboardingUse(t *testing.T) {
	for _, c := range []struct{ name, account, kind string }{
		{"no account", "", "voice"},
		{"no feature", "user", ""},
	} {
		t.Run(c.name+" writes nothing", func(t *testing.T) {
			dir := t.TempDir()
			NoteOnboardingUse(dir, c.account, c.kind)
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Fatalf("state folder holds %d entries, want none", len(entries))
			}
		})
	}
	t.Run("each use is kept once next to the bindings", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := ReserveOnboarding(context.Background(), dir, "user", "g1@g.us", true, "", OnboardingContext{}); err != nil {
			t.Fatal(err)
		}
		NoteOnboardingUse(dir, "user", "voice")
		NoteOnboardingUse(dir, "user", "voice")
		NoteOnboardingUse(dir, "user", "pause")
		path := OnboardingPath(dir, "user")
		st, err := ReadOnboarding(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(st.Used) != 2 || !st.Used["voice"] || !st.Used["pause"] {
			t.Fatalf("used = %v, want voice and pause", st.Used)
		}
		if len(st.Bindings) != 1 || st.Bindings[0] != "g1@g.us" {
			t.Fatalf("bindings = %v, want the one reserved before", st.Bindings)
		}
		if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
			t.Fatalf("temp file left behind: %v", err)
		}
		if _, err := ReadOnboarding(OnboardingPath(dir, "other")); err != nil {
			t.Fatal(err)
		}
	})
}
