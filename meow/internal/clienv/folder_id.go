package clienv

import (
	"os"
	"syscall"
)

// FolderID names one session folder on disk. A folder made again under the same number gets
// another one, so a waiter can tell its own session from a new one.
type FolderID struct {
	Dev, Ino uint64 `json:"-"`
}

func FolderIdentity(d string) (FolderID, bool) {
	info, err := os.Stat(d)
	if err != nil || !info.IsDir() {
		return FolderID{}, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return FolderID{}, false
	}
	return FolderID{uint64(st.Dev), uint64(st.Ino)}, true
}
