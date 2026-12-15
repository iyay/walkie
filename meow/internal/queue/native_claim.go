package queue

import (
	"errors"
	"fmt"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
)

// LaunchControl hands the launch item to the claim's source session, the way a peer item
// arrives: it marks nothing seen and wakes no pause.
func (q *Queues) LaunchControl(dir string, p chatgroups.PendingGroup, text string) error {
	if p.Native == nil {
		return errors.New("this group has no native launch")
	}
	return q.AppendPeer(dir, delivery.Routed{N: p.Native.Source, Kind: harnessrt.KindLaunch, ID: fmt.Sprintf("launch-%d", time.Now().UnixNano()), Time: time.Now().Unix(), Text: text})
}
