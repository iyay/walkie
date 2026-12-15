package delivery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"walkie/internal/statedir"
)

type onboardingState struct {
	Bindings []string        `json:"bindings"`
	Seen     map[string]bool `json:"seen"`
	// Used names the features the user already showed, so no tip offers one back.
	Used map[string]bool `json:"used,omitempty"`
}

type onboardingOpportunity struct {
	Index int    `json:"index"`
	Tip   string `json:"tip,omitempty"`
}

// The account is hashed so paths never contain contact details or caller input.
func OnboardingPath(dir, user string) string {
	sum := sha256.Sum256([]byte(user))
	return filepath.Join(dir, "onboarding", hex.EncodeToString(sum[:])+".json")
}

// ReserveOnboarding consumes an opportunity before delivery. A crash or timeout cannot
// turn an uncertain tip into another automatic attempt.
func ReserveOnboarding(ctx context.Context, dir, user, binding string, qualified bool, feature string, caps OnboardingContext) (onboardingOpportunity, error) {
	if !qualified {
		return onboardingOpportunity{}, nil
	}
	if user == "" || binding == "" {
		return onboardingOpportunity{}, errors.New("onboarding needs an account and binding")
	}
	path := OnboardingPath(dir, user)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return onboardingOpportunity{}, err
	}
	unlock, err := statedir.LockPathCtx(ctx, path+".lock", "onboarding")
	if err != nil {
		return onboardingOpportunity{}, err
	}
	defer unlock()
	st, err := ReadOnboarding(path)
	if err != nil {
		return onboardingOpportunity{}, err
	}
	for _, b := range st.Bindings {
		if b == binding {
			return onboardingOpportunity{}, nil
		}
	}
	if len(st.Bindings) >= 3 {
		return onboardingOpportunity{}, nil
	}
	st.Bindings = append(st.Bindings, binding)
	got := onboardingOpportunity{Index: len(st.Bindings)}
	if got.Index == 1 {
		got.Tip = "quick-start"
	} else if _, ok := OnboardingCatalog[feature]; ok && !st.Seen[feature] && OnboardingEligible(feature, caps) {
		got.Tip = feature
	}
	if got.Tip != "" {
		st.Seen[got.Tip] = true
	}
	data, err := json.Marshal(st)
	if err != nil {
		return onboardingOpportunity{}, err
	}
	if err = os.WriteFile(path+".tmp", data, 0600); err != nil {
		return onboardingOpportunity{}, err
	}
	if err = os.Rename(path+".tmp", path); err != nil {
		return onboardingOpportunity{}, err
	}
	return got, nil
}

// Readers share validation so corrupt state never advertises a fresh budget.
func ReadOnboarding(path string) (onboardingState, error) {
	st := onboardingState{Bindings: []string{}, Seen: map[string]bool{}}
	data, err := os.ReadFile(path)
	if err == nil {
		st = onboardingState{}
		if err := json.Unmarshal(data, &st); err != nil {
			return onboardingState{}, fmt.Errorf("cannot read onboarding: %w", err)
		}
		unique := map[string]bool{}
		for _, b := range st.Bindings {
			if b == "" || unique[b] {
				return onboardingState{}, errors.New("invalid onboarding bindings")
			}
			unique[b] = true
		}
		if st.Bindings == nil || st.Seen == nil || len(st.Bindings) > 3 {
			return onboardingState{}, errors.New("invalid onboarding state")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return onboardingState{}, err
	}
	if st.Seen == nil {
		st.Seen = map[string]bool{}
	}
	if st.Used == nil {
		st.Used = map[string]bool{}
	}

	return st, nil
}

// NoteOnboardingUse remembers a feature the user already showed, so no tip offers it back. A
// write that fails costs the deduplication only.
func NoteOnboardingUse(dir, account, kind string) {
	if kind == "" {
		return
	}
	if account == "" {
		return
	}
	path := OnboardingPath(dir, account)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: onboarding:", err)
		return
	}
	unlock, err := statedir.LockPathCtx(context.Background(), path+".lock", "onboarding")
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: onboarding:", err)
		return
	}
	defer unlock()
	st, err := ReadOnboarding(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: onboarding:", err)
		return
	}
	if st.Used[kind] {
		return
	}
	st.Used[kind] = true
	data, err := json.Marshal(st)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: onboarding:", err)
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: onboarding:", err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: onboarding:", err)
	}
}
