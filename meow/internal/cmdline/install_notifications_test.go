package cmdline

import (
	"bufio"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"walkie/internal/installer"
	"walkie/internal/outbound"
	"walkie/internal/push"
	"walkie/internal/statedir"
)

func TestInstallNotificationChoices(t *testing.T) {
	for _, choice := range []string{"later", "keep", "ntfy"} {
		t.Run(choice, func(t *testing.T) {
			noPushEnv(t)
			rec := newWizardHarness(t, "y\n\nnew\ny\n62800000001\n"+choice+"\ny\nn\n")
			var out bytes.Buffer
			rec.wizard.Out = &out
			rec.wizard.StartPairing = func(context.Context, string, string) (installer.PairResult, error) {
				if statedir.SessionFile(rec.wizard.StateDir, "topic") == "" {
					return installer.PairResult{}, statedir.WriteFile(filepath.Join(rec.wizard.StateDir, "topic"), "pairing-created-topic\n")
				}
				return installer.PairResult{}, nil
			}
			got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
			if err != nil || !got.Applied {
				t.Fatalf("wizard did not apply: %v, %s", err, out.String())
			}
			if !strings.Contains(out.String(), "phone alerts    "+choice) {
				t.Fatalf("notification choice missing from review: %s", out.String())
			}
			topic := push.NtfyTopic(rec.wizard.StateDir)
			if choice == "ntfy" && topic == "" {
				t.Fatal("explicit notification setup left no topic")
			}
			if choice != "ntfy" && topic != "" {
				t.Fatalf("deferred setup enabled notifications: %q", topic)
			}
		})
	}
	for _, ending := range []string{"", "n\n"} {
		rec := newWizardHarness(t, "y\n\nlater\nntfy\n"+ending)
		_, _ = rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
		if len(rec.written) != 0 || statedir.SessionFile(rec.wizard.StateDir, "topic") != "" {
			t.Fatal("unconfirmed install changed configuration")
		}
	}
}

func TestInstallNotificationConsentAndTest(t *testing.T) {
	for _, ending := range []string{"n\n", "y\nn\n", "y\ny\n"} {
		t.Run(strings.ReplaceAll(ending, "\n", "/"), func(t *testing.T) {
			noPushEnv(t)
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests++; w.WriteHeader(http.StatusOK) }))
			defer server.Close()
			rec := newWizardHarness(t, "y\n\nlater\ncustom\n"+server.URL+"\ny\n"+ending)
			var out bytes.Buffer
			rec.wizard.Out = &out
			got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
			if err != nil || !got.Applied {
				t.Fatalf("wizard: %v, %s", err, out.String())
			}
			if ending == "n\n" {
				if requests != 0 || statedir.SessionFile(rec.wizard.StateDir, "ntfy-url") != "" {
					t.Fatal("declined test sent or saved custom configuration")
				}
			} else {
				if requests != 1 {
					t.Fatalf("test sent %d requests", requests)
				}
				if strings.TrimSpace(statedir.SessionFile(rec.wizard.StateDir, "ntfy-url")) != server.URL {
					t.Fatal("confirmed server was not saved")
				}
				if ending == "y\nn\n" && !strings.Contains(out.String(), "receipt unconfirmed") {
					t.Fatal("submission was confused with phone receipt")
				}
				if ending == "y\ny\n" && !strings.Contains(out.String(), "phone receipt confirmed") {
					t.Fatal("confirmed receipt was not recorded")
				}
			}
		})
	}
}

