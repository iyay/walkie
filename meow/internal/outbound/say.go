package outbound

import (
	"context"
	"fmt"

	"walkie/internal/clienv"
)

// Say answers the user in the channel they are on. A session that is on WhatsApp gets exactly
// what walkie send would do. Any other session gets the text on stdout, so the agent shows it
// in the terminal, plus one line that says why it did not go to WhatsApp. Nothing is sent and
// no delivery record is touched, since no WhatsApp item was answered.
func Say(c *clienv.Env, ctx context.Context, args []string) int {
	opt, code := ParseSend(c, args)
	if code != 0 {
		return code
	}
	if why := clienv.OffWhatsApp(c, opt.N); why != "" {
		fmt.Fprintln(c.Out, opt.Text)
		// The file stays where it is, so its path tells the user what the answer carried.
		if opt.Doc != "" {
			fmt.Fprintf(c.Out, "file: %s\n", opt.Doc)
		}
		fmt.Fprintf(c.Out, "said in the terminal: session #%d is not on WhatsApp (%s)\n", opt.N, why)
		return 0
	}
	opt.Moves = true
	return SendOpt(c, ctx, opt)
}
