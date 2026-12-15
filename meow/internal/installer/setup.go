package installer

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/platform"
	"walkie/internal/push"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// setupWait is how long setup waits for a pairing code before it says where to find one.
const setupWait = 20

// Setup stores the account the daemon serves and a push topic, then starts the daemon, which
// asks WhatsApp for a pairing code while the account is not linked yet.
func Setup(c *clienv.Env, ctx context.Context, args []string) int {
	return setupAs(c, ctx, args, "setup")
}

// Link is walkie link, the name people see for linking WhatsApp. With a number it works like
// walkie setup. With none it asks for the number and links only on a typed yes, so an Enter,
// a no or closed input never links a number.
func Link(c *clienv.Env, ctx context.Context, args []string) int {
	if len(args) != 0 {
		return setupAs(c, ctx, args, "link")
	}
	in := bufio.NewReader(c.In)
	fmt.Fprint(c.Out, "Your WhatsApp number, digits only with country code: ")
	phone := strings.TrimSpace(readLine(in))
	if phone == "" {
		fmt.Fprintln(c.Out, "\nNothing was linked.")
		return 0
	}
	if !ValidPhone(phone) {
		return setupAs(c, ctx, []string{phone}, "link")
	}
	fmt.Fprintln(c.Out, PairingRisk)
	fmt.Fprint(c.Out, "Link this number? Type y to link, Enter to skip: ")
	switch strings.ToLower(strings.TrimSpace(readLine(in))) {
	case "y", "yes":
		return setupAs(c, ctx, []string{phone, "--accept-risk"}, "link")
	}
	fmt.Fprintln(c.Out, "\nNothing was linked.")
	return 0
}

// readLine reads one typed line. A read error, closed input among them, reads as nothing typed.
func readLine(in *bufio.Reader) string {
	line, _ := in.ReadString('\n')
	return line
}

