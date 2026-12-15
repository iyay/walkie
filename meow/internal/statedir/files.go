package statedir

import (
	"os"
	"path/filepath"
)

// WriteFile writes one state file, readable by this user only. It writes a temp file in the
// same folder and renames it over the target, so a reader sees the whole old file or the
// whole new one, never an empty file.
func WriteFile(path, data string) error {
	return WriteTemp(path, []byte(data), false)
}

// WriteTemp is the one place that writes a temp file and renames it over the target. With
// flush set, the data is on disk before the rename, for a record that must survive a crash.
func WriteTemp(path string, data []byte, flush bool) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(0600)
	}
	if err == nil && flush {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// WriteFileSynced is WriteFile with a flush to disk before the rename. The delivery and
// creation records need it to survive a crash right after.
func WriteFileSynced(path string, data []byte) error {
	return WriteTemp(path, data, true)
}

// AppendLine adds one line to a state file, keeping what is already there. It appends in
// place, so a line another writer added in the meantime is never lost.
func AppendLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	// A last line without its newline gets one first, so the new line stands alone.
	if st, err := f.Stat(); err == nil && st.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, st.Size()-1); err == nil && last[0] != '\n' {
			line = "\n" + line
		}
	}
	_, err = f.WriteString(line + "\n")
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// FileExists says whether a regular file is there.
func FileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
