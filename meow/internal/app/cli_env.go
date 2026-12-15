package app

import "walkie/internal/clienv"

// cli is the state folder and output of one daemon task. The daemon only builds it and calls
// the clienv.Env methods through it.
type cli struct{ clienv.Env }

// newCLI is one run for a state folder, with no output of its own.
func newCLI(dir string) *cli { return &cli{Env: clienv.Env{Dir: dir}} }