func TestInstallNotificationKeepsExistingConfiguration(t *testing.T) {
	noPushEnv(t)
	rec := newWizardHarness(t, "y\n\nlater\nlater\ny\n")
	for name, value := range map[string]string{"topic": "existing-topic\n", "ntfy-url": "https://existing.example\n", "ntfy-token": "keep-secret\n"} {
		if err := os.MkdirAll(rec.wizard.StateDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := statedir.WriteFile(filepath.Join(rec.wizard.StateDir, name), value); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
		t.Fatal(err)
	}
	if push.NtfyTopic(rec.wizard.StateDir) != "existing-topic" || push.NtfyToken(rec.wizard.StateDir) != "keep-secret" {
		t.Fatal("later disabled existing configuration")
	}
}

func TestInstallNotificationFailuresPreserveSettings(t *testing.T) {
	for _, failure := range []string{"unauthorized", "server error", "network", "save"} {
		t.Run(failure, func(t *testing.T) {
			noPushEnv(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if failure == "unauthorized" {
					w.WriteHeader(http.StatusUnauthorized)
				} else if failure == "server error" {
					w.WriteHeader(http.StatusInternalServerError)
				}
			}))
			defer server.Close()
			if failure == "network" {
				server.Close()
			}
			rec := newWizardHarness(t, "y\n\nlater\ncustom\n"+server.URL+"\ny\ny\n")
			var out bytes.Buffer
			rec.wizard.Out = &out
			for name, value := range map[string]string{"topic": "old-topic\n", "ntfy-url": "https://old.example\n", "ntfy-token": "test-secret\n"} {
				if err := os.MkdirAll(rec.wizard.StateDir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := statedir.WriteFile(filepath.Join(rec.wizard.StateDir, name), value); err != nil {
					t.Fatal(err)
				}
			}
			if failure == "save" {
				// Lock only ntfy-token, so topic and ntfy-url are written and then the third
				// write fails. A save renames a new file over the old one, and a locked file
				// refuses that. The lock is a macOS file flag, so other systems skip this case.
				if runtime.GOOS != "darwin" {
					t.Skip("the file lock used here needs macOS")
				}
				token := filepath.Join(rec.wizard.StateDir, "ntfy-token")
				if err := exec.Command("chflags", "uchg", token).Run(); err != nil {
					t.Fatal(err)
				}
				// Unlock at the end, so the temp folder can be removed.
				t.Cleanup(func() { exec.Command("chflags", "nouchg", token).Run() })
			}
			got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
			if err != nil || !got.Applied {
				t.Fatalf("optional failure broke install: %v", err)
			}
			if push.NtfyURL(rec.wizard.StateDir) != "https://old.example" || push.NtfyToken(rec.wizard.StateDir) != "test-secret" || push.NtfyTopic(rec.wizard.StateDir) != "old-topic" {
				t.Fatal("failed test/configuration lost previous settings")
			}
			if failure == "save" {
				// The wizard hides the reason, so call the save itself to read its error.
				err := outbound.SaveNtfyConfig(rec.wizard.StateDir, "https://new.example", "new-secret", "new-topic")
				if err == nil || !strings.Contains(err.Error(), "ntfy-token") {
					t.Fatalf("save error does not name the token: %v", err)
				}
				if push.NtfyTopic(rec.wizard.StateDir) != "old-topic" || push.NtfyURL(rec.wizard.StateDir) != "https://old.example" {
					t.Fatal("failed save left a new topic or server behind")
				}
			}
			if strings.Contains(out.String(), "test-secret") || strings.Contains(out.String(), "phone receipt confirmed") {
				t.Fatal("failure leaked a credential or claimed receipt")
			}
		})
	}
}

func TestInstallNotificationRejectsCredentialURL(t *testing.T) {
	rec := newWizardHarness(t, "y\n\nlater\ncustom\nhttps://user:do-not-print@example.test\ny\ny\n")
	var out bytes.Buffer
	rec.wizard.Out = &out
	if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err == nil {
		t.Fatal("credential URL accepted")
	}
	if len(rec.written) != 0 || strings.Contains(out.String(), "do-not-print") {
		t.Fatal("invalid URL caused a write or credential disclosure")
	}
}

// TestInstallAlertsDefault checks that only a real saved topic makes keep the default, and
// that the alerts list takes a number, Enter or the old word.
func TestInstallAlertsDefault(t *testing.T) {
	cases := []struct {
		name, topic, answer, want string
		topicFile                 bool
		fails                     bool
	}{
		{name: "no topic file", answer: "", want: "ntfy"},
		{name: "empty topic", topicFile: true, topic: "\n", answer: "", want: "ntfy"},
		{name: "topic off", topicFile: true, topic: "off\n", answer: "", want: "ntfy"},
		{name: "saved topic", topicFile: true, topic: "saved-topic\n", answer: "", want: "keep"},
		{name: "1 is ntfy when nothing is saved", answer: "1", want: "ntfy"},
		{name: "2 is custom when nothing is saved", answer: "2\nhttps://ntfy.example", want: "custom"},
		{name: "3 is later when nothing is saved", answer: "3", want: "later"},
		{name: "1 is keep when a topic is saved", topicFile: true, topic: "saved-topic\n", answer: "1", want: "keep"},
		{name: "4 is later when a topic is saved", topicFile: true, topic: "saved-topic\n", answer: "4", want: "later"},
		{name: "old word in any case", answer: "NTFY", want: "ntfy"},
		{name: "old word keep still works", answer: "keep", want: "keep"},
		{name: "out of range", answer: "4", fails: true},
		{name: "zero", answer: "0", fails: true},
		{name: "junk", answer: "sometimes", fails: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			noPushEnv(t)
			base := newWizardHarness(t, "")
			if c.topicFile {
				os.MkdirAll(base.wizard.StateDir, 0700)
				if err := statedir.WriteFile(filepath.Join(base.wizard.StateDir, "topic"), c.topic); err != nil {
					t.Fatal(err)
				}
			}
			var out bytes.Buffer
			answers := "y\n\nlater\n" + c.answer + "\nn\n"
			rec := (&wizardH{home: base.home, in: strings.NewReader(answers), out: &out, dir: base.wizard.StateDir}).wizard()
			got, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true})
			if c.fails {
				if err == nil {
					t.Fatalf("answer %q was taken as %q", c.answer, got.Notifications)
				}
				return
			}
			if err != nil {
				t.Fatalf("wizard: %v\n%s", err, out.String())
			}
			if got.Notifications != c.want {
				t.Fatalf("alerts = %q, want %q\n%s", got.Notifications, c.want, out.String())
			}
			text := out.String()
			saved := c.topic == "saved-topic\n"
			want := []string{"recommended", "1) ntfy ", "2) custom ", "3) later ", "Choose 1-3 [1]:"}
			if saved {
				want = []string{"recommended", "1) keep ", "2) ntfy ", "3) custom ", "4) later ", "Choose 1-4 [1]:"}
			}
			for _, w := range want {
				if !strings.Contains(text, w) {
					t.Fatalf("output lacks %q:\n%s", w, text)
				}
			}
			if !saved && strings.Contains(text, ") keep ") {
				t.Fatalf("keep listed with nothing saved:\n%s", text)
			}
		})
	}
}

