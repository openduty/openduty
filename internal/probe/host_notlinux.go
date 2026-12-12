//go:build !linux && !darwin

package probe

import "fmt"

func readCPUTimes() (idle, total uint64, err error) {
	return 0, 0, fmt.Errorf("host CPU checks are only supported on Linux and macOS agents")
}

func readMemory() (total, avail uint64, err error) {
	return 0, 0, fmt.Errorf("host memory checks are only supported on Linux and macOS agents")
}

func readSwap() (total, free uint64, err error) {
	return 0, 0, fmt.Errorf("host swap checks are only supported on Linux and macOS agents")
}

func readLoadAvg() (l [3]float64, cpus int, err error) {
	return l, 0, fmt.Errorf("host load checks are only supported on Linux and macOS agents")
}
