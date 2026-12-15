package platform

import (
	"net"

	"golang.org/x/sys/unix"
)

// ConnPeerPID is the process on the other end of a unix socket, as the kernel reports it, or 0
// when it cannot be read. The caller cannot choose this value.
func ConnPeerPID(conn net.Conn) int {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return 0
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0
	}
	pid := 0
	raw.Control(func(fd uintptr) {
		if cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED); err == nil {
			pid = int(cred.Pid)
		}
	})
	return pid
}
