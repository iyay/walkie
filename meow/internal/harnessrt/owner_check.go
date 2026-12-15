package harnessrt

import (
	"encoding/json"
	"strings"
	"time"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
)

// HarnessCheckEvery is how often the daemon looks for due errors. It is far under the hold, so
// an error goes out within half a minute of being due.
const HarnessCheckEvery = 30 * time.Second

// HarnessOwnerAlive says whether the harness that owns session folder d still runs. known false
// means nobody can tell, and then alive is false too. A variable, so a test never looks at the
// processes of the machine it runs on. It reads one owner on purpose: the heavier OwnerLiveness
// scans every process, and this runs every 30 seconds for every session.
var HarnessOwnerAlive = func(d, harness string) (alive bool, known bool) {
	if harness == "Codex" {
		alive, err := ThreadWriterAlive(strings.TrimSpace(statedir.SessionFile(d, "codex-home")), strings.TrimSpace(statedir.SessionFile(d, "harness-id")))
		return alive, err == nil
	}
	var rec ownership.Record
	if json.Unmarshal([]byte(statedir.SessionFile(d, "owner")), &rec) != nil {
		return false, false
	}
	alive, why := ownership.State(rec)
	return alive, why == ""
}
