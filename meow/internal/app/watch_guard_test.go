package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/cmdline"
	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/watching"
	"walkie/internal/wire"
)

// guardFixture makes a state folder with one session that should be watched: it has a group
// and a harness id, and nothing holds it back.
func guardFixture(t *testing.T, n int, harnessID string) (*cli, string) {
	t.Helper()
	// The hooks ask Claude's own list about the Claude Code above them. Tests started from a
	// Claude Code session have a real one above them, so the list comes from an empty folder.
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	dir := t.TempDir()
	c := &cli{Env: clienv.Env{Dir: dir}}
	sd := c.SessionDir(n)
	if err := os.MkdirAll(sd, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"group": "120363@g.us\n", "harness-id": harnessID + "\n"} {
		if err := statedir.WriteFile(filepath.Join(sd, name), data); err != nil {
			t.Fatal(err)
		}
	}
	return c, dir
}

// runWatchGuard feeds one hook payload to the guard and returns the exit code and the output.
func runWatchGuard(t *testing.T, dir, payload string) (int, string) {
	t.Helper()
	var out strings.Builder
	c := &cli{Env: clienv.Env{Dir: dir, In: strings.NewReader(payload), Out: &out, Err: &out}}
	code := watching.WatchGuard(&c.Env, c.In)
	return code, out.String()
}

