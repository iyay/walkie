package platform

import (
	"net"
	"os"
)

// ListenSocket opens the socket readable by this user only.
func ListenSocket(path string) (net.Listener, error) {
	os.Remove(path)
	old := SyscallUmask(0o177)
	ln, err := net.Listen("unix", path)
	SyscallUmask(old)
	if err != nil {
		return nil, err
	}
	return ln, os.Chmod(path, 0600)
}
