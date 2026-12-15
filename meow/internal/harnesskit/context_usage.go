package harnesskit

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/statedir"
)

// contextNoticeFile keeps what the reader learned about a session's context, so the next read
// goes on from where this one stopped and a restart forgets nothing.
const contextNoticeFile = "context-notice.json"

// A Claude Code window is 200k tokens, or 1M with the long-context models.
const (
	smallWindow = 200000
	largeWindow = 1000000
)

// ContextUsage is how full one session's context is, as its transcript shows it.
type ContextUsage struct {
	// ID is the conversation the numbers belong to. A new one starts the numbers over.
	ID string `json:"id"`
	// Offset is how far the transcript was read, always at the end of a whole line.
	Offset int64 `json:"offset"`
	// Used is the context size at the last reply, or the size a compact left (postTokens) until the
	// next reply. It is 0 while JustCompacted is set.
	Used    int `json:"used"`
	Highest int `json:"highest"`
	// Window is 0 when walkie cannot tell the size, so a reply shows tokens only.
	Window int    `json:"window"`
	Model  string `json:"model"`
	// ModelID is the model id of the last real reply, like claude-opus-5-5. Unlike the shown
	// model it tells the window.
	ModelID       string    `json:"model_id"`
	CompactAt     time.Time `json:"compact_at"`
	PreTokens     int       `json:"pre_tokens"`
	JustCompacted bool      `json:"just_compacted"`
	// Told is the highest notice level (80 or 90) the group heard since the last compact. It is
	// saved, so a daemon restart does not tell the same level twice.
	Told int `json:"told"`
}