func TestShouldWatchOnlyWhenNothingHoldsTheSessionBack(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, c *cli)
		want  bool
	}{
		{"group, no marks, no watcher", func(t *testing.T, c *cli) {}, true},
		{"no group", func(t *testing.T, c *cli) { os.Remove(filepath.Join(c.SessionDir(1), "group")) }, false},
		{"empty group", func(t *testing.T, c *cli) { statedir.WriteFile(filepath.Join(c.SessionDir(1), "group"), "\n") }, false},
		{"stop mark", func(t *testing.T, c *cli) { statedir.WriteFile(filepath.Join(c.SessionDir(1), "stop"), "") }, false},
		{"idle mark", func(t *testing.T, c *cli) { statedir.WriteFile(filepath.Join(c.SessionDir(1), "idle"), "") }, false},
		{"daemon off mark", func(t *testing.T, c *cli) { statedir.WriteFile(clienv.OffMark(&c.Env), "") }, false},
		{"live watcher", func(t *testing.T, c *cli) {
			if err := watching.WriteLease(&c.Env, 1); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"expired lease is no watcher", func(t *testing.T, c *cli) {
			lease := clienv.WatchLease{Pid: os.Getpid(), Beat: time.Now().Add(-time.Hour).Unix()}
			data, _ := json.Marshal(lease)
			statedir.WriteFile(clienv.LeasePath(&c.Env, 1), string(data)+"\n")
		}, true},
		{"session folder is gone", func(t *testing.T, c *cli) { os.RemoveAll(c.SessionDir(1)) }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := guardFixture(t, 1, "c-1")
			tc.setup(t, c)
			if got := watching.ShouldWatch(&c.Env, 1); got != tc.want {
				t.Fatalf("ShouldWatch = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWatchGuardBlocksAStopWhileTheSessionShouldBeWatched(t *testing.T) {
	_, dir := guardFixture(t, 3, "c-9")
	code, out := runWatchGuard(t, dir, `{"session_id":"c-9","stop_hook_active":false}`)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	var answer struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &answer); err != nil {
		t.Fatalf("output %q: %v", out, err)
	}
	if answer.Decision != "block" {
		t.Fatalf("decision %q, want block (output %q)", answer.Decision, out)
	}
	if !strings.Contains(answer.Reason, "walkie watch 3") || !strings.Contains(answer.Reason, "run_in_background") {
		t.Fatalf("reason does not name the watch call: %q", answer.Reason)
	}
	if strings.Contains(answer.Reason, "accepted") {
		t.Fatalf("reason names a reply to settle, but none is uncertain: %q", answer.Reason)
	}
}

func TestWatchGuardListsUncertainRepliesBeforeTheWatchCall(t *testing.T) {
	c, dir := guardFixture(t, 2, "c-2")
	store := delivery.NewStore(dir)
	for _, rec := range []delivery.Record{
		{Version: 1, Session: 2, Source: "m-b", State: delivery.AdmissionUncertain, At: time.Now().Add(-time.Minute)},
		{Version: 1, Session: 2, Source: "m-a", State: delivery.AdmissionUncertain, At: time.Now().Add(-2 * time.Minute)},
		{Version: 1, Session: 2, Source: "m-fly", State: delivery.AdmissionInflight, At: time.Now().Add(-30 * time.Second)},
		{Version: 1, Session: 2, Source: "m-ok", State: delivery.AdmissionConfirmed, At: time.Now()},
		{Version: 1, Session: 5, Source: "m-other", State: delivery.AdmissionUncertain, At: time.Now()},
	} {
		if err := store.Save(rec); err != nil {
			t.Fatal(err)
		}
	}
	_ = c
	_, out := runWatchGuard(t, dir, `{"session_id":"c-2"}`)
	var answer struct{ Reason string }
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &answer); err != nil {
		t.Fatalf("output %q: %v", out, err)
	}
	first := strings.Index(answer.Reason, "walkie replies 2 accepted m-a")
	second := strings.Index(answer.Reason, "walkie replies 2 accepted m-b")
	// The watcher turns an inflight record into uncertain when it starts, so the agent must settle it too.
	inflight := strings.Index(answer.Reason, "walkie replies 2 accepted m-fly")
	watch := strings.Index(answer.Reason, "walkie watch 2")
	if first < 0 || second < first || inflight < second || watch < inflight {
		t.Fatalf("reason order wrong, want m-a, m-b, m-fly, then the watch call: %q", answer.Reason)
	}
	for _, not := range []string{"m-ok", "m-other"} {
		if strings.Contains(answer.Reason, not) {
			t.Fatalf("reason names %s, which is not an uncertain reply of this session: %q", not, answer.Reason)
		}
	}
}

func TestWatchGuardLetsTheStopThrough(t *testing.T) {
	big := `{"pad":"` + strings.Repeat("x", wire.HookInputLimit) + `","session_id":"c-1"}`
	cases := []struct {
		name    string
		payload string
		setup   func(c *cli)
	}{
		{"empty stdin", ``, nil},
		{"not json", `{oops`, nil},
		{"over the hook input limit", big, nil},
		{"no session id", `{"stop_hook_active":false}`, nil},
		{"empty session id", `{"session_id":""}`, nil},
		{"path separator in id", `{"session_id":"../1"}`, nil},
		{"newline in id", `{"session_id":"c-1\nc-1"}`, nil},
		{"another id", `{"session_id":"c-other"}`, nil},
		{"stop_hook_active", `{"session_id":"c-1","stop_hook_active":true}`, nil},
		{"stop mark", `{"session_id":"c-1"}`, func(c *cli) { statedir.WriteFile(filepath.Join(c.SessionDir(1), "stop"), "") }},
		{"idle mark", `{"session_id":"c-1"}`, func(c *cli) { statedir.WriteFile(filepath.Join(c.SessionDir(1), "idle"), "") }},
		{"daemon off", `{"session_id":"c-1"}`, func(c *cli) { statedir.WriteFile(clienv.OffMark(&c.Env), "") }},
		{"live watcher", `{"session_id":"c-1"}`, func(c *cli) { watching.WriteLease(&c.Env, 1) }},
		{"two sessions share the id", `{"session_id":"c-1"}`, func(c *cli) {
			sd := c.SessionDir(2)
			os.MkdirAll(sd, 0700)
			statedir.WriteFile(filepath.Join(sd, "group"), "120364@g.us\n")
			statedir.WriteFile(filepath.Join(sd, "harness-id"), "c-1\n")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, dir := guardFixture(t, 1, "c-1")
			if tc.setup != nil {
				tc.setup(c)
			}
			code, out := runWatchGuard(t, dir, tc.payload)
			if code != 0 || out != "" {
				t.Fatalf("exit %d, output %q; want exit 0 and no output", code, out)
			}
		})
	}
}

// openEntry is one line of a session's open-orders file, as the daemon writes it.
type openEntry struct {
	line  string
	state delivery.Admission // the delivery record's state; empty writes no record
}

// writeOpenEntries writes session n's open-orders file and a delivery record for each entry
// that has a state. A line that is not JSON gets no record.
func writeOpenEntries(t *testing.T, c *cli, n int, entries []openEntry) {
	t.Helper()
	var lines []string
	store := delivery.NewStore(c.Dir)
	for _, e := range entries {
		lines = append(lines, e.line)
		var o orderbook.OpenOrder
		if e.state == "" || json.Unmarshal([]byte(e.line), &o) != nil || o.ID == "" {
			continue
		}
		if err := store.Save(delivery.Record{Version: 1, Session: n, Source: o.ID, State: e.state, At: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := statedir.WriteFile(filepath.Join(c.SessionDir(n), "open-orders"), strings.Join(lines, "\n")+"\n"); err != nil {
		t.Fatal(err)
	}
}

// guardReason runs the guard and returns its block reason, or "" when it let the stop through.
func guardReason(t *testing.T, dir, payload string) string {
	t.Helper()
	code, out := runWatchGuard(t, dir, payload)
	if code != 0 {
		t.Fatalf("exit %d, output %q", code, out)
	}
	if out == "" {
		return ""
	}
	var answer struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &answer); err != nil {
		t.Fatalf("output %q: %v", out, err)
	}
	if answer.Decision != "block" {
		t.Fatalf("decision %q, want block (output %q)", answer.Decision, out)
	}
	return answer.Reason
}

const (
	longOrder  = `{"id":"m-1","chat":"g","text":"check whether the new hotfix is out yet and compare it with the old one"}`
	reaction   = `{"id":"r-1","chat":"g","text":"👍","kind":"reaction","target":"s-1"}`
	otherOrder = `{"id":"m-2","chat":"g","text":"and the FE side too"}`
	// queuedOrder has its answer waiting in the outbox.
	queuedOrder = `{"id":"m-3","chat":"g","text":"queued one","queued_answer":"Q1"}`
)

func TestWatchGuardAsksForTheClosingAnswer(t *testing.T) {
	cases := []struct {
		name    string
		entries []openEntry
		want    []string
		not     []string
	}{
		{"a seen order", []openEntry{{longOrder, delivery.AdmissionConfirmed}},
			[]string{"session #3", "walkie send 3 --done", "--ask", "m-1", `"check whether the new hotfix is out yet "`, "Stop again"},
			[]string{"settle", "walkie watch", "yet a"}},
		{"only a seen reaction", []openEntry{{reaction, delivery.AdmissionConfirmed}},
			[]string{"walkie settle 3", "r-1", "Stop again"},
			[]string{"walkie watch"}},
		{"a seen order and a seen reaction", []openEntry{{longOrder, delivery.AdmissionConfirmed}, {reaction, delivery.AdmissionConfirmed}},
			[]string{"walkie send 3 --done", "m-1", "r-1"},
			[]string{"settle"}},
		{"a bad line and a seen order", []openEntry{{`{oops`, ""}, {`{"chat":"g","text":"no id"}`, ""}, {otherOrder, delivery.AdmissionConfirmed}},
			[]string{"walkie send 3 --done", "m-2"},
			[]string{"no id"}},
		{"an old line with no kind is an order", []openEntry{{`{"id":"m-9","text":"old"}`, delivery.AdmissionConfirmed}},
			[]string{"walkie send 3 --done", "m-9"},
			[]string{"settle"}},
		// A "?" asks only for a short status, which a plain send answers.
		{"only a seen status question", []openEntry{{`{"id":"q-1","chat":"g","text":"?","kind":"status"}`, delivery.AdmissionConfirmed}},
			[]string{"status question q-1", `walkie send 3 "<status>"`, "Stop again"},
			[]string{"--done", "settle"}},
		{"a status question and a reaction", []openEntry{{`{"id":"q-1","chat":"g","text":"?","kind":"status"}`, delivery.AdmissionConfirmed}, {reaction, delivery.AdmissionConfirmed}},
			[]string{"status question q-1", `walkie send 3 "<status>"`, "walkie settle 3", "r-1"},
			[]string{"--done"}},
		{"a seen order and a status question", []openEntry{{longOrder, delivery.AdmissionConfirmed}, {`{"id":"q-1","chat":"g","text":"?","kind":"status"}`, delivery.AdmissionConfirmed}},
			[]string{"walkie send 3 --done", "m-1", "status question q-1"},
			[]string{"settle"}},
		// An answer already waits in the outbox for m-3. m-4 only has its 💭 moved, so it is still owed.
		{"an order whose answer waits is skipped", []openEntry{{queuedOrder, delivery.AdmissionConfirmed}, {`{"id":"m-4","chat":"g","text":"marked one","mark":"s-2"}`, delivery.AdmissionConfirmed}},
			[]string{"walkie send 3 --done", "m-4"},
			[]string{"m-3"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, dir := guardFixture(t, 3, "c-3")
			if err := watching.WriteLease(&c.Env, 3); err != nil {
				t.Fatal(err)
			}
			writeOpenEntries(t, c, 3, tc.entries)
			reason := guardReason(t, dir, `{"session_id":"c-3"}`)
			if reason == "" {
				t.Fatal("the stop went through, want a block")
			}
			for _, w := range tc.want {
				if !strings.Contains(reason, w) {
					t.Errorf("reason lacks %q: %q", w, reason)
				}
			}
			for _, w := range tc.not {
				if strings.Contains(reason, w) {
					t.Errorf("reason has %q: %q", w, reason)
				}
			}
			if got := strings.Count(reason, "end the turn"); got != 1 {
				t.Errorf("reason says end the turn %d times, want once: %q", got, reason)
			}
		})
	}
}

func TestWatchGuardLetsTheStopThroughWithOpenEntries(t *testing.T) {
	seen := []openEntry{{longOrder, delivery.AdmissionConfirmed}}
	cases := []struct {
		name    string
		payload string
		entries []openEntry
		setup   func(c *cli)
	}{
		{"no file", `{"session_id":"c-3"}`, nil, nil},
		{"empty file", `{"session_id":"c-3"}`, nil, func(c *cli) { statedir.WriteFile(filepath.Join(c.SessionDir(3), "open-orders"), "") }},
		{"only bad lines", `{"session_id":"c-3"}`, []openEntry{{`{oops`, ""}, {`{"text":"no id"}`, ""}}, nil},
		{"unreadable file", `{"session_id":"c-3"}`, nil, func(c *cli) { os.MkdirAll(filepath.Join(c.SessionDir(3), "open-orders"), 0700) }},
		{"an unseen order", `{"session_id":"c-3"}`, []openEntry{{longOrder, delivery.AdmissionUncertain}}, nil},
		{"an order with no record", `{"session_id":"c-3"}`, []openEntry{{longOrder, ""}}, nil},
		{"a seen and an unseen order", `{"session_id":"c-3"}`, []openEntry{{longOrder, delivery.AdmissionConfirmed}, {otherOrder, delivery.AdmissionInflight}}, nil},
		{"stop_hook_active", `{"session_id":"c-3","stop_hook_active":true}`, seen, nil},
		{"stop mark", `{"session_id":"c-3"}`, seen, func(c *cli) { statedir.WriteFile(filepath.Join(c.SessionDir(3), "stop"), "") }},
		{"idle mark", `{"session_id":"c-3"}`, seen, func(c *cli) { statedir.WriteFile(filepath.Join(c.SessionDir(3), "idle"), "") }},
		{"daemon off", `{"session_id":"c-3"}`, seen, func(c *cli) { statedir.WriteFile(clienv.OffMark(&c.Env), "") }},
		{"bad hook input", `{oops`, seen, nil},
		{"only an order whose answer waits", `{"session_id":"c-3"}`, []openEntry{{queuedOrder, delivery.AdmissionConfirmed}}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, dir := guardFixture(t, 3, "c-3")
			if err := watching.WriteLease(&c.Env, 3); err != nil {
				t.Fatal(err)
			}
			if tc.entries != nil {
				writeOpenEntries(t, c, 3, tc.entries)
			}
			if tc.setup != nil {
				tc.setup(c)
			}
			if reason := guardReason(t, dir, tc.payload); reason != "" {
				t.Fatalf("blocked with %q; want the stop through", reason)
			}
		})
	}
}

func TestWatchGuardPutsTheWatcherFirstThenTheClosingAnswer(t *testing.T) {
	c, dir := guardFixture(t, 3, "c-3")
	writeOpenEntries(t, c, 3, []openEntry{{longOrder, delivery.AdmissionConfirmed}})
	reason := guardReason(t, dir, `{"session_id":"c-3"}`)
	watch := strings.Index(reason, "walkie watch 3")
	done := strings.Index(reason, "walkie send 3 --done")
	end := strings.Index(reason, "end the turn")
	if watch < 0 || done < watch || end < done {
		t.Fatalf("want the watch call, then --done, then end the turn: %q", reason)
	}
	if got := strings.Count(reason, "end the turn"); got != 1 {
		t.Fatalf("reason says end the turn %d times, want once: %q", got, reason)
	}
}

func TestWatchGuardSkipsTheClosingAnswerForAnUncertainReply(t *testing.T) {
	c, dir := guardFixture(t, 3, "c-3")
	writeOpenEntries(t, c, 3, []openEntry{{longOrder, delivery.AdmissionUncertain}})
	reason := guardReason(t, dir, `{"session_id":"c-3"}`)
	if !strings.Contains(reason, "walkie replies 3 accepted m-1") || !strings.Contains(reason, "walkie watch 3") {
		t.Fatalf("want the watcher block with the reply to settle: %q", reason)
	}
	if strings.Contains(reason, "--done") {
		t.Fatalf("reason asks to close an order the agent has not read: %q", reason)
	}
	if got := strings.Count(reason, "end the turn"); got != 1 {
		t.Fatalf("reason says end the turn %d times, want once: %q", got, reason)
	}
}

func TestWatchGuardRemindsOnPreToolUseWhenABatchWasPrintedAndNoWatcherRuns(t *testing.T) {
	c, dir := guardFixture(t, 1, "c-1")
	if err := statedir.WriteFile(filepath.Join(c.SessionDir(1), watching.LastBatchFile), "[]\n"); err != nil {
		t.Fatal(err)
	}
	code, out := runWatchGuard(t, dir, `{"session_id":"c-1","hook_event_name":"PreToolUse","tool_name":"Bash"}`)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	var got map[string]map[string]string
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not JSON: %q", out)
	}
	hook := got["hookSpecificOutput"]
	if hook["hookEventName"] != "PreToolUse" || !strings.Contains(hook["additionalContext"], "WhatsApp session #1 has no watcher. Run walkie up again") {
		t.Fatalf("output = %q, want the PreToolUse reminder for session #1", out)
	}
	if _, blocked := got["decision"]; blocked {
		t.Fatalf("PreToolUse must never block: %q", out)
	}
}

func TestWatchGuardNamesTheBoundSessionInThePreToolUseReminder(t *testing.T) {
	c, dir := guardFixture(t, 4, "c-4")
	statedir.WriteFile(filepath.Join(c.SessionDir(4), watching.LastBatchFile), "[]\n")
	_, out := runWatchGuard(t, dir, `{"session_id":"c-4","hook_event_name":"PreToolUse"}`)
	if !strings.Contains(out, `"hookEventName":"PreToolUse"`) || !strings.Contains(out, "session #4 has no watcher. Run walkie up again") {
		t.Fatalf("output = %q, want session #4 named", out)
	}
}

func TestWatchGuardStaysSilentOnPreToolUse(t *testing.T) {
	const pre = `{"session_id":"c-1","hook_event_name":"PreToolUse"}`
	withBatch := func(c *cli) { statedir.WriteFile(filepath.Join(c.SessionDir(1), watching.LastBatchFile), "[]\n") }
	cases := []struct {
		name    string
		payload string
		setup   func(c *cli)
	}{
		{"no last-batch file", pre, nil},
		{"live watcher", pre, func(c *cli) { withBatch(c); watching.WriteLease(&c.Env, 1) }},
		{"stop mark", pre, func(c *cli) { withBatch(c); statedir.WriteFile(filepath.Join(c.SessionDir(1), "stop"), "") }},
		{"idle mark", pre, func(c *cli) { withBatch(c); statedir.WriteFile(filepath.Join(c.SessionDir(1), "idle"), "") }},
		{"daemon off", pre, func(c *cli) { withBatch(c); statedir.WriteFile(clienv.OffMark(&c.Env), "") }},
		{"no bound session", `{"session_id":"c-other","hook_event_name":"PreToolUse"}`, withBatch},
		{"no session id", `{"hook_event_name":"PreToolUse"}`, withBatch},
		{"bad JSON", `{"hook_event_name":"PreToolUse"`, withBatch},
		{"empty stdin", ``, withBatch},
		{"unknown event", `{"session_id":"c-1","hook_event_name":"PostToolUse"}`, withBatch},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, dir := guardFixture(t, 1, "c-1")
			if tc.setup != nil {
				tc.setup(c)
			}
			code, out := runWatchGuard(t, dir, tc.payload)
			if code != 0 || out != "" {
				t.Fatalf("exit %d, output %q; want exit 0 and no output", code, out)
			}
		})
	}
}

