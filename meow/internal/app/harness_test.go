package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/harnessrt"
	"walkie/internal/lifecycle"
)

// clearHarnessEnv drops every harness variable the shells of this machine may carry, so a
// test only sees what it sets itself.
func clearHarnessEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"WALKIE_HARNESS", "CODEX_THREAD_ID", "CODEX_SESSION_ID",
		"PI_SESSION_ID", "CLAUDECODE", "CLAUDE_CODE_SESSION_ID",
		"OPENCODE_SESSION_ID",
		// A Herdr app terminal sets this, and a start inside one asks hc about it.
		"HC_TERMINAL_ID",
		// A walkie-managed shell exports its own launch claim, which the start guard
		// would read as the test's. Drop it, so every test starts a session of its own.
		"WALKIE_GROUP", "WALKIE_LAUNCH", "WALKIE_WORKSPACE",
	} {
		t.Setenv(k, "")
	}
}

func TestHarnessIdentityDetection(t *testing.T) {
	cases := []struct {
		env              map[string]string
		name, tag, short string
		id               string
	}{
		{map[string]string{}, "Agent", "agent", "ag", ""},
		{map[string]string{"CLAUDECODE": "1", "CLAUDE_CODE_SESSION_ID": "c-1"}, "Claude Code", "claude", "cc", "c-1"},
		{map[string]string{"PI_SESSION_ID": "s-1"}, "OMP", "omp", "op", "s-1"},
		{map[string]string{"CODEX_THREAD_ID": "t-1"}, "Codex", "codex", "cx", "t-1"},
		// The order the scripts always used: Codex wins over omp, omp over Claude Code.
		{map[string]string{"CODEX_THREAD_ID": "t-1", "PI_SESSION_ID": "s-1", "CLAUDECODE": "1"}, "Codex", "codex", "cx", "t-1"},
		{map[string]string{"PI_SESSION_ID": "s-1", "CLAUDECODE": "1"}, "OMP", "omp", "op", "s-1"},
		// A shell can set both. The thread id is the one `codex queue` knows, so it wins.
		{map[string]string{"CODEX_THREAD_ID": "t-1", "CODEX_SESSION_ID": "root-1"}, "Codex", "codex", "cx", "t-1"},
		// WALKIE_HARNESS names the harness, and keeps its own name in the group tag rules.
		{map[string]string{"WALKIE_HARNESS": "Hermes", "CODEX_THREAD_ID": "t-1"}, "Hermes", "hermes", "ag", ""},
		{map[string]string{"WALKIE_HARNESS": "[My] Bot"}, "[My] Bot", "my", "ag", ""},
		{map[string]string{"WALKIE_HARNESS": "Émile2"}, "Émile2", "mile2", "ag", ""},
		// OpenCode is never guessed from a variable: its plugin names the session.
		{map[string]string{"OPENCODE_SESSION_ID": "ses_1"}, "Agent", "agent", "ag", ""},
	}
	for _, c := range cases {
		clearHarnessEnv(t)
		for k, v := range c.env {
			t.Setenv(k, v)
		}
		got := harnessrt.DetectIdentity()
		if got.Name != c.name || got.Tag != c.tag || got.Short != c.short || got.ID != c.id {
			t.Fatalf("env %v: identity %+v, want name %q tag %q short %q id %q", c.env, got, c.name, c.tag, c.short, c.id)
		}
	}
}

// codexIDCases lists each Codex environment with the id start and exit must use.
var codexIDCases = []struct {
	name, thread, session, want string
}{
	{"thread id only", "t-1", "", "t-1"},
	{"session id only", "", "root-1", "root-1"},
	{"both set to different values", "t-1", "root-1", "t-1"},
	{"neither", "", "", ""},
}

