package cmdline

import (
	"io"
	"os"

	"walkie/internal/installer"
)

// ErrorLine is the last error walkie install writes to stderr. On a terminal it is red with
// a mark, like the wizard's warnings; anywhere else it stays plain so a script reads the same.
func ErrorLine(color bool, text string) string {
	if !color {
		return text
	}
	return "\x1b[" + installer.SgrRed + "m▲ " + text + "\x1b[0m"
}

// IsScreen says whether out is a terminal that can take a clear. A dumb terminal cannot.
func IsScreen(out io.Writer, term string) bool {
	f, ok := out.(*os.File)
	if !ok || term == "dumb" {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
