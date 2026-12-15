package upkeep

import (
	"errors"
	"fmt"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/platform"
	"walkie/internal/voicenote"
)

// TranscriptFailure is the marker the watcher already prints when a voice note cannot be
// read, so the agent asks for text instead of guessing.
const TranscriptFailure = "(transcript failed)"

// TranscribeVoice turns one saved voice note into text. Every failure path leaves the
// original attachment alone: the caller keeps the path and prints the failure marker.
func TranscribeVoice(c *clienv.Env, path string) (string, error) {
	if err := voicenote.CheckVoicePath(c.Dir, path); err != nil {
		return "", err
	}
	text, err := voicenote.TranscribeWith(c.Dir, path, platform.Media)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(text) == "" {
		return "", errors.New("the transcript is empty")
	}
	return strings.TrimSpace(text), nil
}

// Transcribe prints the text of one saved voice note, or says why it cannot.
func Transcribe(c *clienv.Env, args []string) int {
	if len(args) != 1 {
		fmt.Fprint(c.Err, "usage: walkie transcribe <voice note path>\n")
		return 2
	}
	text, err := TranscribeVoice(c, args[0])
	if err != nil {
		fmt.Fprintf(c.Out, "%s\n", TranscriptFailure)
		fmt.Fprintf(c.Err, "walkie: %v\n", err)
		return 1
	}
	fmt.Fprintln(c.Out, text)
	return 0
}
