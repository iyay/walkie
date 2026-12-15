package harnessrt

import (
	"context"
	"os/exec"
)

// OpenNativeURL opens a link in one exact app, never whichever app claims the scheme.
var OpenNativeURL = func(ctx context.Context, appPath, url string) error {
	return exec.CommandContext(ctx, "open", "-a", appPath, url).Run()
}

// QueueCodexThread hands a message to one thread in one Codex home.
var QueueCodexThread = func(ctx context.Context, home, thread, message string) error {
	_, err := RunInCodexHome(ctx, home, "codex", "queue", "--thread", thread, "--message="+message)
	return err
}
