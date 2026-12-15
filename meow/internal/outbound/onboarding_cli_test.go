package outbound

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"walkie/internal/delivery"
	"walkie/internal/statedir"
)

func TestOnboardingInfo(t *testing.T) {
	const group = "g1@g.us"
	cases := []struct {
		name, text, group, state string
		fail                     string
		quickStartOnly, none     bool
	}{
		{name: "not a session number", text: "x", fail: "invalid session number"},
		{name: "session with no group", text: "1", fail: "session has no group"},
		{name: "onboarding file that does not parse", text: "1", group: group, state: "{", fail: "cannot read onboarding state"},
		{name: "first group gets the quick start", text: "1", group: group, quickStartOnly: true},
		{name: "this group is bound already", text: "1", group: group, state: `{"bindings":["g1@g.us"],"seen":{}}`, none: true},
		{name: "three groups spent the budget", text: "1", group: group, state: `{"bindings":["a@g.us","b@g.us","c@g.us"],"seen":{}}`, none: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("HOME", t.TempDir())
			d := statedir.SessionDir(dir, 1)
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
			if c.group != "" {
				if err := os.WriteFile(filepath.Join(d, "group"), []byte(c.group), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.state != "" {
				path := delivery.OnboardingPath(dir, "user")
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(c.state), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r := OnboardingInfo(dir, "user", c.text)
			if c.fail != "" {
				if r.OK || r.Error != c.fail {
					t.Fatalf("response = %+v, want the failure %q", r, c.fail)
				}
				return
			}
			if !r.OK {
				t.Fatal(r.Error)
			}
			var got struct {
				Candidates map[string]string `json:"candidates"`
			}
			if err := json.Unmarshal([]byte(r.Parts["context"]), &got); err != nil {
				t.Fatal(err)
			}
			if c.none && len(got.Candidates) != 0 {
				t.Fatalf("candidates = %v, want none", got.Candidates)
			}
			if c.quickStartOnly && (len(got.Candidates) != 1 || got.Candidates["quick-start"] == "") {
				t.Fatalf("candidates = %v, want quick-start only", got.Candidates)
			}
		})
	}
}
