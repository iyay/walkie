package platform

import "syscall"

func SyscallUmask(mask int) int { return syscall.Umask(mask) }
