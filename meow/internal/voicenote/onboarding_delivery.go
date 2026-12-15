package voicenote

import (
	"context"
	"strings"
	"time"

	"walkie/internal/platform"
)

// NativeVoiceReady says whether the darwin speech helper may transcribe. It asks for the
// authorization status only, so a tip never opens a system prompt.
func NativeVoiceReady() bool {
	if _, err := platform.Media.LookPath("ffmpeg"); err != nil {
		return false
	}
	helper, err := platform.Media.Helper(platform.NativeHelperName())
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	status, err := platform.Media.Run(ctx, helper, "--authorization-status")
	return err == nil && strings.TrimSpace(string(status)) == "authorized"
}