func TestWatchGuardStopStillBlocksWithALastBatchFile(t *testing.T) {
	c, dir := guardFixture(t, 1, "c-1")
	statedir.WriteFile(filepath.Join(c.SessionDir(1), watching.LastBatchFile), "[]\n")
	for _, payload := range []string{
		`{"session_id":"c-1","stop_hook_active":false}`,
		`{"session_id":"c-1","hook_event_name":"Stop","stop_hook_active":false}`,
	} {
		_, out := runWatchGuard(t, dir, payload)
		if !strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "has no watcher running") {
			t.Fatalf("Stop input %s: output = %q, want the block", payload, out)
		}
	}
}

func TestWatchGuardIsAKnownCommand(t *testing.T) {
	dir := t.TempDir()
	code, out, _ := runTestCLI(t, dir, "watch-guard")
	if code != 0 || out != "" {
		t.Fatalf("watch-guard with empty input: exit %d, output %q; want exit 0 and no output", code, out)
	}
}

// runResumeHint feeds one SessionStart payload to the hint and returns the exit code and output.
func runResumeHint(t *testing.T, dir, payload string) (int, string) {
	t.Helper()
	var out strings.Builder
	c := &cli{Env: clienv.Env{Dir: dir, In: strings.NewReader(payload), Out: &out, Err: &out}}
	code := watching.ResumeHint(&c.Env, c.In)
	return code, out.String()
}

