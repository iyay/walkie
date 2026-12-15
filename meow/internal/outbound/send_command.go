package outbound

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"walkie/internal/clienv"
	"walkie/internal/launcher"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// Send delivers one message and an optional file to a session's group. The daemon marks it
// unread on the phone. It decides whether WhatsApp took it; a failure never claims delivery.
func Send(c *clienv.Env, ctx context.Context, args []string) int {
	opt, code := ParseSend(c, args)
	if code != 0 {
		return code
	}
	opt.Moves = true
	return SendOpt(c, ctx, opt)
}

// SendOpt delivers one message whose arguments are already read.
func SendOpt(c *clienv.Env, ctx context.Context, opt SendOptions) int {
	d := c.SessionDir(opt.N)
	if st, err := os.Stat(d); err != nil || !st.IsDir() {
		fmt.Fprintf(c.Err, "session #%d does not exist; run walkie start first\n", opt.N)
		return 2
	}
	// An answer names the skills the agent loaded for it, so the user on the phone can see them.
	var carried []string
	if opt.Closes != "" {
		opt.Text, carried = clienv.WithSkillsLine(opt.Text, d)
	}
	// Lines of any length go out: WhatsApp wraps them, and a sentence cut by hand reads worse.
	if utf8.RuneCountInString(opt.Text) > wire.MaxText {
		fmt.Fprintf(c.Out, "NOT SENT: the message is longer than %d characters, shorten it or send a file with --doc\n", wire.MaxText)
		return 1
	}
	group := strings.TrimSpace(statedir.SessionFile(d, "group"))
	if group == "" {
		fmt.Fprintf(c.Out, "NOT SENT: session #%d has no group; start a new session with walkie start\n", opt.N)
		return 1
	}
	if opt.Review {
		cleanup := PrepareReview(c, &opt)
		// The daemon has read the file once the send answers, queued sends included.
		defer cleanup()
	}
	if opt.HasDoc {
		name := opt.Doc
		if name == "" {
			name = "''"
		}
		// A pipe, a device or a folder is refused before anything opens it.
		if wire.RegularFile(opt.Doc) != nil {
			fmt.Fprintf(c.Out, "NOT SENT: cannot read %s\n", name)
			return 1
		}
		// The text now goes before the file, so a file the daemon would refuse is refused here
		// first. The picture is decoded whole, the way the daemon checks it.
		if opt.Image {
			_, err := wire.LoadPicture(opt.Doc)
			switch {
			case errors.Is(err, wire.ErrNotPicture):
				fmt.Fprintf(c.Out, "NOT SENT: %s is not a PNG or JPEG picture\n", name)
				return 1
			case errors.Is(err, wire.ErrTooBig):
				fmt.Fprintf(c.Out, "NOT SENT: %s is over 50 megapixels; send it with --doc\n", name)
				return 1
			case err != nil:
				fmt.Fprintf(c.Out, "NOT SENT: cannot read %s\n", name)
				return 1
			}
		} else if st, err := os.Stat(opt.Doc); err == nil && st.Size() > wire.MaxDocBytes {
			fmt.Fprintf(c.Out, "NOT SENT: %s is over 100 MiB\n", name)
			return 1
		}
	}
	if err := c.Ensure(ctx); err != nil {
		// The daemon is off on purpose: say that, with the reason when the daemon turned itself
		// off, and never claim WhatsApp broke.
		if errors.Is(err, platform.ErrMeowOff) {
			fmt.Fprintln(c.Out, err.Error())
			opt.Report(SendHandled)
			return 1
		}
		return SayUnavailable(c, opt)
	}
	code, down, why := SendToGroup(c, opt, d, group)
	// The names leave the file once the answer went out, waits in the outbox, or may have gone
	// out. Only a send that surely did not go out keeps them for the next answer.
	if carried != nil && (code == 0 || why == MaybeSent || why == TextOut) {
		clienv.TakeSkills(d, carried)
	}
	// A final answer or a question back marks the turn done only once it went out or waits in
	// the outbox, so a refused answer never looks finished.
	// A text that went out before its file failed is still the answer. A held answer is not
	// done yet: its turn end writes the mark.
	if (code == 0 || why == TextOut) && opt.Closes != "" && why != HeldAnswer {
		launcher.StatusMark(c, opt.N, "✅")
	}
	// A link that is down gets the unavailable news and nothing more, the way it did when the
	// link was checked first.
	if down {
		return SayUnavailable(c, opt)
	}
	switch {
	case why == MaybeSent, why == TextOut:
		opt.Report(SendHandled)
	case why == LostAnswer:
		opt.Report(SendLost)
	case code != 0:
		opt.Report(SendRefused)
	}
	// An emergency must reach the phone even when WhatsApp refused the message. A send that may
	// have gone out was already pushed by the daemon, so it is not pushed again here.
	if code != 0 && opt.Emergency && why != MaybeSent && why != TextOut {
		PushSession(c, opt, d, group)
	}
	return code
}
