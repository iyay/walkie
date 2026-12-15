package installer

import (
	"io"
	"os"
)

// SgrBold and SgrAccent are the two color codes of the wizard's look that code outside it uses
// too: bold for titles, and the blue accent for step numbers and choices. These are the
// terminal's own colors, so its theme decides the real shade.
const (
	SgrBold   = "1"
	SgrAccent = "1;34"
)

// WantColor says whether the wizard may print color codes to out. Only a terminal gets
// them, and a non-empty NO_COLOR turns them off, as no-color.org asks.
func WantColor(out io.Writer, noColor string) bool {
	if noColor != "" {
		return false
	}
	f, ok := out.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