func TestResumeHintTellsTheAgentToStartTheWatcherOnResume(t *testing.T) {
	_, dir := guardFixture(t, 3, "claude-abc")
	code, out := runResumeHint(t, dir, `{"session_id":"claude-abc","source":"resume"}`)
	if code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	var got struct {
		Hook struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output %q is not JSON: %v", out, err)
	}
	if got.Hook.Event != "SessionStart" {
		t.Fatalf("hookEventName %q, want SessionStart", got.Hook.Event)
	}
	for _, want := range []string{"walkie watch 3", "run_in_background"} {
		if !strings.Contains(got.Hook.Context, want) {
			t.Fatalf("context %q does not contain %q", got.Hook.Context, want)
		}
	}
}

func TestResumeHintStaysSilent(t *testing.T) {
	cases := map[string]string{
		"startup source":    `{"session_id":"claude-abc","source":"startup"}`,
		"clear source":      `{"session_id":"claude-abc","source":"clear"}`,
		"compact source":    `{"session_id":"claude-abc","source":"compact"}`,
		"no source":         `{"session_id":"claude-abc"}`,
		"unknown session":   `{"session_id":"someone-else","source":"resume"}`,
		"missing id":        `{"source":"resume"}`,
		"empty id":          `{"session_id":"","source":"resume"}`,
		"not json":          `not json at all`,
		"empty input":       ``,
		"wrong field types": `{"session_id":7,"source":"resume"}`,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			_, dir := guardFixture(t, 3, "claude-abc")
			code, out := runResumeHint(t, dir, payload)
			if code != 0 || out != "" {
				t.Fatalf("exit %d, output %q; want exit 0 and no output", code, out)
			}
		})
	}
}

