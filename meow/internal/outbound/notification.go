package outbound

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/push"
	"walkie/internal/statedir"
)

// Server points pushes at a custom ntfy server, and says which one is in use. Nothing is
// written before the server answered a probe, so a bad URL or token never lands in state.
func Server(c *clienv.Env, args []string) int {
	if len(args) == 0 {
		fmt.Fprintf(c.Out, "ntfy server: %s\n", push.NtfyURL(c.Dir))
		return 0
	}
	if args[0] == "off" || args[0] == "default" {
		os.Remove(filepath.Join(c.Dir, "ntfy-url"))
		os.Remove(filepath.Join(c.Dir, "ntfy-token"))
		fmt.Fprintf(c.Out, "ntfy server: %s\n", push.NtfyURL(c.Dir))
		return 0
	}
	if !strings.HasPrefix(args[0], "http://") && !strings.HasPrefix(args[0], "https://") {
		fmt.Fprint(c.Err, "usage: walkie server <http(s)://url> [token]\n")
		return 2
	}
	server := args[0]
	token := ""
	if len(args) > 1 {
		token = args[1]
	}
	if strings.ContainsAny(token, "\r\n") {
		fmt.Fprint(c.Err, "token has a line break, refusing\n")
		return 1
	}
	topic := push.NtfyTopic(c.Dir)
	if topic == "" {
		fmt.Fprint(c.Err, "no active topic; run /walkie setup first or pick a topic\n")
		return 1
	}
	code, err := ProbeNtfy(server, topic, token)
	switch {
	case err != nil:
		fmt.Fprintf(c.Err, "server not reachable: %s\n", server)
		return 1
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		fmt.Fprintf(c.Err, "server refused the token (http %d)\n", code)
		return 1
	case code != http.StatusOK:
		fmt.Fprintf(c.Err, "server answered http %d, refusing\n", code)
		return 1
	}
	writeErr := statedir.WriteFile(filepath.Join(c.Dir, "ntfy-url"), server+"\n")
	if writeErr == nil && token != "" {
		writeErr = statedir.WriteFile(filepath.Join(c.Dir, "ntfy-token"), token+"\n")
		if writeErr == nil {
			os.Chmod(filepath.Join(c.Dir, "ntfy-token"), 0600)
		}
	}
	if writeErr != nil {
		// Half a setting is worse than none: the server the user asked for is not in force.
		os.Remove(filepath.Join(c.Dir, "ntfy-url"))
		os.Remove(filepath.Join(c.Dir, "ntfy-token"))
		fmt.Fprintf(c.Err, "cannot save the ntfy server: %v\n", writeErr)
		return 1
	}
	if token == "" {
		os.Remove(filepath.Join(c.Dir, "ntfy-token"))
	}
	fmt.Fprintf(c.Out, "ntfy server: %s\n", server)
	return 0
}

// Notification turns one session's phone pushes on or off, or says which it is. The WhatsApp
// messages always go out; only the push to the phone is blocked.
func Notification(c *clienv.Env, args []string) int {
	usage := func() int {
		fmt.Fprint(c.Err, "usage: walkie notification <n> on|off|status\n")
		return 2
	}
	if len(args) != 2 {
		return usage()
	}
	n, ok := statedir.ParseSession(args[0])
	if !ok {
		return usage()
	}
	word := args[1]
	if word != "on" && word != "off" && word != "status" {
		return usage()
	}
	if !c.SessionExists(n) {
		fmt.Fprintf(c.Err, "walkie: session #%d does not exist\n", n)
		return 1
	}
	mark := filepath.Join(c.SessionDir(n), NotifyOffFile)
	var err error
	switch word {
	case "off":
		err = statedir.WriteFile(mark, "")
	case "on":
		if err = os.Remove(mark); os.IsNotExist(err) {
			err = nil
		}
	}
	if err != nil {
		fmt.Fprintf(c.Err, "walkie: cannot save the notification setting: %v\n", err)
		return 1
	}
	on, err := notifyAllowed(c, n)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie: cannot read the notification setting: %v\n", err)
		return 1
	}
	if on {
		fmt.Fprintln(c.Out, "on")
	} else {
		fmt.Fprintln(c.Out, "off")
	}
	return 0
}
