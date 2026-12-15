package outbound

import (
	"fmt"
	"strconv"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/statedir"
)

// ParseSend reads the flags, which count wherever they stand: an agent may put --ask after
// the text, and a flag read as text would go out as the push body.
func ParseSend(c *clienv.Env, args []string) (SendOptions, int) {
	var opt SendOptions
	usage := func() int {
		fmt.Fprint(c.Err, "usage: walkie send <n> [--start] [--blocker] [--ask] [--done] [--feedback-invite [--feedback-language <tag> --feedback-text <text>]] [--tip <id> [--tip-language <tag> --tip-text \"<text>\"]] [--notify|--notify-emergency] [--doc <file>|--image <file>|--review <file>] \"<text>\" [\"<push text>\"]\n")
		return 2
	}
	if len(args) == 0 {
		return opt, usage()
	}
	// A bare number that is no session number is a mistake, not text to send.
	if _, err := strconv.Atoi(args[0]); err == nil {
		n, ok := statedir.ParseSession(args[0])
		if !ok {
			fmt.Fprintf(c.Err, "session #%s is not a session number (1 to 99)\n", args[0])
			return opt, 2
		}
		opt.N = n
		args = args[1:]
	} else {
		fmt.Fprintln(c.Err, "run walkie start first, then pass its session number to walkie send")
		return opt, 2
	}
	var words []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--feedback-invite":
			opt.FeedbackInvite = true
		case a == "--feedback-language" || a == "--feedback-text":
			if i+1 >= len(args) {
				return opt, usage()
			}
			i++
			if a == "--feedback-language" {
				opt.FeedbackLanguage = args[i]
			} else {
				opt.FeedbackText = args[i]
			}
		case a == "--tip" || a == "--tip-language" || a == "--tip-text":
			if i+1 >= len(args) {
				return opt, usage()
			}
			i++
			switch a {
			case "--tip":
				opt.Tip = args[i]
			case "--tip-language":
				opt.TipLanguage = args[i]
			case "--tip-text":
				opt.TipText = args[i]
			}
		case a == "--ask":
			opt.Ask = true
		case a == "--done":
			opt.Done = true
		case a == "--start":
			opt.Start = true
		case a == "--blocker":
			opt.Blocker = true
		case a == "--notify":
			opt.Notify = true
		case a == "--notify-emergency":
			opt.Emergency = true
		// Left out of the usage line: only the omp extension's permission notice uses it.
		case a == "--keep-thinking":
			opt.KeepThinking = true
		case a == "--doc", a == "--image", a == "--review":
			// One file per send: a document, a picture and a review document mix by mistake.
			if i+1 >= len(args) || (opt.HasDoc && (opt.Image != (a == "--image") || opt.Review != (a == "--review"))) {
				return opt, usage()
			}
			i++
			opt.Doc, opt.HasDoc, opt.Image, opt.Review = args[i], true, a == "--image", a == "--review"
		case strings.HasPrefix(a, "--"):
			return opt, usage()
		default:
			words = append(words, a)
		}
	}
	// The text and the push text are turned before any check, so the empty and length checks
	// see what really goes out.
	turned := false
	for i := range words {
		var changed bool
		words[i], changed = LiteralBreaks(words[i])
		turned = turned || changed
	}
	if turned {
		fmt.Fprintln(c.Err, `note: turned literal \n into line breaks`)
	}
	// One push is either the agent's choice or an emergency, never both.
	if len(words) == 0 || len(words) > 2 || words[0] == "" || (opt.Notify && opt.Emergency) {
		return opt, usage()
	}
	if opt.Tip != "" || opt.TipLanguage != "" || opt.TipText != "" {
		if _, err := delivery.OnboardingText(opt.Tip, opt.TipLanguage, opt.TipText); err != nil {
			fmt.Fprintln(c.Err, err)
			return opt, 2
		}
	}
	if opt.FeedbackInvite || opt.FeedbackLanguage != "" || opt.FeedbackText != "" {
		if !opt.FeedbackInvite || !opt.Done || opt.Ask || opt.KeepThinking {
			return opt, usage()
		}
		if _, err := FeedbackInviteText(opt.FeedbackLanguage, opt.FeedbackText); err != nil {
			fmt.Fprintln(c.Err, err)
			return opt, 2
		}
	}
	opt.Text = words[0]
	// A prompt sent with --keep-thinking asks mid-work, so it ends no order.
	if !opt.KeepThinking {
		if opt.Ask {
			opt.Closes = "ask"
		} else if opt.Done {
			opt.Closes = "done"
		}
	}
	if len(words) == 2 {
		opt.Note = words[1]
	}
	return opt, 0
}

// LiteralBreaks turns the two characters \n into a line break when a text holds no real break.
// An agent that writes \n inside a double-quoted shell string sends a backslash and an n, and
// the group would see one block with \n printed in it. A text with a real break is left as it
// is: there the agent knows how to break lines, so a \n in it is meant as text. A text that is
// only breaks once turned is empty, so it is refused like an empty text. changed says whether
// the text was turned.
func LiteralBreaks(text string) (string, bool) {
	if strings.ContainsAny(text, "\r\n") || !strings.Contains(text, `\n`) {
		return text, false
	}
	turned := strings.ReplaceAll(strings.ReplaceAll(text, `\r\n`, "\n"), `\n`, "\n")
	if strings.TrimSpace(turned) == "" {
		return "", true
	}
	return turned, true
}

func FeedbackInviteText(language, localized string) (string, error) {
	text, err := delivery.OnboardingText("quick-start", language, localized)
	if err != nil {
		return "", err
	}
	if language == "" {
		text = "Was anything frustrating, or is there something you would change? Send /feedback followed by your thoughts. You can skip this."
	}
	if strings.Contains(strings.ToLower(text), "walkie") {
		return "", fmt.Errorf("feedback invitation must not name the product")
	}
	return text, nil
}
