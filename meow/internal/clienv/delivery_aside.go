package clienv

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// DeliveryDir is the folder of one session's delivery records. It is built from the state
// folder and the number only, never from text a user typed.
func DeliveryDir(c *Env, n int) string {
	return filepath.Join(c.Dir, "delivery", strconv.Itoa(n))
}

// RemoveDeliveryDir removes one delivery folder. A symlink goes as a link and what it points to
// stays; anything that is not a folder is left alone and named in the error.
func RemoveDeliveryDir(path string) error {
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	switch {
	case st.Mode()&os.ModeSymlink != 0:
		return os.Remove(path)
	case st.IsDir():
		return os.RemoveAll(path)
	}
	return fmt.Errorf("%s is not a folder", path)
}

// SetDeliveryAside renames delivery/<n> to a private name and returns that name, or "" when
// there is nothing to set aside. Only a session closing its own folder does this: a folder
// that was claimed by renaming no longer holds the number, so a new session may own the records.
func SetDeliveryAside(c *Env, n int, d string) string {
	if d != c.SessionDir(n) {
		return ""
	}
	aside := filepath.Join(c.Dir, "delivery", fmt.Sprintf(".gone-%d-%d", n, os.Getpid()))
	if err := os.Rename(DeliveryDir(c, n), aside); err != nil {
		if !os.IsNotExist(err) {
			fmt.Fprintf(c.Out, "session #%d: warning: cannot set its delivery records aside: %v\n", n, err)
		}
		return ""
	}
	return aside
}

// RestoreDeliveryAside puts the records back after a close that failed, so the session that
// stays keeps them.
func RestoreDeliveryAside(c *Env, n int, aside string) {
	if aside == "" {
		return
	}
	if err := os.Rename(aside, DeliveryDir(c, n)); err != nil {
		fmt.Fprintf(c.Out, "session #%d: warning: its delivery records are kept at %s: %v\n", n, aside, err)
	}
}

// DropDeliveryAside removes the records set aside, once the session folder is gone.
func DropDeliveryAside(c *Env, n int, aside string) {
	if aside == "" {
		return
	}
	if err := RemoveDeliveryDir(aside); err != nil {
		fmt.Fprintf(c.Out, "session #%d: warning: cannot remove its delivery records at %s: %v\n", n, aside, err)
	}
}
