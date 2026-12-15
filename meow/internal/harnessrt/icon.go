package harnessrt

import (
	"bytes"
	"embed"
	"hash/fnv"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
)

// harnessIconFiles holds the logos this build carries.
//
//go:embed assets/harness/*.png
var harnessIconFiles embed.FS

// harnessIconPaths is the logo of each harness this release names. A harness missing here
// gets the W on black: another harness's picture would claim the wrong agent.
var harnessIconPaths = map[string]string{
	"Claude Code": "assets/harness/claude.png",
	"Codex":       "assets/harness/codex.png",
	"OMP":         "assets/harness/omp.png",
	"pi":          "assets/harness/pi.png",
	"OpenCode":    "assets/harness/opencode.png",
}

// HarnessIconVersion names the current look of the group icons. A session whose icon file
// holds another version gets the icon again on its next resume.
const HarnessIconVersion = "3"

// harnessIconSide is the side of a group icon. WhatsApp refuses a smaller group picture.
const harnessIconSide = 640

// IconPalette holds the dark colours a community picture or a session group icon can get. The
// owner picked dark ones so the light glass shapes stand out on a dark phone.
var IconPalette = []color.RGBA{
	{0x1E, 0x3A, 0x5F, 0xFF}, // navy
	{0x3B, 0x2F, 0x6B, 0xFF}, // indigo
	{0x5B, 0x2A, 0x5E, 0xFF}, // plum
	{0x1F, 0x4D, 0x3A, 0xFF}, // forest
	{0x12, 0x4E, 0x5C, 0xFF}, // teal
	{0x6B, 0x26, 0x2E, 0xFF}, // maroon
	{0x4A, 0x4A, 0x1F, 0xFF}, // olive
	{0x33, 0x41, 0x55, 0xFF}, // slate
}

// HarnessColourIndex picks the palette colour of one session group. The session number picks
// it, so sessions next to each other never share a colour. A caller that knows no session
// number passes 0 and gets a steady pick from a hash of the group id.
func HarnessColourIndex(group string, n int) int {
	if n > 0 {
		return n % len(IconPalette)
	}
	h := fnv.New32a()
	h.Write([]byte(group))
	return int(h.Sum32() % uint32(len(IconPalette)))
}

// HarnessIcon returns the icon of one harness for one session group: its frosted shape in the
// middle of a square of the session's colour, as a JPEG. It is false when this build has no
// logo for the harness.
func HarnessIcon(name, group string, n int) ([]byte, bool) {
	path, ok := harnessIconPaths[name]
	if !ok {
		return nil, false
	}
	data, err := harnessIconFiles.ReadFile(path)
	if err != nil {
		return nil, false
	}
	logo, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, false
	}
	out := image.NewRGBA(image.Rect(0, 0, harnessIconSide, harnessIconSide))
	draw.Draw(out, out.Bounds(), &image.Uniform{C: IconPalette[HarnessColourIndex(group, n)]}, image.Point{}, draw.Src)
	b := logo.Bounds()
	at := image.Pt((harnessIconSide-b.Dx())/2, (harnessIconSide-b.Dy())/2)
	draw.Draw(out, image.Rectangle{Min: at, Max: at.Add(b.Size())}, logo, b.Min, draw.Over)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 90}); err != nil {
		return nil, false
	}
	return buf.Bytes(), true
}
