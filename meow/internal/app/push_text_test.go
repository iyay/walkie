package app

import (
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/outbound"
	"walkie/internal/statedir"
)

// Both push paths are checked: the first line of the text, and a push text the caller gave.
// The WhatsApp text stays as it was, and the note never repeats the matched text.
func TestSendReplacesASecretPushText(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	doctorSession(t, s, dir, 1)
	statedir.WriteFile(filepath.Join(dir, "topic"), "push-topic\n")
	for _, args := range [][]string{
		{"--ask", "see build.internal.example.org key sk-abcdef"},
		{"--ask", "plain text", "push to build.internal.example.org"},
	} {
		var out, errOut strings.Builder
		c := &cli{Env: clienv.Env{Dir: dir, Out: &out, Err: &errOut}}
		opt, code := outbound.ParseSend(&c.Env, append([]string{"1"}, args...))
		if code != 0 {
			t.Fatalf("parse %v: %d", args, code)
		}
		p := outbound.BuildPush(&c.Env, opt, statedir.SessionDir(dir, 1))
		if p == nil || p.Note != delivery.PushTextPlain {
			t.Fatalf("%v: push %+v", args, p)
		}
		note := errOut.String()
		if !strings.HasPrefix(note, "note: push text replaced, it looked like ") || strings.Contains(note, "example.org") {
			t.Fatalf("%v: note %q", args, note)
		}
		if opt.Text == delivery.PushTextPlain {
			t.Fatalf("the WhatsApp text changed")
		}
	}
}

// The whole first line is checked before it is cut to fit a push, and ordinary script and app
// names pass.
func TestPushTextCheckedBeforeTheCut(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	doctorSession(t, s, dir, 1)
	statedir.WriteFile(filepath.Join(dir, "topic"), "push-topic\n")
	c := &cli{Env: clienv.Env{Dir: dir, Out: &strings.Builder{}, Err: &strings.Builder{}}}
	text := "Deploy is done and the new staging webhook secret is now " + strings.Repeat("f3a9", 10)
	opt, _ := outbound.ParseSend(&c.Env, []string{"1", "--ask", text})
	if p := outbound.BuildPush(&c.Env, opt, statedir.SessionDir(dir, 1)); p == nil || p.Note != delivery.PushTextPlain {
		t.Fatalf("push %+v", p)
	}
	for _, ok := range []string{"edit install.sh", "opened Terminal.app", "logo.ai export"} {
		if got, kind := delivery.SafePushText(ok); kind != "" {
			t.Errorf("%q replaced as %s (%q)", ok, kind, got)
		}
	}
}
