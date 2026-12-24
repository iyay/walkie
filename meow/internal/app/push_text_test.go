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
		// The whole first line is checked, so a key that crosses the push cut is still caught.
		{"--ask", "Deploy is done and the new staging webhook secret is now " + strings.Repeat("f3a9", 10)},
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