func TestCodexIDPrefersTheThreadID(t *testing.T) {
	for _, c := range codexIDCases {
		t.Run(c.name, func(t *testing.T) {
			clearHarnessEnv(t)
			t.Setenv("CODEX_THREAD_ID", c.thread)
			t.Setenv("CODEX_SESSION_ID", c.session)
			if got := harnessrt.HarnessID("Codex"); got != c.want {
				t.Fatalf("harnessrt.HarnessID(Codex) = %q, want %q", got, c.want)
			}
			// Exit finds its session with this id, so it must match the one start stored.
			if got := lifecycle.HarnessSessionID("codex"); got != c.want {
				t.Fatalf("lifecycle.HarnessSessionID(codex) = %q, want %q", got, c.want)
			}
		})
	}
}

func TestCodexStartBindsTheThreadIDWithNoFlags(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "shop-api")
	clearHarnessEnv(t)
	t.Setenv("CODEX_THREAD_ID", "t-1")
	t.Setenv("CODEX_SESSION_ID", "root-1")
	code, out, errOut := runTestCLI(t, dir, "start", "work", "--model", "gpt-5 · high")
	if code != 0 {
		t.Fatalf("start: exit %d (%q %q)", code, out, errOut)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "harness")); got != "Codex" {
		t.Fatalf("stored harness is %q, want Codex", got)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "harness-id")); got != "t-1" {
		t.Fatalf("stored harness id is %q, want the thread id", got)
	}
}

func TestHarnessIdentityBindsTheSession(t *testing.T) {
	stubOpenCodeModel(t)
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	enterTestRepo(t, "shop-api")
	clearHarnessEnv(t)

	// An adapter names its own harness and session: the stored harness and its id come from the callback.
	code, out, errOut := runTestCLI(t, dir, "start", "work", "--harness", "OpenCode", "--harness-id", "ses_abc")
	if code != 0 {
		t.Fatalf("start with an explicit identity: exit %d (%q %q)", code, out, errOut)
	}
	if len(wa.madeNames) != 1 || wa.madeNames[0] != "#1 "+strings.TrimSpace(readSessionFile(t, dir, 1, "name")) {
		t.Fatalf("group names %q, want the word and number of session 1", wa.madeNames)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "harness")); got != "OpenCode" {
		t.Fatalf("stored harness is %q", got)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "harness-id")); got != "ses_abc" {
		t.Fatalf("stored harness id is %q", got)
	}
	// pi names itself too, and keeps its own tag instead of falling back to AGENT.
	if code, out, errOut := runTestCLI(t, dir, "start", "other", "--harness-id", "p-1", "--harness", "pi"); code != 0 {
		t.Fatalf("start as pi: exit %d (%q %q)", code, out, errOut)
	}
	if len(wa.madeNames) != 2 || wa.madeNames[1] != "#2 "+strings.TrimSpace(readSessionFile(t, dir, 2, "name")) {
		t.Fatalf("group names %q, want the word and number of session 2", wa.madeNames)
	}
	// The list names the harness each live session belongs to.
	code, out, errOut = runTestCLI(t, dir, "ls")
	if code != 0 {
		t.Fatalf("ls: exit %d (%q)", code, errOut)
	}
	for _, want := range []string{"harness OpenCode", "harness pi"} {
		if !strings.Contains(out, want) {
			t.Fatalf("ls should name the harness, want %q in %q", want, out)
		}
	}
	// A second harness running at the same time keeps its own number and group, and nothing
	// renames a group because the detection changed.
	t.Setenv("CLAUDECODE", "1")
	if code, out, errOut := runTestCLI(t, dir, "start", "third"); code != 0 {
		t.Fatalf("start under Claude Code: exit %d (%q %q)", code, out, errOut)
	}
	if len(wa.madeNames) != 3 || wa.madeNames[2] != "#3 "+strings.TrimSpace(readSessionFile(t, dir, 3, "name")) {
		t.Fatalf("group names %q, want a third group", wa.madeNames)
	}
	if len(wa.renamed) != 0 {
		t.Fatalf("starting a session must not rename an older group, got %q", wa.renamed)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "harness")); got != "OpenCode" {
		t.Fatalf("the first session changed its harness to %q", got)
	}
}

