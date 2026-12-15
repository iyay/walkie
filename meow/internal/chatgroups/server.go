package chatgroups

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/whatsapp"
)

// Keep the sent message's id so later status changes cannot create another pin.
func PinStatus(ctx context.Context, wa whatsapp.Service, d, jid, body string) daemonapi.Response {
	id, pinID := wa.NewID(), wa.NewID()
	// Save both ids before sending, so even an early echo cannot become an order.
	if err := delivery.RegisterSent(d, id, pinID); err != nil {
		return daemonapi.Fail("NOT SENT: cannot register status message: " + err.Error())
	}
	if ctx.Err() != nil {
		return daemonapi.Fail("NOT SENT: status request timed out")
	}
	if _, err := wa.SendTextID(ctx, jid, body, id); err != nil {
		// Only a send whose deadline ran out may be up already, so only that one keeps its id
		// and is never sent again. A plain refusal sent nothing, so it may be tried again.
		if ctx.Err() != nil {
			return daemonapi.Response{ID: id, Error: "status send outcome unknown: " + err.Error()}
		}
		return daemonapi.Fail("NOT SENT: status message: " + err.Error())
	}
	if err := os.WriteFile(filepath.Join(d, "status-id"), []byte(id), 0600); err != nil {
		return daemonapi.Response{ID: id, Error: "status message sent; id not saved: " + err.Error()}
	}
	if ctx.Err() != nil {
		return daemonapi.Response{ID: id, Error: "status message sent; pin not sent: request timed out"}
	}
	if err := wa.PinMessage(ctx, jid, id, pinID); err != nil {
		return daemonapi.Response{ID: id, Error: "status message sent; pin outcome unknown: " + err.Error()}
	}
	// Keep the words that went up, so a later /new can pin them again. The pin already worked,
	// so a failed save is only logged and never turns the result into a failure.
	if err := os.WriteFile(filepath.Join(d, "pin-text"), []byte(body), 0600); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: pin text not saved:", err)
	}
	return daemonapi.Response{OK: true, ID: id}
}