// The topic is what the user types into the ntfy app, so it stands out, and the test question
// sits apart from the text above it.
func TestNtfyStepShowsTheTopicApart(t *testing.T) {
	cases := []struct {
		choice  string
		color   bool
		answers string
	}{
		{"ntfy", false, "y\n\n\n1\ny\nn\n"},
		{"ntfy", true, "y\n\n\n1\ny\nn\n"},
		{"custom", true, "y\n\n\n2\nhttps://push.example.invalid\ny\nn\n"},
	}
	for _, c := range cases {
		color := c.color
		rec := newWizardHarness(t, c.answers)
		var out bytes.Buffer
		rec.wizard.Out, rec.wizard.Color = &out, color
		if _, err := rec.wizard.Run(context.Background(), installer.Choices{Custom: true}); err != nil {
			t.Fatal(err)
		}
		got := out.String()
		topic := rec.wizard.NotificationTopic
		if topic == "" {
			t.Fatal("no topic was made")
		}
		want := topic
		if color {
			want = "\x1b[" + installer.SgrAccent + "m" + topic + "\x1b[0m"
		}
		if !strings.Contains(got, want) {
			t.Fatalf("%s color=%v: topic not shown as %q:\n%q", c.choice, color, want, got)
		}
		plain := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(got, "")
		if !regexp.MustCompile(regexp.QuoteMeta(topic) + `\n\n` + regexp.QuoteMeta(installer.Indent) + `Subscribed\? Send one test push\? \[y/N\]`).MatchString(plain) {
			t.Fatalf("%s color=%v: no blank line before the test question:\n%s", c.choice, color, plain)
		}
	}
}

// A topic that is also a word on the line colors only the topic.
func TestNtfyTopicColorSkipsTheSameWordElsewhere(t *testing.T) {
	rec := newWizardHarness(t, "n\n")
	var out bytes.Buffer
	rec.wizard.Out, rec.wizard.Color = &out, true
	rec.wizard.NotificationTopic = "alerts"
	rec.wizard.NotificationResult = "subscription and test pending"
	rec.wizard.TestNotifications(installer.Choices{Notifications: "ntfy"})
	got := out.String()
	if strings.Count(got, "\x1b["+installer.SgrAccent+"malerts\x1b[0m") != 1 || !strings.Contains(got, "Phone alerts:\n") {
		t.Fatalf("want only the topic colored:\n%q", got)
	}
}

// alertsStep runs only the phone alerts step, with the pairing and the answer to the test
// question set, and returns what it printed.
func alertsStep(t *testing.T, rec *wizardHarness, pairing installer.PairResult, choices installer.Choices) string {
	t.Helper()
	var out bytes.Buffer
	rec.wizard.Out = &out
	rec.wizard.In = bufio.NewScanner(strings.NewReader("n\n"))
	rec.wizard.NotificationTopic = "walkie-a53d0neq8k6dsx96"
	rec.wizard.NotificationResult = "subscription and test pending"
	rec.wizard.Pairing = pairing
	rec.wizard.TestNotifications(choices)
	return out.String()
}

const (
	alertsTopic     = "walkie-a53d0neq8k6dsx96"
	alertsInstall   = installer.Indent + "  1. Install the ntfy app: App Store (iPhone) or Play Store (Android).\n"
	alertsQuestion  = "\n\n" + installer.Indent + "Subscribed? Send one test push? [y/N] "
	alertsFirstText = "Phone alerts: install the ntfy app, tap +, and paste the topic below."
)