func TestResumeHintLeavesPauseAndIdleMarksAlone(t *testing.T) {
	for _, mark := range []string{"stop", "idle"} {
		t.Run(mark, func(t *testing.T) {
			c, dir := guardFixture(t, 3, "claude-abc")
			path := filepath.Join(c.SessionDir(3), mark)
			if err := statedir.WriteFile(path, "x\n"); err != nil {
				t.Fatal(err)
			}
			code, out := runResumeHint(t, dir, `{"session_id":"claude-abc","source":"resume"}`)
			if code != 0 || out != "" {
				t.Fatalf("exit %d, output %q; want exit 0 and no output", code, out)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("the %s mark is gone: %v", mark, err)
			}
		})
	}
}

func TestResumeHintIsAKnownCommand(t *testing.T) {
	dir := t.TempDir()
	code, out, _ := runTestCLI(t, dir, "resume-hint")
	if code != 0 || out != "" {
		t.Fatalf("resume-hint with empty input: exit %d, output %q; want exit 0 and no output", code, out)
	}
}

func TestWatchTargetPrintsTheSessionThatShouldBeWatched(t *testing.T) {
	_, dir := guardFixture(t, 4, "omp-xyz")
	code, out, _ := runTestCLI(t, dir, "watch-target", "--harness-id", "omp-xyz")
	if code != 0 || out != "4\n" {
		t.Fatalf("exit %d, output %q; want exit 0 and %q", code, out, "4\n")
	}
}

