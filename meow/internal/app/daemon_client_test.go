package app

import (
	"testing"

	"go.mau.fi/whatsmeow/store"
)

// A message the server holds back arrives as an empty placeholder. The new whatsmeow asks the
// phone for the real message only when this flag is on, so without it a user's order is lost.
func TestDaemonClientAsksThePhoneForHeldBackMessages(t *testing.T) {
	cli := newDaemonClient(&store.Device{})
	if !cli.AutomaticMessageRerequestFromPhone {
		t.Fatalf("AutomaticMessageRerequestFromPhone = false, want true: held back messages would be dropped")
	}
}
