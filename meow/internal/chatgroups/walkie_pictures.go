package chatgroups

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"hash/fnv"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"os"
	"sync"
	"time"

	"walkie/internal/harnessrt"
	"walkie/internal/whatsapp"
)

//go:embed assets/walkie/logo.png
var logoFile []byte

// loadLogo decodes the glass W once. The file is part of the build, so an error here is a
// build mistake.
var loadLogo = sync.OnceValues(func() (image.Image, error) {
	img, err := png.Decode(bytes.NewReader(logoFile))
	if err != nil {
		return nil, fmt.Errorf("read the logo: %w", err)
	}
	return img, nil
})

// logoOn draws the glass W over one flat colour and gives a JPEG. The glass keeps the pixels
// of the logo file: only the background changes. A share below 1 dims the whole picture.
func logoOn(bg color.RGBA, share float64) ([]byte, error) {
	logo, err := loadLogo()
	if err != nil {
		return nil, err
	}
	out := image.NewRGBA(logo.Bounds())
	draw.Draw(out, out.Bounds(), &image.Uniform{C: bg}, image.Point{}, draw.Src)
	draw.Draw(out, out.Bounds(), logo, logo.Bounds().Min, draw.Over)
	if share < 1 {
		dim(out, share)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 90}); err != nil {
		return nil, fmt.Errorf("write the picture: %w", err)
	}
	return buf.Bytes(), nil
}

// freeShare is how bright the W of a free group is. It is darker than a group being made,
// so a parked group does not look like one that starts.
const freeShare = 0.4

var black = color.RGBA{A: 0xFF}

// The two pictures on black are drawn once. logoOn can only fail on a broken logo file, which
// is a build mistake: the error is dropped here and the nil picture shows it at the first set.
var (
	makingPicture = sync.OnceValue(func() []byte { data, _ := logoOn(black, 1); return data })
	freePicture   = sync.OnceValue(func() []byte { data, _ := logoOn(black, freeShare); return data })
)

// MakingPicture is the glass W on black: the picture of a group that is being made, and of a
// session group whose harness has no logo. It has no community colour, so it never looks like
// a community. The answer is nil only when the build holds a broken logo.
func MakingPicture() []byte { return makingPicture() }

// FreePicture is the glass W on black, dimmed: the picture of a free group that waits for
// its next session.
func FreePicture() []byte { return freePicture() }

// ShowCreating puts the W on black on a group that is being named Creating…, so the
// phone shows a start is under way. Any other name leaves the picture alone. A refused
// picture is logged; the start goes on.
func ShowCreating(ctx context.Context, wa whatsapp.Service, group, name string) {
	if name != CreatingName {
		return
	}
	ShowTalking(ctx, wa, group)
}

// talkingTimeout bounds one picture upload.
const talkingTimeout = 20 * time.Second

// ShowTalking puts the W on black on a group. A refused picture is logged; the start
// or take goes on. The rename before it may have used up the caller's time, so the upload
// gets time of its own.
func ShowTalking(ctx context.Context, wa whatsapp.Service, group string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), talkingTimeout)
	defer cancel()
	if _, err := wa.SetGroupPhoto(ctx, group, MakingPicture()); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: group %s kept its picture: %v\n", group, err)
	}
}

// CommunityColourIndex picks the palette colour of one workspace. A hash of the name keeps
// the pick the same on every run and every machine.
func CommunityColourIndex(name string) int {
	h := fnv.New32a()
	h.Write([]byte(name))
	return int(h.Sum32() % uint32(len(harnessrt.IconPalette)))
}

// communityPictures and idlePictures hold one picture per palette colour, each made the first
// time it is asked for. The tables are fixed when the package loads and never change after. A
// render is slow, most of all in race test runs, and many workspaces share a colour.
var (
	communityPictures = pictureTable(func(c color.RGBA) ([]byte, error) { return logoOn(c, 1) })
	idlePictures      = pictureTable(func(c color.RGBA) ([]byte, error) {
		data, err := logoOn(c, 1)
		if err != nil {
			return nil, err
		}
		return DimJPEG(data)
	})
)

// pictureTable gives one once-only maker per palette colour.
func pictureTable(render func(color.RGBA) ([]byte, error)) []func() ([]byte, error) {
	table := make([]func() ([]byte, error), len(harnessrt.IconPalette))
	for i, c := range harnessrt.IconPalette {
		table[i] = sync.OnceValues(func() ([]byte, error) { return render(c) })
	}
	return table
}

// CommunityPicture is the glass W on the colour of one workspace. Workspaces on the same colour
// get the same bytes, so a caller must not change them.
func CommunityPicture(name string) ([]byte, error) {
	return communityPictures[CommunityColourIndex(name)]()
}

// idleShare is how bright an idle picture is against the live one. Half keeps the hue, so
// an idle community or group still shows its own colour, only switched off.
const idleShare = 0.5

// IdleCommunityPicture is the community picture dimmed, so a workspace with nobody listening
// looks switched off in the Communities list. Workspaces on the same colour get the same
// bytes, so a caller must not change them.
func IdleCommunityPicture(name string) ([]byte, error) {
	return idlePictures[CommunityColourIndex(name)]()
}

// DimJPEG gives one JPEG at idleShare of its brightness. Community and session group pictures
// both use it, so a quiet community and a quiet session look switched off the same way.
func DimJPEG(data []byte) ([]byte, error) {
	src, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("read picture: %w", err)
	}
	out := image.NewRGBA(src.Bounds())
	draw.Draw(out, out.Bounds(), src, src.Bounds().Min, draw.Src)
	dim(out, idleShare)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 90}); err != nil {
		return nil, fmt.Errorf("write dimmed picture: %w", err)
	}
	return buf.Bytes(), nil
}

// dim scales every colour of a picture by share, in place.
func dim(img *image.RGBA, share float64) {
	for i := range img.Pix {
		// Every fourth byte is how solid the pixel is, which stays full.
		if i%4 != 3 {
			img.Pix[i] = uint8(float64(img.Pix[i]) * share)
		}
	}
}

// SetCommunityPicture gives a new community its coloured picture. A picture is only looks, so
// a failure is logged and the community stays as made.
func SetCommunityPicture(ctx context.Context, wa whatsapp.Service, id, name string) {
	data, err := CommunityPicture(name)
	if err == nil {
		_, err = wa.SetGroupPhoto(ctx, id, data)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "walkie: community %s kept no picture: %v\n", id, err)
	}
}