func TestWatchTargetPrintsNothingWhenNoSessionPasses(t *testing.T) {
	cases := map[string]func(t *testing.T, c *cli){
		"id bound to no session": nil,
		"session is paused": func(t *testing.T, c *cli) {
			if err := statedir.WriteFile(filepath.Join(c.SessionDir(4), "stop"), "x\n"); err != nil {
				t.Fatal(err)
			}
		},
		"session is idle": func(t *testing.T, c *cli) {
			if err := statedir.WriteFile(filepath.Join(c.SessionDir(4), "idle"), "x\n"); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			c, dir := guardFixture(t, 4, "omp-xyz")
			id := "omp-xyz"
			if setup == nil {
				id = "other-id"
			} else {
				setup(t, c)
			}
			code, out, _ := runTestCLI(t, dir, "watch-target", "--harness-id", id)
			if code != 0 || out != "" {
				t.Fatalf("exit %d, output %q; want exit 0 and no output", code, out)
			}
		})
	}
}

func TestWatchTargetFailsOpenOnBadArguments(t *testing.T) {
	cases := map[string][]string{
		"no flag":         {"watch-target"},
		"flag without id": {"watch-target", "--harness-id"},
		"empty id":        {"watch-target", "--harness-id", ""},
		"unknown flag":    {"watch-target", "--bogus", "omp-xyz"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			_, dir := guardFixture(t, 4, "omp-xyz")
			code, out, _ := runTestCLI(t, dir, args...)
			if code != 0 || out != "" {
				t.Fatalf("exit %d, output %q; want exit 0 and no output", code, out)
			}
		})
	}
}

