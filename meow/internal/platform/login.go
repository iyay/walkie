package platform

// LoginPlan is one service file this release owns, and the commands that register it.
type LoginPlan struct {
	// Path is the file, relative to the user's home.
	Path    string
	Content string
	// Load and Unload register and unregister the file with the platform's user service
	// manager. A missing manager is reported, never fatal to walkie itself.
	Load   [][]string
	Unload [][]string
	// Forget makes the service manager drop a loaded service whose file is about to change,
	// where the manager would else keep running the old definition. On macOS that stops the
	// daemon, and the load after it starts it again. Linux has none: its Load reads the unit
	// again, and its Unload would stop a running daemon for nothing.
	Forget [][]string
	// NeedsPath says each Load and Unload command takes the service file path as its last
	// argument. launchd does; systemd names the unit instead.
	NeedsPath bool
	// Remove lists Walkie-owned files of an older release that must go before this one.
	Remove []string
	// Marks are the pieces of Content that say which walkie binary the service starts and
	// on which state folder. An installed file that holds them all is this same setup, as
	// another release wrote it.
	Marks []string
}
