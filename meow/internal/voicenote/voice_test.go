package voicenote

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// TestVoiceTextReasonKeepsWholeCharacters checks that a long reason from the speech helper is
// cut between characters, so the item stays valid text.
func TestVoiceTextReasonKeepsWholeCharacters(t *testing.T) {
	if !NativeTranscriberAvailable() {
		t.Skip("the speech helper reason only exists where the native transcriber runs")
	}
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "media"), 0700)
	note := filepath.Join(dir, "media", "note.opus")
	statedir.WriteFile(note, "audio")
	old := platform.Media
	platform.Media = platform.MediaTools{
		LookPath: func(string) (string, error) { return "/usr/bin/ffmpeg", nil },
		Run:      func(context.Context, string, ...string) ([]byte, error) { return nil, nil },
		RunBoth: func(context.Context, string, ...string) ([]byte, error) {
			return []byte("a" + strings.Repeat("音", 200)), errors.New("exit 1")
		},
		Helper: func(string) (string, error) { return "/app/helpers/walkie-transcribe", nil },
	}
	t.Cleanup(func() { platform.Media = old })
	got := VoiceText(dir, "[voice "+note+"]")
	if !utf8.ValidString(got) {
		t.Fatalf("the reason split a character: %q", got)
	}
	reason := strings.TrimSuffix(strings.TrimPrefix(got, "[voice "+note+"] (transcript failed: "), ")")
	if n := utf8.RuneCountInString(reason); n != 120 {
		t.Fatalf("reason is %d characters, want 120", n)
	}
}