// transcriptLine holds the few fields of a Claude Code transcript line the reader needs.
type transcriptLine struct {
	Type      string    `json:"type"`
	Subtype   string    `json:"subtype"`
	Timestamp time.Time `json:"timestamp"`
	Message   struct {
		Model string `json:"model"`
		Usage *struct {
			Input  int `json:"input_tokens"`
			Read   int `json:"cache_read_input_tokens"`
			Create int `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
	CompactMetadata struct {
		PreTokens  int `json:"preTokens"`
		PostTokens int `json:"postTokens"`
	} `json:"compactMetadata"`
}

// ReadContextUsage reads the new lines of session n's transcript and saves what it learned.
func ReadContextUsage(state string, n int) (ContextUsage, error) {
	d := statedir.SessionDir(state, n)
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	if harness != "Claude Code" {
		return ContextUsage{}, fmt.Errorf("context is not yet for %s", brief.OrUnknown(harness))
	}
	id := strings.TrimSpace(statedir.SessionFile(d, "harness-id"))
	if id == "" {
		return ContextUsage{}, errors.New("this session has no conversation yet")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ContextUsage{}, err
	}
	found, _ := filepath.Glob(HistoryPattern(home, harness, id, ""))
	if len(found) == 0 {
		return ContextUsage{}, fmt.Errorf("no transcript for conversation %s", id)
	}
	u := loadContextUsage(d)
	if u.ID != id {
		u = ContextUsage{ID: id}
	}
	if u, err = readTranscript(found[0], u); err != nil {
		return ContextUsage{}, err
	}
	u.Model = sessionModel(d, home)
	if u.Model == "" {
		u.Model = u.ModelID
	}
	u.Window = contextWindow(u.Model, u.ModelID, u.Highest)
	// A failed save only means the next read starts further back.
	_ = SaveContextUsage(d, u)
	return u, nil
}

// SaveContextUsage writes the usage to session folder d.
func SaveContextUsage(d string, u ContextUsage) error {
	data, err := json.Marshal(u)
	if err != nil {
		return err
	}
	return statedir.WriteFile(filepath.Join(d, contextNoticeFile), string(data)+"\n")
}

// loadContextUsage is the saved state, or a fresh one when the file is missing or broken.
func loadContextUsage(d string) ContextUsage {
	var u ContextUsage
	if json.Unmarshal([]byte(statedir.SessionFile(d, contextNoticeFile)), &u) != nil {
		return ContextUsage{}
	}
	return u
}

// readTranscript reads the whole lines after u.Offset. A line still being written has no new
// line at its end yet, so it is left for the next read.
func readTranscript(path string, u ContextUsage) (ContextUsage, error) {
	f, err := os.Open(path)
	if err != nil {
		return u, err
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() < u.Offset {
		// The file got shorter, so it is not the one the offset belongs to.
		u = ContextUsage{ID: u.ID}
	}
	if _, err := f.Seek(u.Offset, io.SeekStart); err != nil {
		return u, err
	}
	r := bufio.NewReader(f)
	for {
		raw, err := r.ReadBytes('\n')
		if err != nil {
			// io.EOF ends the read; a half line stays unread.
			if errors.Is(err, io.EOF) {
				return u, nil
			}
			return u, err
		}
		u.Offset += int64(len(raw))
		u = takeLine(u, raw)
	}
}

// takeLine folds one transcript line into the usage. Lines that do not parse are skipped: one
// bad line must not hide the rest.
func takeLine(u ContextUsage, raw []byte) ContextUsage {
	var l transcriptLine
	if json.Unmarshal(raw, &l) != nil {
		return u
	}
	switch {
	case l.Type == "system" && l.Subtype == "compact_boundary":
		meta := l.CompactMetadata
		u.CompactAt, u.PreTokens = l.Timestamp, meta.PreTokens
		u.Highest = max(u.Highest, meta.PreTokens)
		// Older Claude Code writes no size after a compact, and no new size comes until the
		// next reply, so the size stays unknown till then.
		u.Used, u.JustCompacted = meta.PostTokens, meta.PostTokens == 0
		// A compact clears the context, so the next fill gets its notices again.
		u.Told = 0
	case l.Type == "assistant" && l.Message.Usage != nil && l.Message.Model != "<synthetic>":
		m := l.Message.Usage
		used := m.Input + m.Read + m.Create
		// Claude Code's own notices (a usage limit, "No response requested.") carry a usage of
		// 0. They say nothing about the context, so the last real size stays.
		if used == 0 {
			return u
		}
		u.Used, u.JustCompacted = used, false
		u.Highest = max(u.Highest, used)
		if l.Message.Model != "" {
			u.ModelID = l.Message.Model
		}
	}
	return u
}

// sessionModel is the model the session runs: what its hook last said, else what walkie
// started it with, else the default in Claude Code's settings. walkie starts each session with
// its own model, so the shared settings come last.
func sessionModel(d, home string) string {
	for _, name := range []string{"model", LaunchModelFile} {
		// A start with no model writes "unknown", which names nothing.
		if m := strings.TrimSpace(statedir.SessionFile(d, name)); m != "" && m != "unknown" {
			return m
		}
	}
	var settings struct {
		Model string `json:"model"`
	}
	data, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err == nil && json.Unmarshal(data, &settings) == nil {
		return strings.TrimSpace(settings.Model)
	}
	return ""
}

// largeWindowFamilies are the model id families whose window is 1M. The name walkie shows, like
// "Opus 5.5 · low", never says the window, so the id decides. Add a family when a new one comes.
var largeWindowFamilies = []string{"claude-opus-5", "claude-sonnet-5", "claude-fable-5"}

// contextWindow is the window size, or 0 when nothing tells it. A session that ever held more
// than 200k tokens can only have the large window.
func contextWindow(model, id string, highest int) int {
	names := strings.ToLower(model + " " + id)
	large := strings.Contains(names, "[1m]") || strings.Contains(names, "1m context") || highest > smallWindow
	for _, family := range largeWindowFamilies {
		large = large || strings.HasPrefix(id, family)
	}
	switch {
	case large:
		return largeWindow
	case model != "" || id != "":
		return smallWindow
	}
	return 0
}
