//go:build linux

package probe

import (
	"os"
	"runtime"
)

func readCPUTimes() (idle, total uint64, err error) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0, err
	}
	return parseProcStat(string(b))
}

func readMemory() (total, avail uint64, err error) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, err
	}
	return parseMeminfo(string(b))
}

// readSwap returns total and free swap in bytes.
func readSwap() (total, free uint64, err error) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, err
	}
	return parseSwap(string(b))
}

// readLoadAvg returns the 1, 5 and 15 minute load averages and the number of logical CPUs.
func readLoadAvg() (l [3]float64, cpus int, err error) {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return l, 0, err
	}
	l, err = parseLoadAvg(string(b))
	return l, runtime.NumCPU(), err
}
