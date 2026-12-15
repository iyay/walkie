//go:build !darwin && !linux

package platform

func readProcTableOS() (map[int]procEntry, error) { return nil, errNoProcTable }

// BootTime cannot be read here, so doctor never claims a restart.
func BootTime() (int64, error) { return 0, errNoProcTable }
