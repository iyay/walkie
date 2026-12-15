package outbound

import (
	"encoding/json"
	"fmt"

	"walkie/internal/clienv"
	"walkie/internal/report"
	"walkie/internal/wire"
)

const telemetryUsage = "usage: walkie telemetry on|off|status\n"

func TelemetryCommand(c *clienv.Env, args []string) int {
	if len(args) != 1 {
		fmt.Fprint(c.Err, telemetryUsage)
		return 2
	}
	store := report.NewTelemetryStore(c.Dir)
	switch args[0] {
	case "on", "off":
		if err := store.SetEnabled(args[0] == "on"); err != nil {
			fmt.Fprintln(c.Err, "walkie telemetry:", err)
			return 1
		}
		fmt.Fprintln(c.Out, "telemetry: "+args[0])
		return 0
	case "status":
		return telemetryStatus(c, store)
	}
	fmt.Fprint(c.Err, telemetryUsage)
	return 2
}

// telemetryStatus prints exactly what would leave this machine, so nobody has to trust a summary.
func telemetryStatus(c *clienv.Env, store *report.TelemetryStore) int {
	on, source := store.Mode()
	state := "off (" + source + ")"
	if on {
		state = "on (" + source + ")"
	}
	fmt.Fprintln(c.Out, "telemetry: "+state)
	daemon := "unknown"
	if resp, err := c.Ask(wire.Request{Cmd: "status"}); err == nil && resp.Parts["telemetry"] != "" {
		daemon = resp.Parts["telemetry"]
	}
	fmt.Fprintln(c.Out, "daemon: "+daemon)
	if !on {
		return 0
	}
	if r, ok := store.Today(); ok {
		data, _ := json.Marshal(r)
		fmt.Fprintln(c.Out, "today (not finished): "+string(data))
	}
	reports, _ := store.Pending()
	for _, r := range reports {
		data, _ := json.Marshal(r)
		fmt.Fprintln(c.Out, "unsent: "+string(data))
	}
	return 0
}
