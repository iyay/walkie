package cmdline

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/installer"
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
)

const lidQuestion = "Keep agents running with the lid closed? (recommended) [Y/n]"

// stubLid records each setup command the lid hold would run, so no test runs sudo or visudo.
// fail, when set, makes the sudo step fail the way a wrong password does.
func stubLid(t *testing.T, fail bool) *[]string {
	t.Helper()
	var ran []string
	old, oldUser := upkeep.LidCommand, upkeep.LidCurrentUser
	// A plain user name, so a runner whose name sudoers would refuse still runs the case.
	upkeep.LidCurrentUser = func() (string, error) { return "ana", nil }
	upkeep.LidCommand = func(name string, args ...string) error {
		ran = append(ran, name)
		if fail && name == "sudo" {
			return errors.New("sudo: 3 incorrect password attempts")
		}
		return nil
	}
	t.Cleanup(func() { upkeep.LidCommand, upkeep.LidCurrentUser = old, oldUser })
	return &ran
}

// The question shows only on a Mac with the hold off and keep awake on. Each answer decides
// what runs after the review, and nothing runs before it.
func TestInstallAsksAboutTheLid(t *testing.T) {
	cases := []struct {
		name               string
		mac, holdOn, rerun bool
		lid                string // the answers to the lid question, empty when it is not asked
		asked, held        bool
		review             string
	}{
		{name: "Enter is yes", mac: true, lid: "\n", asked: true, held: true, review: "on "},
		{name: "y is yes", mac: true, lid: "y\n", asked: true, held: true, review: "on "},
		{name: "n runs nothing", mac: true, lid: "n\n", asked: true, review: "off"},
		{name: "a typo asks again", mac: true, lid: "maybe\ny\n", asked: true, held: true, review: "on "},
		{name: "the hold is on already", mac: true, holdOn: true, review: "on "},
		{name: "keep awake is off", mac: true, rerun: true, review: "off"},
		{name: "not a Mac", mac: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := newWizardHarness(t, "y\n\n"+tc.lid+"later\nlater\ny\n")
			// After the harness, which installs its own refusing stub.
			ran := stubLid(t, false)
			var out bytes.Buffer
			rec.wizard.Out = &out
			rec.wizard.LidSupported = func() bool { return tc.mac }
			state := rec.wizard.StateDir
			if err := os.MkdirAll(state, 0700); err != nil {
				t.Fatal(err)
			}
			if tc.holdOn {
				if err := statedir.WriteFile(filepath.Join(state, "sleep-lid"), "on\n"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.rerun {
				// A used state folder is a re-run, and this one has keep awake off.
				if err := statedir.WriteFile(filepath.Join(state, "self"), "62800000001\n"); err != nil {
					t.Fatal(err)
				}
			}
			got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
			if err != nil || !got.Applied {
				t.Fatalf("install: %v\n%s", err, out.String())
			}
			text := out.String()
			if asked := strings.Contains(text, lidQuestion); asked != tc.asked {
				t.Fatalf("asked %v, want %v:\n%s", asked, tc.asked, text)
			}
			if tc.asked && !strings.Contains(text, "Walkie can keep this Mac awake with the lid closed, so your agents\n"+installer.Indent+"keep working. Turning it on asks for your password once.\n") {
				t.Fatalf("the explanation is missing:\n%s", text)
			}
			if strings.HasPrefix(tc.lid, "maybe") && !strings.Contains(text, "answer y or n") {
				t.Fatalf("a typo was taken as an answer:\n%s", text)
			}
			if tc.mac && !strings.Contains(text, "lid closed      "+tc.review) {
				t.Fatalf("the review row is not %q:\n%s", tc.review, text)
			}
			if !tc.mac && strings.Contains(text, "lid closed") {
				t.Fatalf("a lid row showed off a Mac:\n%s", text)
			}
			if held := len(*ran) != 0; held != tc.held {
				t.Fatalf("ran %q, want the hold turned on: %v", *ran, tc.held)
			}
			if tc.held {
				if strings.Join(*ran, " ") != "visudo sudo" || !upkeep.LidPreference(&clienv.Env{Dir: state}) {
					t.Fatalf("ran %q; the switch was not saved", *ran)
				}
				if !strings.Contains(text, installer.MarkLine("    lid closed    on", "✓")) {
					t.Fatalf("no Installing row for the lid:\n%s", text)
				}
			}
			if strings.Contains(text, "walkie sleep lid on.") {
				t.Fatalf("a next step asks for the lid with nothing failed:\n%s", text)
			}
		})
	}
}

// A failed sudo never fails the install: the row shows the reason and the next steps say how
// to turn the hold on later.
func TestInstallLidFailureKeepsTheInstallGoing(t *testing.T) {
	rec := newWizardHarness(t, "y\n\n\nlater\nlater\ny\n")
	// After the harness, which installs its own refusing stub.
	ran := stubLid(t, true)
	var out bytes.Buffer
	rec.wizard.Out = &out
	rec.wizard.LidSupported = func() bool { return true }
	got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
	if err != nil || !got.Applied {
		t.Fatalf("a failed lid hold failed the install: %v\n%s", err, out.String())
	}
	text := out.String()
	if strings.Join(*ran, " ") != "visudo sudo" || upkeep.LidPreference(&clienv.Env{Dir: rec.wizard.StateDir}) {
		t.Fatalf("ran %q, or the switch was saved after a failure", *ran)
	}
	if !strings.Contains(text, installer.MarkLine("    lid closed    on", "✗")) || !strings.Contains(text, "incorrect password") {
		t.Fatalf("no failed lid row with its reason:\n%s", text)
	}
	if !strings.Contains(text, "Keep agents running with the lid closed: walkie sleep lid on.") || !strings.Contains(text, "walkie is installed") {
		t.Fatalf("no next step for the lid, or the install did not finish:\n%s", text)
	}
}

// A yes to the lid is only a plan: a no at the review runs nothing and saves nothing.
func TestInstallLidYesThenReviewNoRunsNothing(t *testing.T) {
	rec := newWizardHarness(t, "y\n\n\nlater\nlater\nn\n")
	// After the harness, which installs its own refusing stub.
	ran := stubLid(t, false)
	rec.wizard.LidSupported = func() bool { return true }
	got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
	if err != nil || got.Applied {
		t.Fatalf("a no at the review applied: %v %+v", err, got)
	}
	if len(*ran) != 0 || upkeep.LidPreference(&clienv.Env{Dir: rec.wizard.StateDir}) {
		t.Fatalf("ran %q before a review yes", *ran)
	}
}
