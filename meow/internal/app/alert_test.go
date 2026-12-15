package app

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"walkie/internal/cmdline"
	"walkie/internal/statedir"
)

// fakeNtfy is an ntfy server that keeps the path of each push it gets.
type fakeNtfy struct {
	mu    sync.Mutex
	paths []string
}

func (f *fakeNtfy) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func newFakeNtfy(t *testing.T) (*fakeNtfy, string) {
	t.Helper()
	f := &fakeNtfy{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return f, srv.URL
}

// runAlertCLI runs walkie alert with what the person types on stdin.
func runAlertCLI(t *testing.T, dir, typed string, args ...string) (int, string, string) {
	t.Helper()
	t.Setenv("WALKIE_STATE", dir)
	t.Setenv("NO_COLOR", "1")
	var out, errOut bytes.Buffer
	code := cmdline.RunCLI(context.Background(), append([]string{"alert"}, args...), strings.NewReader(typed), &out, &errOut)
	return code, out.String(), errOut.String()
}

// walkie alert runs only the phone alerts step of walkie install --custom, so a person can
// turn alerts on later without going through the whole wizard again.
func TestAlertCommandSetsUpPhoneAlerts(t *testing.T) {
	noPushEnv(t)
	topicRe := regexp.MustCompile(`^walkie-[a-z0-9]{16}$`)

	t.Run("ntfy.sh saves a topic and sends the test push", func(t *testing.T) {
		ntfy, url := newFakeNtfy(t)
		t.Setenv("WALKIE_NTFY_URL", url)
		dir := t.TempDir()
		code, out, errOut := runAlertCLI(t, dir, "ntfy\ny\ny\n")
		topic := strings.TrimSpace(statedir.SessionFile(dir, "topic"))
		if code != 0 || !topicRe.MatchString(topic) {
			t.Fatalf("alert ntfy: exit %d, topic %q (%q %q)", code, topic, out, errOut)
		}
		if got := ntfy.got(); len(got) != 1 || got[0] != "/"+topic {
			t.Fatalf("test pushes went to %q, want one to /%s", got, topic)
		}
		if !strings.Contains(out, "Phone alerts: phone receipt confirmed") {
			t.Fatalf("alert should say the test arrived, got %q", out)
		}
	})

	t.Run("an own server is saved after its test push", func(t *testing.T) {
		ntfy, url := newFakeNtfy(t)
		dir := t.TempDir()
		code, out, errOut := runAlertCLI(t, dir, "custom\n"+url+"\ny\ny\n")
		topic := strings.TrimSpace(statedir.SessionFile(dir, "topic"))
		if code != 0 || !topicRe.MatchString(topic) {
			t.Fatalf("alert custom: exit %d, topic %q (%q %q)", code, topic, out, errOut)
		}
		if got := strings.TrimSpace(statedir.SessionFile(dir, "ntfy-url")); got != url {
			t.Fatalf("ntfy-url is %q, want %q", got, url)
		}
		if got := ntfy.got(); len(got) != 1 || got[0] != "/"+topic {
			t.Fatalf("test pushes went to %q, want one to /%s", got, topic)
		}
	})

	t.Run("later keeps the saved topic and sends nothing", func(t *testing.T) {
		ntfy, url := newFakeNtfy(t)
		t.Setenv("WALKIE_NTFY_URL", url)
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "topic"), []byte("walkie-keepthisone00000\n"), 0600); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := runAlertCLI(t, dir, "later\n")
		if code != 0 {
			t.Fatalf("alert later: exit %d (%q %q)", code, out, errOut)
		}
		if got := strings.TrimSpace(statedir.SessionFile(dir, "topic")); got != "walkie-keepthisone00000" {
			t.Fatalf("topic is %q after later", got)
		}
		if got := ntfy.got(); len(got) != 0 {
			t.Fatalf("later sent pushes to %q", got)
		}
	})

	t.Run("off stops every push", func(t *testing.T) {
		ntfy, url := newFakeNtfy(t)
		t.Setenv("WALKIE_NTFY_URL", url)
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "topic"), []byte("walkie-keepthisone00000\n"), 0600); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := runAlertCLI(t, dir, "", "off")
		if code != 0 || strings.TrimSpace(statedir.SessionFile(dir, "topic")) != "off" {
			t.Fatalf("alert off: exit %d, topic %q (%q %q)", code, statedir.SessionFile(dir, "topic"), out, errOut)
		}
		if got := ntfy.got(); len(got) != 0 {
			t.Fatalf("off sent pushes to %q", got)
		}
	})

	t.Run("a bad answer changes nothing", func(t *testing.T) {
		dir := t.TempDir()
		code, _, errOut := runAlertCLI(t, dir, "nonsense\n")
		if code == 0 || errOut == "" {
			t.Fatalf("alert with a bad answer: exit %d (%q)", code, errOut)
		}
		if _, err := os.Stat(filepath.Join(dir, "topic")); !os.IsNotExist(err) {
			t.Fatalf("a bad answer wrote a topic: %v", err)
		}
	})

	t.Run("another argument gets the usage", func(t *testing.T) {
		code, _, errOut := runAlertCLI(t, t.TempDir(), "", "on")
		if code != 2 || !strings.Contains(errOut, "usage: walkie alert") {
			t.Fatalf("alert on: exit %d (%q)", code, errOut)
		}
	})
}
