package chatgroups

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/whatsapp"
)

// SetSessionIcon uploads the harness icon of one session group, live or dimmed. The picture
// word "gray" is the dimmed one: the record files keep that word. A harness
// with no logo gets the W on black. A picture is only looks, so a failure is logged and
// handed back.
func SetSessionIcon(ctx context.Context, wa whatsapp.Service, sg harnessrt.SessionGroupIcon, picture string) error {
	data, ok := harnessrt.HarnessIcon(strings.TrimSpace(statedir.SessionFile(sg.Dir, "harness")), sg.Group, sg.N)
	if !ok {
		data = MakingPicture()
	}
	var err error
	if picture == "gray" {
		data, err = DimJPEG(data)
	}
	if err == nil {
		ctx, cancel := context.WithTimeout(ctx, talkingTimeout)
		_, err = wa.SetGroupPhoto(ctx, sg.Group, data)
		cancel()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "walkie: session #%d group kept its icon: %v\n", sg.N, err)
	}
	return err
}

// sessionIconFile is the small file in a session folder that holds the picture walkie last
// set on that session's group.
const sessionIconFile = "group-icon.json"

// PictureUnknown marks a session group whose last upload failed without a clear no, so
// walkie cannot tell which picture the phone shows.
const PictureUnknown = "unknown"

// SessionIcon is what walkie last put on one session group, and since when nobody listened.
// It works like CommunityIcon. An empty Picture means the icon the start set, which is colour.
type SessionIcon struct {
	Group     string `json:"group,omitempty"`
	Picture   string `json:"picture,omitempty"`
	IdleSince int64  `json:"idle_since,omitempty"`
	// Refused is the picture WhatsApp said no to for this group. The sweep does not send
	// that picture again.
	Refused string `json:"refused,omitempty"`
	// Look is the look of the icons this record was written under, as in CommunityIcon.
	Look string `json:"look,omitempty"`
}

// ReadSessionIcon gives the zero record for a missing or broken file, which means colour.
func ReadSessionIcon(d string) SessionIcon {
	var ic SessionIcon
	data, err := os.ReadFile(filepath.Join(d, sessionIconFile))
	if err == nil {
		json.Unmarshal(data, &ic)
	}
	return ic
}

// SaveSessionIcon writes the record under the current look, as SaveCommunityIcon does.
func SaveSessionIcon(d string, ic SessionIcon) error {
	ic.Look = IconLook
	data, err := json.Marshal(ic)
	if err != nil {
		return err
	}
	return statedir.WriteTemp(filepath.Join(d, sessionIconFile), data, false)
}

// GraySessionGroups turns the session groups walkie left in colour gray, for daemon off, until
// ctx runs out. Groups it has no time for are counted in the log; the next start grays them.
func GraySessionGroups(ctx context.Context, wa whatsapp.Service, dir string) {
	skipped := 0
	for _, sg := range harnessrt.PaintableSessions(dir) {
		ic := ReadSessionIcon(sg.Dir)
		if ic.Group == sg.Group && ic.Picture == "gray" {
			continue
		}
		if ctx.Err() != nil {
			skipped++
			continue
		}
		picture := "gray"
		switch err := SetSessionIcon(ctx, wa, sg, "gray"); {
		case err == nil:
		case RefusedPicture(err):
			continue
		default:
			// The gray may still land on the phone after the time ran out, so the next daemon
			// must not trust the colour.
			picture = PictureUnknown
		}
		if err := SaveSessionIcon(sg.Dir, SessionIcon{Group: sg.Group, Picture: picture}); err != nil {
			fmt.Fprintf(os.Stderr, "walkie: session #%d icon state not saved: %v\n", sg.N, err)
		}
	}
	if skipped > 0 {
		fmt.Fprintf(os.Stderr, "walkie: daemon off ran out of time, %d session groups kept their colour icon\n", skipped)
	}
}
