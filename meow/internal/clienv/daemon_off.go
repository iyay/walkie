package clienv

import "path/filepath"

// OffMark is the file that tells every start of the daemon to stay down.
func OffMark(c *Env) string { return filepath.Join(c.Dir, "meow-off") }
