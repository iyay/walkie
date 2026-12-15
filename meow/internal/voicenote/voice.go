package voicenote

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"walkie/internal/harnesskit"
	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// Voice notes arrive as .opus. Turning one into text is optional and platform-specific:
// macOS uses the Speech framework through a release-built helper, every other system says it
// cannot, and a cloud transcriber is used only when the user names one and gives it
// credentials. Nothing here ever uploads audio on its own.

// TranscribeTimeout bounds the whole conversion and transcription of one voice note. It is a
// variable so a test can make it short.
var TranscribeTimeout = 60 * time.Second

// ErrNoTranscriber says this machine has no way to read a voice note.
var ErrNoTranscriber = errors.New("voice transcription is not available on this system")

// TranscribeWith is upkeep.TranscribeVoice with its outside calls named.
func TranscribeWith(state, voicePath string, tools platform.MediaTools) (string, error) {
	// An explicitly configured transcriber wins, and only an explicit setting reaches it.
	if cmd := strings.TrimSpace(statedir.SessionFile(state, "transcriber")); cmd != "" {
		return runExternalTranscriber(cmd, voicePath, tools)
	}
	if !NativeTranscriberAvailable() {
		return "", ErrNoTranscriber
	}
	// The speech helper cannot read .opus, so ffmpeg makes a plain wav in a private temp file.
	if _, err := tools.LookPath("ffmpeg"); err != nil {
		return "", errors.New("ffmpeg is missing, so the voice note cannot be converted")
	}
	helper, err := tools.Helper(platform.NativeHelperName())
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "walkie-voice")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	wav := filepath.Join(dir, "note.wav")
	ctx, cancel := context.WithTimeout(context.Background(), TranscribeTimeout)
	defer cancel()
	if _, err := tools.Run(ctx, "ffmpeg", "-loglevel", "error", "-y", "-i", voicePath, "-ar", "16000", "-ac", "1", wav); err != nil {
		return "", errors.New("ffmpeg could not convert the voice note")
	}
	out, err := tools.RunBoth(ctx, helper, wav)
	if err != nil {
		// A denied Speech permission and a helper that refused both land here, and the
		// reason is the tool's own words.
		reason := strings.TrimSpace(string(out))
		if reason == "" {
			return "", errors.New("the speech helper failed")
		}
		return "", errors.New(reason)
	}
	return string(out), nil
}

// runExternalTranscriber runs the transcriber the user configured, with arguments rather than
// a shell, and never more than the one file path.
func runExternalTranscriber(command, voicePath string, tools platform.MediaTools) (string, error) {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return "", errors.New("the configured transcriber is empty")
	}
	ctx, cancel := context.WithTimeout(context.Background(), TranscribeTimeout)
	defer cancel()
	out, err := tools.Run(ctx, fields[0], append(fields[1:], voicePath)...)
	if err != nil {
		return "", errors.New("the configured transcriber failed")
	}
	return string(out), nil
}

// NativeTranscriberAvailable says whether this system has the built-in transcriber.
func NativeTranscriberAvailable() bool { return runtime.GOOS == "darwin" }

// CheckVoicePath says whether a path is a voice note walkie may read: a clean absolute .opus
// path, right in the media folder, and a plain file. Both the watcher and the CLI use it, so
// neither can be pointed at some other file.
func CheckVoicePath(stateDir, path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Ext(path) != ".opus" ||
		filepath.Dir(path) != filepath.Join(filepath.Clean(stateDir), "media") {
		return errors.New("the path is not a voice note in the media folder")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return errors.New("the voice note is gone")
	}
	if !info.Mode().IsRegular() {
		return errors.New("the voice note is not a plain file")
	}
	return nil
}

// voiceTag is a voice note item as the daemon writes it: the tag and nothing else.
var voiceTag = regexp.MustCompile(`^\[voice (/[^\]\n]+)\]$`)

// voiceReasonMax keeps a failure reason to one short line in the agent's item, in characters.
const voiceReasonMax = 120

// VoiceText turns a voice note item into the text the agent gets, with its transcript. The
// tag is plain text a user could type, so only a plain .opus file right in the media folder
// is transcribed; any other text comes back as it was and nothing runs on its path.
func VoiceText(stateDir, text string) string {
	m := voiceTag.FindStringSubmatch(text)
	if m == nil {
		return text
	}
	path := m[1]
	if CheckVoicePath(stateDir, path) != nil {
		return text
	}
	out, err := TranscribeWith(stateDir, path, platform.Media)
	if err == nil {
		out = strings.TrimSpace(out)
		if out == "" {
			err = errors.New("the transcript is empty")
		}
	}
	if err != nil {
		// The reason is the error's first line. No error here holds the transcriber command.
		reason, _, _ := strings.Cut(err.Error(), "\n")
		reason = harnesskit.CutRunes(reason, voiceReasonMax)
		return text + " (transcript failed: " + reason + ")"
	}
	return text + " transcript: " + out
}
