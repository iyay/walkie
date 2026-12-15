package app

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
)

// noticeStep is one check pass: the transcript lines Claude Code wrote before it, and the notice
// the pass sends, if any.
type noticeStep struct {
	lines  []string
	notice string // empty means no notice
	push   bool
}

func TestContextNotice(t *testing.T) {
	cases := []struct {
		name    string
		harness string
		paused  bool
		watched string // "no" leaves the session without a watcher
		steps   []noticeStep
	}{
		{name: "under 80%", steps: []noticeStep{{lines: []string{usageLine(150000, 0, 0)}}}},
		{name: "80%", steps: []noticeStep{
			{lines: []string{usageLine(160000, 0, 0)}, notice: "Context 80% (160k / 200k). Send /compact to clear it."}}},
		{name: "90% after 80%", steps: []noticeStep{
			{lines: []string{usageLine(162000, 0, 0)}, notice: "Context 81% (162k / 200k)"},
			{lines: []string{usageLine(181000, 0, 0)}, notice: "Context 90% (181k / 200k). Send /compact to clear it.", push: true}}},
		{name: "straight to 90%", steps: []noticeStep{
			{lines: []string{usageLine(185000, 0, 0)}, notice: "Context 92% (185k / 200k)", push: true}}},
		{name: "a repeat pass tells nothing new", steps: []noticeStep{
			{lines: []string{usageLine(160000, 0, 0)}, notice: "Context 80%"},
			{},
			{lines: []string{usageLine(170000, 0, 0)}}}},
		{name: "a new compact tells again", steps: []noticeStep{
			{lines: []string{usageLine(160000, 0, 0)}, notice: "Context 80%"},
			{lines: []string{boundaryPostLine("2026-12-04T10:00:00Z", 160000, 30000), usageLine(165000, 0, 0)}, notice: "Context 82%"}}},
		{name: "a drop under 50% tells again", steps: []noticeStep{
			{lines: []string{usageLine(160000, 0, 0)}, notice: "Context 80%"},
			{lines: []string{usageLine(90000, 0, 0)}},
			{lines: []string{usageLine(161000, 0, 0)}, notice: "Context 80%"}}},
		{name: "just compacted has no size", steps: []noticeStep{
			{lines: []string{usageLine(190000, 0, 0), boundaryLine("2026-12-04T10:00:00Z", 190000)}}}},
		{name: "a paused session", paused: true, steps: []noticeStep{{lines: []string{usageLine(190000, 0, 0)}}}},
		{name: "another harness", harness: "Codex", steps: []noticeStep{{lines: []string{usageLine(190000, 0, 0)}}}},
		{name: "no watcher", watched: "no", steps: []noticeStep{{lines: []string{usageLine(190000, 0, 0)}}}},
		{name: "no transcript is skipped", steps: []noticeStep{{}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir, _ := sendTestSession(t)
			pushes := pushTo(t, dir)
			home := t.TempDir()
			t.Setenv("HOME", home)
			d := statedir.SessionDir(dir, 1)
			harness := "Claude Code"
			if tc.harness != "" {
				harness = tc.harness
			}
			statedir.WriteFile(filepath.Join(d, "harness"), harness+"\n")
			statedir.WriteFile(filepath.Join(d, "harness-id"), "abc-123\n")
			if tc.paused {
				statedir.WriteFile(filepath.Join(d, "stop"), "")
			}
			if tc.watched != "no" {
				liveLease(t, &cli{Env: clienv.Env{Dir: dir}}, 1)
			}
			project := filepath.Join(home, ".claude", "projects", "-Users-x-proj")
			if err := os.MkdirAll(project, 0o700); err != nil {
				t.Fatal(err)
			}
			transcript := filepath.Join(project, "abc-123.jsonl")
			for i, step := range tc.steps {
				if step.lines != nil {
					writeLines(t, transcript, step.lines...)
				}
				sentBefore, pushedBefore := len(wa.sentLines()), len(pushes.got())
				s.checkContextNotices()
				sent := wa.sentLines()[sentBefore:]
				pushed := len(pushes.got()) - pushedBefore
				if step.notice == "" && len(sent) != 0 {
					t.Fatalf("pass %d sent %q, want nothing", i, sent)
				}
				if step.notice != "" && (len(sent) != 1 || !strings.Contains(sent[0], step.notice)) {
					t.Fatalf("pass %d sent %q, want one %q", i, sent, step.notice)
				}
				if want := map[bool]int{true: 1}[step.push]; pushed != want {
					t.Fatalf("pass %d pushed %d, want %d", i, pushed, want)
				}
				// The title holds the level and the project folder, nothing else.
				if want := "Context 90% • " + strings.TrimSpace(readSessionFile(t, dir, 1, "project")); step.push && pushes.got()[0].title != want {
					t.Fatalf("push title %q", pushes.got()[0].title)
				}
			}
		})
	}
}

// testModelID is a model id outside every 1M family, so a row gets the 200k window unless it
// says otherwise.
const testModelID = "claude-test-1"

// usageLine is one Claude Code assistant line with the three input counts walkie adds up.
func usageLine(input, read, create int) string {
	return modelUsageLine(testModelID, input, read, create)
}

// modelUsageLine is a usage line from a given model id; an empty id leaves the field out.
func modelUsageLine(id string, input, read, create int) string {
	model := ""
	if id != "" {
		model = `"model":"` + id + `",`
	}
	return `{"type":"assistant","timestamp":"2026-12-01T10:00:00Z","message":{` + model + `"usage":{"input_tokens":` +
		strconv.Itoa(input) + `,"cache_read_input_tokens":` + strconv.Itoa(read) + `,"cache_creation_input_tokens":` + strconv.Itoa(create) + `,"output_tokens":7}}}`
}

// boundaryLine is the line Claude Code writes when it compacts a conversation. Older versions
// leave out postTokens, so 0 leaves it out here too.
func boundaryLine(at string, pre int) string { return boundaryPostLine(at, pre, 0) }

func boundaryPostLine(at string, pre, post int) string {
	meta := `"preTokens":` + strconv.Itoa(pre)
	if post > 0 {
		meta += `,"postTokens":` + strconv.Itoa(post)
	}
	return `{"type":"system","subtype":"compact_boundary","timestamp":"` + at + `","compactMetadata":{"trigger":"manual",` + meta + `}}`
}

func writeLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		if _, err := f.WriteString(l + "\n"); err != nil {
			t.Fatal(err)
		}
	}
}
