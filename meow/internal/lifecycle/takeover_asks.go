package lifecycle

import (
	"strconv"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/wire"
)

// AskTakeoverStop is where a takeover start asks the daemon to stop the old agent of session n.
// A var, so a test can play the daemon's answer.
var AskTakeoverStop = func(c *clienv.Env, n int, token string) (daemonapi.Response, string) {
	return c.AskText(wire.Request{Cmd: "takeoverstop", Parts: map[string]string{"session": strconv.Itoa(n), "token": token}})
}

// TellTakeoverDone is where a takeover start tells the daemon the session moved, so its clock
// for the takeover stops and the group can be told. asked is the effort the user asked for,
// so the group can hear when the agent runs another one. A var, so a test can play the daemon.
var TellTakeoverDone = func(c *clienv.Env, n int, token, asked string) (daemonapi.Response, string) {
	return c.AskText(wire.Request{Cmd: "takeoverdone", Parts: map[string]string{"session": strconv.Itoa(n), "token": token, "asked": asked}})
}
