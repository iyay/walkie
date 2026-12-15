package harnesskit

// LaunchConfig is what one launch may run: the command per harness, and the harnesses launch.json
// names itself. A named command never goes through its harness's own API steps.
type LaunchConfig struct {
	LoginPath string
	Commands  map[string][]string
	Override  map[string]bool
}

// Command is the argv one harness starts with, if it has one.
func (c LaunchConfig) Command(harness string) ([]string, bool) {
	argv, ok := c.Commands[harness]
	return argv, ok && len(argv) > 0
}

// Named says whether launch.json names this harness's command itself.
func (c LaunchConfig) Named(harness string) bool { return c.Override[harness] }
