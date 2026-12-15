package delivery

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"walkie/internal/statedir"
)

type InboundHold struct {
	Release *HoldRelease    `json:"release,omitempty"`
	Seen    map[string]bool `json:"seen"`
	// SeenOrder lists the seen ids oldest first, so the cap keeps the newest.
	SeenOrder []string `json:"seen_order,omitempty"`
	Active    bool     `json:"active"`
	Session   int      `json:"session"`
	Pending   []Routed `json:"pending"`
}

type HoldRelease struct {
	Item  Routed `json:"item"`
	Count int    `json:"count"`
}

func HoldPath(dir string, chat string) string {
	return filepath.Join(dir, "holds", fmt.Sprintf("%x.json", sha256.Sum256([]byte(chat))))
}

// HoldSeenKeep is how many seen ids a hold keeps (user ruling 2026-11-17). Enough to stop a
// replay of recent events, and the list never grows for ever.
const HoldSeenKeep = 500

// MarkSeen records one id as seen, newest last.
func (h *InboundHold) MarkSeen(id string) {
	if h.Seen == nil {
		h.Seen = map[string]bool{}
	}
	if !h.Seen[id] {
		h.SeenOrder = append(h.SeenOrder, id)
	}
	h.Seen[id] = true
}

// capSeen keeps the newest HoldSeenKeep ids. Ids an older build saved with no order count as
// the oldest.
func (h *InboundHold) capSeen() {
	if len(h.Seen) <= HoldSeenKeep {
		return
	}
	ordered := map[string]bool{}
	for _, id := range h.SeenOrder {
		ordered[id] = true
	}
	var order []string
	for id := range h.Seen {
		if !ordered[id] {
			order = append(order, id)
		}
	}
	order = append(order, h.SeenOrder...)
	order = order[len(order)-HoldSeenKeep:]
	h.Seen = make(map[string]bool, len(order))
	for _, id := range order {
		h.Seen[id] = true
	}
	h.SeenOrder = order
}

func SaveHold(dir string, chat string, h InboundHold) error {
	h.capSeen()
	if err := os.MkdirAll(filepath.Dir(HoldPath(dir, chat)), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(h)
	if err != nil {
		return err
	}
	return statedir.WriteFileSynced(HoldPath(dir, chat), data)
}
