package platform

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"walkie/internal/statedir"
)

// MediaWaitDelay is how long a killed program gets to let go of its pipes. Without it, a
// child that kept stdout open would hold the call past the limit.
const MediaWaitDelay = 5 * time.Second

// helperVersion is where packaged helpers live, beside the binary of this release.
const helpersDir = "helpers"

// MediaTools are the outside programs and paths this file needs. A test replaces them, so no
// test runs ffmpeg or a speech helper.
type MediaTools struct {
	// LookPath says whether a program exists.
	LookPath func(name string) (string, error)
	// Run runs one program with an argument list, never a shell, keeping stdout only.
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
	// RunBoth keeps both streams, which is how a helper's reason reaches the user.
	RunBoth func(ctx context.Context, name string, args ...string) ([]byte, error)
	// Helper resolves one packaged helper inside this release.
	Helper func(name string) (string, error)
}

// DefaultMediaTools is the real machine.
func DefaultMediaTools() MediaTools {
	return MediaToolsWithin(MediaWaitDelay)
}

// MediaToolsWithin is the real machine with its own wait delay. A test passes a short one so
// a stuck program does not hold it for the full MediaWaitDelay.
func MediaToolsWithin(delay time.Duration) MediaTools {
	return MediaTools{
		LookPath: exec.LookPath,
		Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, name, args...)
			cmd.WaitDelay = delay
			return cmd.Output()
		},
		RunBoth: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			// The speech helper writes its reason on stderr, so both streams are kept.
			cmd := exec.CommandContext(ctx, name, args...)
			cmd.WaitDelay = delay
			return cmd.CombinedOutput()
		},
		Helper: packagedHelper,
	}
}

var Media = DefaultMediaTools()

// packagedHelper is a helper shipped with this release, next to the binary. It is built when
// the release is made, never on the user's machine.
func packagedHelper(name string) (string, error) {
	exe, err := statedir.ExePath()
	if err != nil {
		return "", err
	}
	path := filepath.Join(filepath.Dir(exe), helpersDir, name)
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		return "", errors.New(name + " is not packaged with this release")
	}
	return path, nil
}