func TestHarnessIdentityRefusesWhatItCannotBind(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)

	bad := [][]string{
		{"start", "x", "--harness-id", "only-an-id"},
		{"start", "x", "--harness", "Nope"},
		{"start", "x", "--harness", "OpenCode", "--harness-id", "bad\nid"},
		{"start", "x", "--harness", "OpenCode", "--harness-id", "   "},
		{"start", "x", "--harness", "OpenCode", "--harness-id", strings.Repeat("i", 129)},
		{"start", "x", "--harness", "OpenCode", "--harness-id"},
	}
	for _, args := range bad {
		if code, out, errOut := runTestCLI(t, dir, args...); code != 2 {
			t.Fatalf("%v: exit %d, want 2 (out %q err %q)", args, code, out, errOut)
		}
	}
	// WALKIE_HARNESS is the user's word on which harness this is; a flag that disagrees is a
	// conflict, not a preference to resolve silently.
	t.Setenv("WALKIE_HARNESS", "Hermes")
	if code, _, errOut := runTestCLI(t, dir, "start", "x", "--harness", "OpenCode"); code != 2 || !strings.Contains(errOut, "conflicts") {
		t.Fatalf("conflicting harness: exit %d, err %q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1")); !os.IsNotExist(err) {
		t.Fatalf("a refused identity must start no session: %v", err)
	}
}

// Every reader trims the harness-id file, so an id given with spaces around it must be read the
// same way. Otherwise the session's own agent looks like another owner, and a padded copy of an
// id that session 2 holds looks free.
func TestHarnessIdentityTrimsTheSpacesAroundAnID(t *testing.T) {
	clearHarnessEnv(t)
	c := newCLI(t.TempDir())
	if err := os.MkdirAll(c.SessionDir(2), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.SessionDir(2), "harness-id"), []byte("held\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, id, want, refused string }{
		{name: "a space after", id: "held ", want: "held"},
		{name: "a space before", id: " held", want: "held"},
		{name: "spaces on both ends", id: " held ", want: "held"},
		{name: "a no-break space", id: "held ", want: "held"},
		{name: "a tab", id: "\theld", refused: "--harness-id must be one line"},
		{name: "a space inside", id: "he ld", want: "he ld"},
		{name: "only spaces", id: "   ", refused: "--harness-id needs a value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ident, err := harnessrt.NamedIdentity("Claude Code", true, tc.id, true)
			if tc.refused != "" {
				if err == nil || err.Error() != tc.refused {
					t.Fatalf("error %v, want %q", err, tc.refused)
				}
				return
			}
			if err != nil || ident.ID != tc.want {
				t.Fatalf("id %q (%v), want %q", ident.ID, err, tc.want)
			}
			if tc.want != "held" {
				return
			}
			if !harnessrt.OwnedBy("held", ident) {
				t.Fatal("the session's own agent with a padded id counts as another owner")
			}
			if m := harnessrt.IDHolder(&c.Env, 1, ident.ID); m != 2 {
				t.Fatalf("holder %d, want session 2", m)
			}
		})
	}
	// A harness sets its own variable, but a person can set it by hand, so it is a door too.
	for _, env := range []map[string]string{
		{"CLAUDECODE": "1", "CLAUDE_CODE_SESSION_ID": " held "},
		{"CODEX_THREAD_ID": "held "},
		{"PI_SESSION_ID": "held "},
	} {
		t.Run(fmt.Sprint(env), func(t *testing.T) {
			for k, v := range env {
				t.Setenv(k, v)
			}
			if got := harnessrt.DetectIdentity().ID; got != "held" {
				t.Fatalf("id %q, want held", got)
			}
		})
	}
}

func TestHarnessIdentityPiKeepsItsSessionID(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	t.Setenv("PI_SESSION_ID", "p-9")
	// pi names itself, and its id comes from the harness's own variable like omp's does.
	if code, out, errOut := runTestCLI(t, dir, "start", "work", "--harness", "pi"); code != 0 {
		t.Fatalf("start as pi: exit %d (%q %q)", code, out, errOut)
	}
	if got := strings.TrimSpace(readSessionFile(t, dir, 1, "harness-id")); got != "p-9" {
		t.Fatalf("pi session id is %q, want the harness's own", got)
	}
}