// setupAs runs walkie setup or walkie link; name is the command its own lines tell the
// person to run again.
func setupAs(c *clienv.Env, ctx context.Context, args []string, name string) int {
	usage := func() int {
		fmt.Fprintf(c.Err, "usage: walkie %s <phone, digits only, with country code, like 62812345678> [--accept-risk]\n", name)
		return 2
	}
	// The flag may come before or after the phone. Anything else is a typo.
	accepted := false
	var rest []string
	for _, a := range args {
		if a == "--accept-risk" {
			accepted = true
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) != 1 || !ValidPhone(rest[0]) {
		return usage()
	}
	phone := rest[0]
	// A number already stored was agreed to before, so a second run, which makes the
	// community, does not ask again. Any other number waits for the user to accept the risk.
	if !accepted && strings.TrimSpace(statedir.SessionFile(c.Dir, "self")) != phone {
		fmt.Fprintln(c.Out, PairingRisk)
		fmt.Fprintf(c.Out, "Once you accept, run: walkie %s %s --accept-risk\n", name, phone)
		return 3
	}
	res, err := Pair(c, ctx, phone, func() {
		fmt.Fprintf(c.Out, "self chat: %s@s.whatsapp.net\n", phone)
		pushVia := "an ntfy.sh push"
		if url := push.NtfyURL(c.Dir); url != push.NtfyDefault {
			pushVia = "a push through " + url
		}
		fmt.Fprintf(c.Out, "ntfy topic: %s\n", strings.TrimSpace(statedir.SessionFile(c.Dir, "topic")))
		fmt.Fprint(c.Out, "Why ntfy: WhatsApp does not ring the phone for messages in your own chat, so each message also\n")
		fmt.Fprintf(c.Out, "goes out as %s. To get them, install the ntfy app (iOS or Android) and subscribe\n", pushVia)
		fmt.Fprint(c.Out, "to the topic above. It is optional: /walkie topic off turns pushes off.\n")
	})
	var community communityError
	switch {
	case errors.As(err, &community):
		fmt.Fprintf(c.Out, "community not made: %s\n", community.why)
		return 1
	case err != nil:
		fmt.Fprintln(c.Err, err)
		return 1
	case res.MeowOff:
		// The mark's line says why the daemon is off; the user's own off keeps its old line.
		fmt.Fprintln(c.Out, res.Off.Line(time.Now()))
		return 0
	case res.Linked && res.NoCommunity:
		fmt.Fprint(c.Out, "linked\n")
		return 0
	case res.Linked:
		fmt.Fprint(c.Out, "community: "+CommunityName+"\n")
		return 0
	case res.Code != "":
		fmt.Fprintf(c.Out, "pairing code: %s (WhatsApp > Linked devices > Link with phone number)\n", res.Code)
	default:
		fmt.Fprintf(c.Out, "no pairing code yet; it also goes to your ntfy topic and to %s\n", res.LogPath)
	}
	if Layout(c) == LayoutByProject {
		fmt.Fprint(c.Out, "After you link, run /walkie setup again to check the link.\n")
		return 0
	}
	fmt.Fprint(c.Out, "After you link, run /walkie setup again to make the community.\n")
	return 0
}

// communityError is a linked account whose community could not be made. walkie setup prints
// it on stdout, as it always has, where every other failure goes to stderr.
type communityError struct{ why string }

func (e communityError) Error() string { return "community not made: " + e.why }

// Pair stores the account and a push topic, starts the daemon and waits for a pairing code,
// or makes the community once the account is linked. saved runs after the account and topic
// are written, before the daemon starts, so setup can show them.
func Pair(c *clienv.Env, ctx context.Context, phone string, saved func()) (PairResult, error) {
	// Nothing is written before the number is known good.
	if err := os.MkdirAll(c.Dir, 0700); err != nil {
		return PairResult{}, fmt.Errorf("cannot make the state folder: %v", err)
	}
	if err := statedir.WriteFile(filepath.Join(c.Dir, "self"), phone+"\n"); err != nil {
		return PairResult{}, fmt.Errorf("cannot save the account: %v", err)
	}
	// A random topic, since anyone who knows a topic name can read its pushes.
	if strings.TrimSpace(statedir.SessionFile(c.Dir, "topic")) == "" {
		statedir.WriteFile(filepath.Join(c.Dir, "topic"), RandomTopic()+"\n")
	}
	if saved != nil {
		saved()
	}
	// walkie daemon off is the user's kill switch, and the daemon sets the same mark when
	// WhatsApp refuses its link. setup never undoes it, whatever the mark holds.
	if st, off := platform.ReadOffMark(c.Dir); off {
		return PairResult{MeowOff: true, Off: st}, nil
	}
	logPath := filepath.Join(c.Dir, "meow-notify.log")
	seen := FileSize(logPath)
	if err := c.Ensure(ctx); err != nil {
		return PairResult{}, fmt.Errorf("could not start the walkie daemon: %v", err)
	}
	// Wait only for the code, never for the link: a code goes stale in about two minutes.
	wait := setupWait
	if v := os.Getenv("WALKIE_SETUP_WAIT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			wait = n
		}
	}
	code := ""
	for i := 0; i <= wait; i++ {
		if Linked(c) {
			break
		}
		if code = PairingCode(logPath, seen); code != "" {
			break
		}
		if i < wait {
			time.Sleep(time.Second)
		}
	}
	if !Linked(c) {
		return PairResult{Code: code, LogPath: logPath}, nil
	}
	if Layout(c) == LayoutByProject {
		return PairResult{Linked: true, NoCommunity: true}, nil
	}
	// The daemon keeps one community; a second setup gets the same one back.
	if made, why := c.AskText(wire.Request{Cmd: "mkcommunity", Name: CommunityName}); !made.OK {
		return PairResult{}, communityError{why}
	}
	return PairResult{Linked: true}, nil
}

// Linked says whether the daemon runs and serves this account.
func Linked(c *clienv.Env) bool {
	resp, err := c.Ask(wire.Request{Cmd: "status"})
	return err == nil && resp.Status == "linked"
}
