package chatgroups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.mau.fi/whatsmeow"

	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/whatsapp"
	"walkie/internal/workspaces"
)

// SetCommunityIcon uploads one picture. The picture word "gray" is the dimmed one: the record
// files keep that word. A picture is only looks, so a failure is logged and
// handed back for the caller to decide whether to try again.
func SetCommunityIcon(ctx context.Context, wa whatsapp.Service, ws workspaces.Workspace, picture string) error {
	paint := CommunityPicture
	if picture == "gray" {
		paint = IdleCommunityPicture
	}
	data, err := paint(ws.Name)
	if err == nil {
		ctx, cancel := context.WithTimeout(ctx, talkingTimeout)
		_, err = wa.SetGroupPhoto(ctx, ws.Community, data)
		cancel()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "walkie: community %s kept its icon: %v\n", ws.Community, err)
	}
	return err
}

// CommunityIcon is what walkie last put on one community, and since when nobody listened.
type CommunityIcon struct {
	Community string `json:"community,omitempty"`
	Picture   string `json:"picture,omitempty"`
	IdleSince int64  `json:"idle_since,omitempty"`
	// Refused is the picture WhatsApp said no to for this community, as it does for a
	// community the user deleted. The sweep does not send that picture again.
	Refused string `json:"refused,omitempty"`
	// Look is the look of the pictures this record was written under. A record of another
	// look says nothing about what the phone shows now, so the sweep paints again.
	Look string `json:"look,omitempty"`
}

// IconLook names the current look of the community and session group pictures. It is the
// harness icon version, so one number moves both.
const IconLook = harnessrt.HarnessIconVersion

// ReadCommunityIcon gives the zero record for a missing or broken file. The next sweep then
// uploads the picture again, which only costs one upload.
func ReadCommunityIcon(state, id string) CommunityIcon {
	var ic CommunityIcon
	data, err := os.ReadFile(whatsapp.CommunityIconPath(state, id))
	if err == nil {
		json.Unmarshal(data, &ic)
	}
	return ic
}

// SaveCommunityIcon writes the record under the current look, since every picture walkie sets
// now has that look.
func SaveCommunityIcon(state, id string, ic CommunityIcon) error {
	ic.Look = IconLook
	data, err := json.Marshal(ic)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(state, whatsapp.CommunityIconDir), 0700); err != nil {
		return err
	}
	return statedir.WriteTemp(whatsapp.CommunityIconPath(state, id), data, false)
}

// RefusedPicture says whether WhatsApp itself said no to a picture upload. A community the
// user deleted on the phone answers 401. 403 and 404 are WhatsApp saying no as well, so they
// count too. A timeout or a lost connection is not a refusal and may work on the next sweep.
func RefusedPicture(err error) bool {
	var iq *whatsmeow.IQError
	return errors.As(err, &iq) && (iq.Code == 401 || iq.Code == 403 || iq.Code == 404)
}

// GrayCommunities turns the colour communities gray until ctx runs out.
func GrayCommunities(ctx context.Context, wa whatsapp.Service, dir string) {
	entries, err := os.ReadDir(filepath.Join(dir, workspaces.DirName))
	if err != nil {
		return
	}
	skipped := 0
	defer func() {
		if skipped > 0 {
			fmt.Fprintf(os.Stderr, "walkie: daemon off ran out of time, %d communities kept their colour icon\n", skipped)
		}
	}()
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		ic := ReadCommunityIcon(dir, id)
		if ctx.Err() != nil {
			if ic.Picture == "color" {
				skipped++
			}
			continue
		}
		ws, err := workspaces.LoadIn(dir, id)
		if err != nil || ic.Picture != "color" || ws.Community == "" || ic.Community != ws.Community {
			continue
		}
		switch err := SetCommunityIcon(ctx, wa, ws, "gray"); {
		case err == nil:
			ic.Picture = "gray"
		case RefusedPicture(err):
			continue
		default:
			// The gray may still land on the phone after the time ran out, so the next daemon
			// must not trust the colour.
			ic.Picture = ""
		}
		if err := SaveCommunityIcon(dir, id, ic); err != nil {
			fmt.Fprintf(os.Stderr, "walkie: community %s icon state not saved: %v\n", ws.Community, err)
		}
	}
}
