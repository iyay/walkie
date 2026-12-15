package whatsapp

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	waLog "go.mau.fi/whatsmeow/util/log"
)

// whatsmeowLog passes whatsmeow's warnings and errors to the daemon log.
// whatsmeow tells us why it skipped an app state recovery only through its logger,
// so without this the reason is lost. Info and debug lines are dropped so the log stays small,
// except the few about app state recovery: they show whether the phone's answer came late or
// was skipped.
type whatsmeowLog struct {
	w      io.Writer
	module string
}

func NewLog(w io.Writer, module string) waLog.Logger {
	return whatsmeowLog{w: w, module: module}
}

func (l whatsmeowLog) line(level, msg string, args ...any) {
	fmt.Fprintf(l.w, "walkie: whatsmeow %s: %s %s\n", l.module, level, fmt.Sprintf(msg, args...))
}

func (l whatsmeowLog) Warnf(msg string, args ...any)  { l.line("WARN", msg, args...) }
func (l whatsmeowLog) Errorf(msg string, args ...any) { l.line("ERROR", msg, args...) }
func (l whatsmeowLog) Infof(msg string, args ...any)  { l.recoveryLine("INFO", msg, args...) }
func (l whatsmeowLog) Debugf(msg string, args ...any) { l.recoveryLine("DEBUG", msg, args...) }

// The phrase comes from the log lines in whatsmeow appstate.go. Check them again when whatsmeow
// is upgraded, or these lines go quiet without any test failing.
func (l whatsmeowLog) recoveryLine(level, msg string, args ...any) {
	if strings.Contains(msg, "app state recovery") {
		l.line(level, msg, args...)
	}
}

func (l whatsmeowLog) Sub(module string) waLog.Logger {
	return whatsmeowLog{w: l.w, module: l.module + "/" + module}
}

// PrivateDaemonLog makes daemon.log readable by this user only. whatsmeow lines can hold a
// phone number, and the launchd agent makes the file readable by everyone. A missing file is
// fine: it is left missing.
func PrivateDaemonLog(dir string) error {
	err := os.Chmod(filepath.Join(dir, "daemon.log"), 0o600)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
