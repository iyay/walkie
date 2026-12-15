package watching

import (
	"context"

	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/outbound"
)

// AdapterFor picks how a session's replies reach its harness: Codex has its own queue
// command, and every other harness reads the printed reply in its next turn. A Codex session
// without its thread id cannot be queued, so it falls back to the printed reply.
func AdapterFor(c *clienv.Env, n int) harnesskit.Adapter {
	ident := harnessrt.SessionIdentity(c, n)
	switch {
	case ident.Name == "OpenCode":
		// Its session id comes from the plugin's command callback, and the reply lands in
		// that session through the running V2 service.
		return harnesskit.OpenCodeAdapterFor(ident.ID)
	case ident.Name == "Codex" && ident.ID != "":
		// The adapter names the subcommand; the program in front of it is codex. A session
		// bound to a Codex home queues there, whatever home the watcher's own shell has.
		run := func(ctx context.Context, args ...string) (string, error) {
			return harnessrt.RunHarnessCommand(ctx, append([]string{"codex"}, args...)...)
		}
		if b, ok := harnessrt.CodexBindingFor(c, n); ok {
			run = func(ctx context.Context, args ...string) (string, error) {
				return harnessrt.RunInCodexHome(ctx, b.Home, append([]string{"codex"}, args...)...)
			}
		}
		// A reply for a stopped thread is held for another live session instead.
		return outbound.RerouteAdapter{C: c, N: n, Inner: harnessrt.CommandAdapter{Dir: c.Dir, Name: "Codex", Run: run}}
	}
	return StdoutAdapter{Out: c.Out}
}
