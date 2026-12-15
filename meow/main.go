// walkie is the WhatsApp bridge for coding agents. Its daemon links to WhatsApp as a linked
// device and serves the walkie commands over a local socket. It sends only to the linked
// account and the groups it made, and keeps only messages from those chats. Run
// `walkie help` for the commands.
package main

import (
	"context"
	"os"

	"walkie/internal/app"
	"walkie/internal/cmdline"
)

func main() {
	// The binary has one entry, whatever its file is called, so a copy under another name
	// still runs the walkie commands.
	cmdline.DaemonMain = app.ServeMain
	os.Exit(cmdline.RunCLI(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
