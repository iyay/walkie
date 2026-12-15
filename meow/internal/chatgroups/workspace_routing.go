package chatgroups

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"
)

// GroupPhoto sets one owned group's icon from the bundled asset of the recorded harness, or
// the W on black when that harness has none. A picture this build cannot read, or a
// refused call, is reported and changes nothing else: the group and its session stay as they
// are.
func GroupPhoto(ctx context.Context, wa whatsapp.Service, dir string, r wire.Request, set map[string]bool) daemonapi.Response {
	harness := strings.TrimSpace(r.Parts["harness"])
	if r.To == "" {
		return daemonapi.Fail("groupphoto needs the group")
	}
	// Only a group this account made for walkie takes an icon: another chat's picture is not ours.
	if !set[r.To] {
		return daemonapi.Fail("not a group walkie made")
	}
	// The session that owns the group picks the colour. A group no session holds yet has none.
	n := delivery.ReadSessions(dir, time.Now()).Group[r.To]
	data, ok := harnessrt.HarnessIcon(harness, r.To, n)
	if !ok {
		// A harness with no icon of its own still shows a walkie, not the plain default.
		data = MakingPicture()
	}
	if mime, _, _, err := wire.ReadHeader(bytes.NewReader(data)); err != nil || mime != "image/jpeg" {
		return daemonapi.Fail("the bundled icon for " + harness + " is not a JPEG")
	}
	id, err := wa.SetGroupPhoto(ctx, r.To, data)
	if err != nil {
		return daemonapi.Fail("the group kept its icon: " + brief.Line(err.Error()))
	}
	// The session notes which icon its group shows, so a later resume knows whether the group
	// still has an older one. A note that cannot be written only means one more set later.
	if n != 0 {
		if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, n), "icon"), harnessrt.HarnessIconVersion+"\n"); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: icon note:", err)
		}
	}
	return daemonapi.Response{OK: true, ID: id}
}