// Linked now, with an Announcement: the instruction line and then the topic alone go there, and
// the steps say to paste the topic that was sent.
func TestAlertsStepSendsTheTopicToTheOwnChat(t *testing.T) {
	rec := newWizardHarness(t, "")
	got := alertsStep(t, rec, installer.PairResult{Linked: true}, installer.Choices{Notifications: "ntfy"})
	if !slices.Equal(rec.noted, []string{alertsFirstText, alertsTopic}) {
		t.Fatalf("noted %q, want the instruction line and the topic alone", rec.noted)
	}
	want := "\n" + installer.Indent + "Phone alerts:\n" + alertsInstall +
		installer.Indent + "  2. In the app, tap + and paste the topic we just sent to your own chat in\n" +
		installer.Indent + "     WhatsApp, or type it:\n\n" +
		installer.Indent + "       " + alertsTopic + alertsQuestion
	if !strings.HasPrefix(got, want) {
		t.Fatalf("--- want ---\n%s\n--- got ---\n%s", want, got)
	}
}

// Every other case sends nothing that counts: step 2 says to type the topic, nothing names
// WhatsApp, and no error or warning shows.
func TestAlertsStepWithoutAWhatsAppSendTellsTheUserToType(t *testing.T) {
	cases := map[string]struct {
		pairing installer.PairResult
		fail    func(text string) bool
		sent    int
	}{
		"not linked in this run, or reuse": {pairing: installer.PairResult{}},
		"linked but the own chat refuses it": {
			pairing: installer.PairResult{Linked: true},
			fail:    func(string) bool { return true },
		},
		"the first message fails": {
			pairing: installer.PairResult{Linked: true},
			fail:    func(text string) bool { return text == alertsFirstText },
		},
		"the topic message fails after the first went": {
			pairing: installer.PairResult{Linked: true},
			fail:    func(text string) bool { return text == alertsTopic },
			sent:    1,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rec := newWizardHarness(t, "")
			rec.noteFail = tc.fail
			got := alertsStep(t, rec, tc.pairing, installer.Choices{Notifications: "ntfy"})
			if len(rec.noted) != tc.sent {
				t.Fatalf("noted %q, want %d texts", rec.noted, tc.sent)
			}
			want := "\n" + installer.Indent + "Phone alerts:\n" + alertsInstall +
				installer.Indent + "  2. In the app, tap + and enter this topic:\n\n" +
				installer.Indent + "       " + alertsTopic + alertsQuestion
			if !strings.HasPrefix(got, want) {
				t.Fatalf("--- want ---\n%s\n--- got ---\n%s", want, got)
			}
			if strings.Contains(got, "WhatsApp") || strings.Contains(got, "▲") || strings.Contains(got, "NOT SENT") {
				t.Fatalf("a failed or skipped send showed up:\n%s", got)
			}
		})
	}
}

// A custom server is named in the first message and in step 2, whether or not WhatsApp got it.
func TestAlertsStepNamesACustomServer(t *testing.T) {
	const server = "https://push.example.com"
	choices := installer.Choices{Notifications: "custom", NotifyServer: server}
	rec := newWizardHarness(t, "")
	got := strings.Join(strings.Fields(alertsStep(t, rec, installer.PairResult{Linked: true}, choices)), " ")
	wantFirst := "Phone alerts: install the ntfy app, add the server " + server + ", tap +, and paste the topic below."
	if !slices.Equal(rec.noted, []string{wantFirst, alertsTopic}) {
		t.Fatalf("noted %q", rec.noted)
	}
	if !strings.Contains(got, "2. In the app, add the server "+server+", tap + and paste the topic we just sent to your own chat in WhatsApp, or type it:") {
		t.Fatalf("step 2 lacks the server:\n%s", got)
	}
	rec = newWizardHarness(t, "")
	got = strings.Join(strings.Fields(alertsStep(t, rec, installer.PairResult{}, choices)), " ")
	if len(rec.noted) != 0 || !strings.Contains(got, "2. In the app, add the server "+server+", tap + and enter this topic:") {
		t.Fatalf("noted %q, step 2:\n%s", rec.noted, got)
	}
}

// A link whose community could not be made still has the own chat, so the topic goes there.
func TestAlertsStepSendsTheTopicAfterALinkWithoutItsCommunity(t *testing.T) {
	rec := newWizardHarness(t, "")
	alertsStep(t, rec, installer.PairResult{LinkedOnly: true}, installer.Choices{Notifications: "ntfy"})
	if !slices.Equal(rec.noted, []string{alertsFirstText, alertsTopic}) {
		t.Fatalf("noted %q, want the instruction line and the topic", rec.noted)
	}
}
