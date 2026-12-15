package wsops

import (
	"os"
	"path/filepath"

	"walkie/internal/harnesskit"
)

// TakeoverReadLine is the last line a takeover start prints, so the new agent reads its context
// before it answers anyone.
const TakeoverReadLine = "Read these files before your first answer."

// TakeoverContext lists the files a new agent should read: the handoff the old agent wrote, the
// old conversation's transcript, and the group's WhatsApp history. d is the session's folder.
// A file is named only when it exists, and only a path is given, never what is in it. A harness
// whose store walkie does not know adds no transcript. Nothing found gives no lines at all.
// oldHome is the Codex home the old thread lived in, read before the move wrote the new owner.
func TakeoverContext(d, oldHarness, oldID, oldHome string) []string {
	var lines []string
	if p := filepath.Join(d, "handoff.md"); isFile(p) {
		lines = append(lines, "Handoff from the old agent: "+p)
	}
	for _, p := range oldTranscripts(oldHarness, oldID, oldHome) {
		lines = append(lines, "Old conversation transcript: "+p)
	}
	// The order record is the only per-group text walkie keeps for one session. The shared
	// inbox holds every group, so it is never named here.
	if p := filepath.Join(d, "delivered-orders.jsonl"); isFile(p) {
		lines = append(lines, "Group WhatsApp history: "+p)
	}
	if len(lines) > 0 {
		lines = append(lines, TakeoverReadLine)
	}
	return lines
}

func isFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// oldTranscripts finds the old conversation's file in the harness's own store. The id goes into
// a file pattern, so only the shape its harness uses passes.
func oldTranscripts(harness, id, codexHome string) []string {
	resume, ok := harnesskit.RecoveryResume[harness]
	if !ok || !resume.ID.MatchString(id) {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	var pattern string
	switch harness {
	case "Claude Code":
		pattern = filepath.Join(harnesskit.ClaudeConfigDir(), "projects", "*", id+".jsonl")
	case "Codex":
		if codexHome == "" {
			return nil
		}
		pattern = filepath.Join(codexHome, "sessions", "*", "*", "*", "rollout-*-"+id+".jsonl")
	case "OMP":
		pattern = filepath.Join(home, ".omp", "agent", "sessions", "*", "*_"+id+".jsonl")
	case "pi":
		pattern = filepath.Join(home, ".pi", "agent", "sessions", "*", "*_"+id+".jsonl")
	default:
		return nil
	}
	found, _ := filepath.Glob(pattern)
	var files []string
	for _, p := range found {
		if isFile(p) {
			files = append(files, p)
		}
	}
	return files
}
