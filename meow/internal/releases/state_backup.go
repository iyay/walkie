package releases

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// BackupFiles copies each named state file into <state>/backup-<date>-<reason>/ at the same
// place it has under the state folder, before a migration changes or removes it. A bad change
// can then be undone by hand. A file that does not exist has nothing to keep and is skipped.
// The first copy of a file is never overwritten, so a second backup in the same second keeps
// the oldest bytes. Any failure is an error, and the caller must then change nothing.
func BackupFiles(state, reason string, paths []string) (string, error) {
	dir := filepath.Join(state, "backup-"+time.Now().Format("20060102-150405")+"-"+reason)
	for _, path := range paths {
		rel, err := filepath.Rel(state, path)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("cannot back up %s: it is outside the state folder", path)
		}
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("cannot back up %s: %w", path, err)
		}
		dst := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			return "", fmt.Errorf("cannot back up %s: %w", path, err)
		}
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("cannot back up %s: %w", path, err)
		}
		_, err = f.Write(data)
		if err == nil {
			err = f.Sync()
		}
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return "", fmt.Errorf("cannot back up %s: %w", path, err)
		}
	}
	return dir, nil
}