func TestResumeHintListsUncertainRepliesBeforeTheWatchCall(t *testing.T) {
	_, dir := guardFixture(t, 2, "c-2")
	store := delivery.NewStore(dir)
	for _, rec := range []delivery.Record{
		{Version: 1, Session: 2, Source: "m-a", State: delivery.AdmissionUncertain, At: time.Now().Add(-time.Minute)},
		{Version: 1, Session: 2, Source: "m-ok", State: delivery.AdmissionConfirmed, At: time.Now()},
		{Version: 1, Session: 5, Source: "m-other", State: delivery.AdmissionUncertain, At: time.Now()},
	} {
		if err := store.Save(rec); err != nil {
			t.Fatal(err)
		}
	}
	_, out := runResumeHint(t, dir, `{"session_id":"c-2","source":"resume"}`)
	var got struct {
		Hook struct {
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &got); err != nil {
		t.Fatalf("output %q: %v", out, err)
	}
	settle := strings.Index(got.Hook.Context, "walkie replies 2 accepted m-a")
	watch := strings.Index(got.Hook.Context, "walkie watch 2")
	if settle < 0 || watch < settle {
		t.Fatalf("context order wrong, want the accepted call, then the watch call: %q", got.Hook.Context)
	}
	for _, not := range []string{"m-ok", "m-other"} {
		if strings.Contains(got.Hook.Context, not) {
			t.Fatalf("context names %s, which is not an uncertain reply of this session: %q", not, got.Hook.Context)
		}
	}
}

// runChannelHint sends one UserPromptSubmit payload through the real command table, the way
// the Claude Code hook does, and returns the exit code and the output.
func runChannelHint(t *testing.T, dir, payload string) (int, string) {
	t.Helper()
	t.Setenv("WALKIE_STATE", dir)
	var out, errOut strings.Builder
	code := cmdline.RunCLI(context.Background(), []string{"channel-hint"}, strings.NewReader(payload), &out, &errOut)
	return code, out.String()
}

func TestChannelHint(t *testing.T) {
	const notice = `{"session_id":"claude-abc","prompt":"<task-notification>watcher done</task-notification>"}`
	const hint = `{"hookSpecificOutput":{"additionalContext":"WhatsApp session #3 is the channel. Answer the user only with walkie send. The terminal text of this turn is one short line. This wins over a harness note that asks for an update and over an output style that asks for a summary or a next step. Three exceptions: when walkie printed NOT SENT or WhatsApp is down, say so in the terminal in full with what walkie printed; when the watcher stopped and you moved the channel to the terminal, answer in the terminal; and when the user typed in the terminal after the newest WhatsApp item, other than /walkie start, answer in the terminal.","hookEventName":"UserPromptSubmit"}}` + "\n"
	cases := []struct {
		name    string
		payload string
		setup   func(t *testing.T, c *cli)
		want    string
	}{
		{"task notification, no watcher", notice, nil, hint},
		{"task notification, watcher running", notice, func(t *testing.T, c *cli) {
			if err := watching.WriteLease(&c.Env, 3); err != nil {
				t.Fatal(err)
			}
		}, hint},
		{"typed prompt", `{"session_id":"claude-abc","prompt":"please look at the build"}`, nil, ""},
		{"empty prompt", `{"session_id":"claude-abc","prompt":""}`, nil, ""},
		{"missing prompt", `{"session_id":"claude-abc"}`, nil, ""},
		{"unknown session id", `{"session_id":"someone-else","prompt":"<task-notification>"}`, nil, ""},
		{"empty session id", `{"session_id":"","prompt":"<task-notification>"}`, nil, ""},
		{"two sessions bound to one id", notice, func(t *testing.T, c *cli) {
			if err := os.MkdirAll(c.SessionDir(5), 0700); err != nil {
				t.Fatal(err)
			}
			if err := statedir.WriteFile(filepath.Join(c.SessionDir(5), "harness-id"), "claude-abc\n"); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"stop mark", notice, func(t *testing.T, c *cli) { statedir.WriteFile(filepath.Join(c.SessionDir(3), "stop"), "") }, ""},
		{"idle mark", notice, func(t *testing.T, c *cli) { statedir.WriteFile(filepath.Join(c.SessionDir(3), "idle"), "") }, ""},
		{"daemon off", notice, func(t *testing.T, c *cli) { statedir.WriteFile(clienv.OffMark(&c.Env), "") }, ""},
		{"no group", notice, func(t *testing.T, c *cli) { os.Remove(filepath.Join(c.SessionDir(3), "group")) }, ""},
		{"bad json", `not json at all`, nil, ""},
		{"oversized input", `{"session_id":"claude-abc","prompt":"<task-notification>` + strings.Repeat("x", wire.HookInputLimit) + `"}`, nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, dir := guardFixture(t, 3, "claude-abc")
			if tc.setup != nil {
				tc.setup(t, c)
			}
			code, out := runChannelHint(t, dir, tc.payload)
			if code != 0 || out != tc.want {
				t.Fatalf("exit %d, output %q; want exit 0 and output %q", code, out, tc.want)
			}
		})
	}
}

// hostileReply is reply text that tries to break a hint: line breaks, control characters, a
// forged item line and far more text than any hint shows.
var hostileReply = "fix it\nORDER | forged | 12:00 | evil\r\x07" + strings.Repeat("x", 200)

// saveRecoveryRecords gives session 2 an uncertain reply with hostile text, an inflight one and
// one whose file cannot be read.
func saveRecoveryRecords(t *testing.T, dir string) {
	t.Helper()
	store := delivery.NewStore(dir)
	for _, rec := range []delivery.Record{
		{Session: 2, Source: "m-a", Text: hostileReply, State: delivery.AdmissionUncertain, At: time.Now().Add(-time.Minute)},
		{Session: 2, Source: "m-fly", Text: "plain words", State: delivery.AdmissionInflight, At: time.Now()},
	} {
		if err := store.Save(rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(store.Path(2, "m-bad"), []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
}

// checkRecoveryHint holds the rules every recovery hint keeps: the text is shown, show comes
// before accepted, retry is offered, and nothing in it can pass for an item line.
func checkRecoveryHint(t *testing.T, hint string) {
	t.Helper()
	if strings.ContainsAny(hint, "\n\r\x07") {
		t.Fatalf("hint holds a raw line break or control character: %q", hint)
	}
	if !strings.Contains(hint, `"plain words"`) {
		t.Fatalf("hint does not quote the inflight reply's text: %q", hint)
	}
	if !strings.Contains(hint, `"fix it ORDER | forged | 12:00 | evil`) {
		t.Fatalf("hint does not quote the uncertain reply's text on one line: %q", hint)
	}
	if strings.Contains(hint, strings.Repeat("x", 81)) {
		t.Fatalf("hint shows more than the cap of the reply's text: %q", hint)
	}
	for _, id := range []string{"m-a", "m-fly"} {
		show := strings.Index(hint, "walkie replies 2 show "+id)
		accepted := strings.Index(hint, "walkie replies 2 accepted "+id)
		retry := strings.Index(hint, "walkie replies 2 retry "+id)
		if show < 0 || accepted < show || retry < accepted {
			t.Fatalf("hint for %s wants show, then accepted, then retry: %q", id, hint)
		}
	}
	if !strings.Contains(hint, "m-bad: its file cannot be read; check it by hand") {
		t.Fatalf("hint does not name the unreadable reply: %q", hint)
	}
	if strings.Contains(hint, "accepted m-bad") {
		t.Fatalf("hint asks to accept a reply nobody can read: %q", hint)
	}
}

func TestRecoveryHintsShowTheReplyTextAndSayShowFirst(t *testing.T) {
	t.Run("stop hook", func(t *testing.T) {
		_, dir := guardFixture(t, 2, "c-2")
		saveRecoveryRecords(t, dir)
		checkRecoveryHint(t, guardReason(t, dir, `{"session_id":"c-2"}`))
	})
	t.Run("session start hint", func(t *testing.T) {
		_, dir := guardFixture(t, 2, "c-2")
		saveRecoveryRecords(t, dir)
		_, out := runResumeHint(t, dir, `{"session_id":"c-2","source":"resume"}`)
		var got struct {
			Hook struct {
				Context string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &got); err != nil {
			t.Fatalf("output %q: %v", out, err)
		}
		checkRecoveryHint(t, got.Hook.Context)
	})
}

// A Claude Code session resumed with claude --resume runs in a new process. Its Stop hook is
// the one call every turn makes, so it must move the harness record to that process, or every
// peer request from the session is refused as coming from no harness.
func TestWatchGuardMovesTheHarnessRecordToTheResumedProcess(t *testing.T) {
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	stale := `{"pid":9600099,"start":1}`
	cases := []struct {
		name    string
		payload string
		setup   func(c *cli)
		moves   bool
	}{
		{"own id with a stale record", `{"session_id":"c-1","hook_event_name":"Stop"}`, func(c *cli) {}, true},
		{"a different id", `{"session_id":"c-2","hook_event_name":"Stop"}`, func(c *cli) {}, false},
		{"session off WhatsApp", `{"session_id":"c-1","hook_event_name":"Stop"}`, func(c *cli) {
			os.Remove(filepath.Join(c.SessionDir(1), "group"))
		}, true},
		{"stop hook already active", `{"session_id":"c-1","hook_event_name":"Stop","stop_hook_active":true}`, func(c *cli) {}, true},
		{"empty input", ``, func(c *cli) {}, false},
		{"bad input", `{"session_id":`, func(c *cli) {}, false},
		// PreToolUse runs before every tool call; only the end of a turn moves the record.
		{"PreToolUse hook", `{"session_id":"c-1","hook_event_name":"PreToolUse"}`, func(c *cli) {}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			claudeUnderShell(t, at)
			// No pane variables, so recording the pane never calls a real terminal app.
			paneEnv(t, nil)
			c, dir := guardFixture(t, 1, "c-1")
			d := c.SessionDir(1)
			statedir.WriteFile(filepath.Join(d, "harness"), "Claude Code\n")
			statedir.WriteFile(filepath.Join(d, "harness-pid"), stale+"\n")
			tc.setup(c)
			runWatchGuard(t, dir, tc.payload)
			rec, ok := ownership.SessionHarnessPID(d)
			if tc.moves {
				if !ok || rec.Pid != 9600002 {
					t.Fatalf("harness-pid = %+v (ok %v), want the live claude 9600002", rec, ok)
				}
				return
			}
			if got := strings.TrimSpace(statedir.SessionFile(d, "harness-pid")); got != stale {
				t.Fatalf("harness-pid = %q, want it untouched", got)
			}
		})
	}
}
