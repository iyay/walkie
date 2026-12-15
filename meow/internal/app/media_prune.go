package app

import (
	"fmt"
	"os"
	"time"

	"walkie/internal/upkeep"
)

// runPrune prunes received files on every tick until the daemon stops. A failed prune is only
// reported: it must never stop the daemon.
func (s *server) runPrune(tick <-chan time.Time) {
	for {
		select {
		case <-s.quit:
			return
		case now := <-tick:
			// The inbox is rewritten here, so no inbound write may land in between.
			s.mu.Lock()
			err := upkeep.PruneReceived(s.dir, now)
			s.mu.Unlock()
			if err != nil {
				fmt.Fprintln(os.Stderr, "walkie: prune received:", err)
			}
		}
	}
}
