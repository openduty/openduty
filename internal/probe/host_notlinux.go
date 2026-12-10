//go:build !linux

package probe

import "fmt"

func readCPUTimes() (idle, total uint64, err error) {
	return 0, 0, fmt.Errorf("host CPU checks are only supported on Linux agents")
}

func readMemory() (total, avail uint64, err error) {
	return 0, 0, fmt.Errorf("host memory checks are only supported on Linux agents")
}
