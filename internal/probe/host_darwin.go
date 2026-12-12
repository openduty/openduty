//go:build darwin

package probe

import (
	"fmt"
	"sync"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

// macOS exposes no CPU-tick counters through sysctl; the kernel reports them through Mach's host_statistics. The agent is
// built without cgo, so the call is made through libSystem with purego (pure Go, no C toolchain).
var (
	machOnce  sync.Once
	machErr   error
	hostSelf  func() uint32
	hostStats func(host uint32, flavor int32, out *[4]uint32, count *uint32) int32
)

const hostCPULoadInfo = 3 // HOST_CPU_LOAD_INFO: user, system, idle, nice ticks

func initMach() {
	lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		machErr = fmt.Errorf("cannot load libSystem: %w", err)
		return
	}
	purego.RegisterLibFunc(&hostSelf, lib, "mach_host_self")
	purego.RegisterLibFunc(&hostStats, lib, "host_statistics")
}

func readCPUTimes() (idle, total uint64, err error) {
	machOnce.Do(initMach)
	if machErr != nil {
		return 0, 0, machErr
	}
	var ticks [4]uint32 // user, system, idle, nice
	n := uint32(len(ticks))
	if kr := hostStats(hostSelf(), hostCPULoadInfo, &ticks, &n); kr != 0 {
		return 0, 0, fmt.Errorf("host_statistics failed (kern_return_t %d)", kr)
	}
	return uint64(ticks[2]), uint64(ticks[0]) + uint64(ticks[1]) + uint64(ticks[2]) + uint64(ticks[3]), nil
}

// readMemory returns total and available bytes. "Available" is what could be handed to a program without paging:
// free, speculative and purgeable pages plus file-backed cache, so file cache does not count as used (unlike the
// "used" figure of top). It lands within a few points of Activity Monitor's "memory used" (app + wired + compressed):
// measured at 75.7% here against 73.2% by that formula.
func readMemory() (total, avail uint64, err error) {
	total, err = unix.SysctlUint64("hw.memsize")
	if err != nil {
		return 0, 0, err
	}
	page, err := unix.SysctlUint32("vm.pagesize")
	if err != nil {
		return 0, 0, err
	}
	var pages uint64
	for _, name := range []string{"vm.page_free_count", "vm.page_speculative_count", "vm.page_purgeable_count", "vm.page_pageable_external_count"} {
		n, err := sysctlCount(name)
		if err != nil {
			return 0, 0, fmt.Errorf("%s: %w", name, err)
		}
		pages += n
	}
	avail = pages * uint64(page)
	if avail > total {
		avail = total
	}
	return total, avail, nil
}

// readSwap returns total and free swap in bytes from vm.swapusage. macOS grows swap on demand, so the total is what
// exists now, not a fixed size: a quiet machine reports no swap at all.
func readSwap() (total, free uint64, err error) {
	raw, err := unix.SysctlRaw("vm.swapusage")
	if err != nil {
		return 0, 0, err
	}
	// struct xsw_usage { uint64 xsu_total, xsu_avail, xsu_used; uint32 xsu_pagesize; boolean_t xsu_encrypted; }
	if len(raw) < 24 {
		return 0, 0, fmt.Errorf("vm.swapusage is shorter than expected")
	}
	return *(*uint64)(ptr(raw[0:])), *(*uint64)(ptr(raw[8:])), nil
}

// readLoadAvg returns the 1, 5 and 15 minute load averages and the number of logical CPUs.
func readLoadAvg() (l [3]float64, cpus int, err error) {
	raw, err := unix.SysctlRaw("vm.loadavg")
	if err != nil {
		return l, 0, err
	}
	// struct loadavg { uint32 ldavg[3]; long fscale; }
	if len(raw) < 24 {
		return l, 0, fmt.Errorf("vm.loadavg is shorter than expected")
	}
	scale := float64(*(*int64)(ptr(raw[16:])))
	if scale <= 0 {
		return l, 0, fmt.Errorf("vm.loadavg has no scale")
	}
	for i := range l {
		l[i] = float64(*(*uint32)(ptr(raw[i*4:]))) / scale
	}
	n, err := unix.SysctlUint32("hw.logicalcpu")
	return l, int(n), err
}

// sysctlCount reads a counter that the kernel exports as 32 or 64 bits depending on the name and the macOS version.
func sysctlCount(name string) (uint64, error) {
	raw, err := unix.SysctlRaw(name)
	if err != nil {
		return 0, err
	}
	switch len(raw) {
	case 4:
		return uint64(*(*uint32)(ptr(raw))), nil
	case 8:
		return *(*uint64)(ptr(raw)), nil
	}
	return 0, fmt.Errorf("unexpected size %d", len(raw))
}
