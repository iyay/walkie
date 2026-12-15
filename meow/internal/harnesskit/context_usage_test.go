package harnesskit

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/statedir"
)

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

// contextSession makes a fake home and state folder with one session and its transcript. It
// returns the state folder and the transcript path.
func contextSession(t *testing.T, harness string, files map[string]string, lines ...string) (string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	state := t.TempDir()
	d := statedir.SessionDir(state, 1)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	all := map[string]string{"harness": harness + "\n", "harness-id": "abc-123\n"}
	for k, v := range files {
		all[k] = v
	}
	for name, v := range all {
		if err := os.WriteFile(filepath.Join(d, name), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	project := filepath.Join(home, ".claude", "projects", "-Users-x-proj")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(project, "abc-123.jsonl")
	writeLines(t, transcript, lines...)
	return state, transcript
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

func TestContextUsage(t *testing.T) {
	model := map[string]string{"model": "Opus 5.5 · low\n"}
	compact := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		harness  string
		files    map[string]string
		settings string
		lines    []string
		want     ContextUsage
		wantErr  string
	}{
		{name: "last usage line counts", harness: "Claude Code", files: model,
			lines: []string{usageLine(1, 50000, 1000), usageLine(2, 100000, 1821)},
			want:  ContextUsage{Used: 101823, Highest: 101823, Window: 200000, Model: "Opus 5.5 · low", ModelID: testModelID}},
		{name: "a broken line is skipped", harness: "Claude Code", files: model,
			lines: []string{usageLine(1, 1000, 0), `{"type":"assistant","message":`, "not json"},
			want:  ContextUsage{Used: 1001, Highest: 1001, Window: 200000, Model: "Opus 5.5 · low", ModelID: testModelID}},
		{name: "a synthetic notice line is skipped", harness: "Claude Code", files: model,
			lines: []string{usageLine(0, 150000, 0), modelUsageLine("<synthetic>", 0, 9000, 0)},
			want:  ContextUsage{Used: 150000, Highest: 150000, Window: 200000, Model: "Opus 5.5 · low", ModelID: testModelID}},
		{name: "a zero line is skipped", harness: "Claude Code", files: model,
			lines: []string{usageLine(0, 150000, 0), usageLine(0, 0, 0)},
			want:  ContextUsage{Used: 150000, Highest: 150000, Window: 200000, Model: "Opus 5.5 · low", ModelID: testModelID}},
		{name: "a 1m model has a 1M window", harness: "Claude Code", files: map[string]string{"model": "Opus 5.5 [1m]\n"},
			lines: []string{usageLine(1, 1000, 0)},
			want:  ContextUsage{Used: 1001, Highest: 1001, Window: 1000000, Model: "Opus 5.5 [1m]", ModelID: testModelID}},
		{name: "a model id of a 1M family has a 1M window", harness: "Claude Code", files: model,
			lines: []string{modelUsageLine("claude-opus-5-5", 0, 191299, 0)},
			want:  ContextUsage{Used: 191299, Highest: 191299, Window: 1000000, Model: "Opus 5.5 · low", ModelID: "claude-opus-5-5"}},
		{name: "passing 200k means a 1M window", harness: "Claude Code", files: model,
			lines: []string{usageLine(0, 250000, 0), boundaryLine("2026-12-01T11:00:00Z", 250000), usageLine(0, 40000, 0)},
			want: ContextUsage{Used: 40000, Highest: 250000, Window: 1000000, Model: "Opus 5.5 · low", ModelID: testModelID,
				CompactAt: compact, PreTokens: 250000}},
		{name: "usage before the newest compact is not used", harness: "Claude Code", files: model,
			lines: []string{usageLine(0, 150000, 0), boundaryLine("2026-12-01T11:00:00Z", 150000)},
			want: ContextUsage{Highest: 150000, Window: 200000, Model: "Opus 5.5 · low", ModelID: testModelID, JustCompacted: true,
				CompactAt: compact, PreTokens: 150000}},
		{name: "postTokens is the size right after a compact", harness: "Claude Code", files: model,
			lines: []string{usageLine(0, 150000, 0), boundaryPostLine("2026-12-01T11:00:00Z", 150000, 72908)},
			want: ContextUsage{Used: 72908, Highest: 150000, Window: 200000, Model: "Opus 5.5 · low", ModelID: testModelID,
				CompactAt: compact, PreTokens: 150000}},
		{name: "launch-model when the hook gave no model", harness: "Claude Code", files: map[string]string{"launch-model": "sonnet[1m]\n"},
			lines: []string{usageLine(1, 1000, 0)},
			want:  ContextUsage{Used: 1001, Highest: 1001, Window: 1000000, Model: "sonnet[1m]", ModelID: testModelID}},
		{name: "an unknown model file counts as empty", harness: "Claude Code", files: map[string]string{"model": "unknown\n", "launch-model": "sonnet\n"},
			lines: []string{usageLine(1, 1000, 0)},
			want:  ContextUsage{Used: 1001, Highest: 1001, Window: 200000, Model: "sonnet", ModelID: testModelID}},
		{name: "settings model comes after the session files", harness: "Claude Code", settings: `{"model":"opus"}`,
			lines: []string{usageLine(1, 1000, 0)},
			want:  ContextUsage{Used: 1001, Highest: 1001, Window: 200000, Model: "opus", ModelID: testModelID}},
		{name: "the model id is the last name to show", harness: "Claude Code",
			lines: []string{modelUsageLine("claude-opus-5-5", 1, 1000, 0)},
			want:  ContextUsage{Used: 1001, Highest: 1001, Window: 1000000, Model: "claude-opus-5-5", ModelID: "claude-opus-5-5"}},
		{name: "no model at all shows tokens only", harness: "Claude Code",
			lines: []string{modelUsageLine("", 1, 1000, 0)},
			want:  ContextUsage{Used: 1001, Highest: 1001}},
		{name: "other harnesses are not read yet", harness: "Codex", files: model,
			wantErr: "not yet for Codex"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			state, _ := contextSession(t, c.harness, c.files, c.lines...)
			if c.settings != "" {
				if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".claude", "settings.json"), []byte(c.settings), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := ReadContextUsage(state, 1)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v, want %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got.Offset, got.ID = 0, ""
			if got != c.want {
				t.Fatalf("got  %+v\nwant %+v", got, c.want)
			}
		})
	}
}

// The reader goes on from where it stopped, keeps its totals when nothing new came, and keeps
// what it learned across a restart, since the state lives in a file.
func TestContextUsageReadsOnFromItsOffset(t *testing.T) {
	state, transcript := contextSession(t, "Claude Code", map[string]string{"model": "Opus 5.5 · low\n"},
		usageLine(0, 250000, 0), boundaryLine("2026-12-01T11:00:00Z", 250000), usageLine(0, 30000, 0))
	first, err := ReadContextUsage(state, 1)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(transcript)
	if first.Offset != info.Size() {
		t.Fatalf("offset = %d, want the file size %d", first.Offset, info.Size())
	}
	// Nothing new: the saved totals answer.
	again, err := ReadContextUsage(state, 1)
	if err != nil || again.Used != 30000 || again.Window != 1000000 {
		t.Fatalf("no new lines gave %+v, %v", again, err)
	}
	// Change the first line in place, same length. A reader that went back to the start would
	// now see 950000 as the highest size.
	data, _ := os.ReadFile(transcript)
	changed := strings.Replace(string(data), usageLine(0, 250000, 0), usageLine(0, 950000, 0), 1)
	if err := os.WriteFile(transcript, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	// A half-written line is left for the next read.
	f, _ := os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0o600)
	half := usageLine(0, 60000, 0)
	f.WriteString(half[:20])
	f.Close()
	mid, _ := ReadContextUsage(state, 1)
	if mid.Used != 30000 || mid.Offset != info.Size() {
		t.Fatalf("half a line gave %+v", mid)
	}
	f, _ = os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(half[20:] + "\n")
	f.Close()
	last, _ := ReadContextUsage(state, 1)
	if last.Used != 60000 || last.Highest != 250000 || last.Window != 1000000 {
		t.Fatalf("after the whole line: %+v", last)
	}
}

// A new conversation in the same session (after /new) has a new transcript, so the reader starts
// over instead of reading the new file from the old offset. The new file is longer than the old
// offset, so only the id tells the two apart.
func TestContextUsageStartsOverOnANewConversation(t *testing.T) {
	state, _ := contextSession(t, "Claude Code", map[string]string{"model": "Opus 5.5 · low\n"}, usageLine(0, 250000, 0))
	if _, err := ReadContextUsage(state, 1); err != nil {
		t.Fatal(err)
	}
	d := statedir.SessionDir(state, 1)
	os.WriteFile(filepath.Join(d, "harness-id"), []byte("new-id\n"), 0o600)
	writeLines(t, filepath.Join(os.Getenv("HOME"), ".claude", "projects", "-Users-x-proj", "new-id.jsonl"),
		usageLine(0, 5000, 0), usageLine(0, 7000, 0), usageLine(0, 9000, 0))
	got, err := ReadContextUsage(state, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got.Used != 9000 || got.Highest != 9000 || got.Window != 200000 {
		t.Fatalf("new conversation gave %+v", got)
	}
}
