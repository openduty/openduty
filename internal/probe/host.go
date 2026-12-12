package probe

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// A host check reads the agent's own machine: CPU, memory, disk or load, and
// fails when it passes a threshold. There is no metrics store: each probe is one
// reading, compared and thrown away, and the check's normal history records it.
//
// target: "cpu", "memory", "swap", "disk:/absolute/path", "inodes:/absolute/path", "load" (1 minute), "load5" or "load15".
// config: max_percent (default 90), sample_ms for cpu (default 1000); for load,
// max_per_cpu (default 1.0): the load average divided by the number of logical CPUs.
//
// Linux reads /proc; macOS reads sysctl and Mach's host_statistics (see host_darwin.go).
// Other systems support disk only. Inside a container, /proc describes the host,
// not the container's own limits.

// runHost dispatches on the target.
func runHost(ctx context.Context, s Spec) Result {
	if strings.HasPrefix(s.Target, "load") {
		return runLoad(s)
	}
	max := cfgInt(s.Config, "max_percent", 90)
	if max < 1 || max > 100 {
		max = 90
	}
	metric, arg, _ := strings.Cut(s.Target, ":")
	var pct float64
	var detail map[string]any
	var err error
	switch metric {
	case "cpu":
		sample := time.Duration(cfgInt(s.Config, "sample_ms", 1000)) * time.Millisecond
		if sample < 200*time.Millisecond || sample > 5*time.Second {
			sample = time.Second
		}
		pct, detail, err = sampleCPU(ctx, sample)
	case "memory":
		pct, detail, err = sampleMemory()
	case "swap":
		pct, detail, err = sampleSwap()
	case "disk":
		pct, detail, err = sampleDisk(arg)
	case "inodes":
		pct, detail, err = sampleInodes(arg)
	default:
		return Result{Error: fmt.Sprintf("unknown host metric %q (use cpu, memory, swap, load, load5, load15, disk:/path or inodes:/path)", s.Target)}
	}
	if err != nil {
		return Result{Error: oneLine(err.Error())}
	}
	ok, msg := evalHost(metric, arg, pct, max)
	detail["percent"] = round1(pct)
	detail["max_percent"] = max
	return Result{OK: ok, Error: msg, Detail: detail}
}

func round1(f float64) float64 { return float64(int(f*10+0.5)) / 10 }

// evalHost compares a reading with its limit. A reading exactly at the limit passes.
func evalHost(metric, path string, pct float64, max int) (ok bool, msg string) {
	if round1(pct) <= float64(max) {
		return true, ""
	}
	what := metric
	if metric == "disk" || metric == "inodes" {
		what = metric + " " + path
	}
	return false, fmt.Sprintf("%s %.1f%% used, above the %d%% limit", what, pct, max)
}

func sampleCPU(ctx context.Context, sample time.Duration) (float64, map[string]any, error) {
	idle1, total1, err := readCPUTimes()
	if err != nil {
		return 0, nil, err
	}
	select {
	case <-time.After(sample):
	case <-ctx.Done():
		return 0, nil, fmt.Errorf("timed out while sampling CPU")
	}
	idle2, total2, err := readCPUTimes()
	if err != nil {
		return 0, nil, err
	}
	pct, err := cpuPercent(idle1, total1, idle2, total2)
	return pct, map[string]any{"sample_ms": sample.Milliseconds()}, err
}

func sampleMemory() (float64, map[string]any, error) {
	total, avail, err := readMemory()
	if err != nil {
		return 0, nil, err
	}
	pct, err := memoryPercent(total, avail)
	return pct, map[string]any{"total_bytes": total, "available_bytes": avail}, err
}

// sampleSwap reports how much swap is in use. A machine with no swap configured reads 0%: there is nothing to run
// out of, and the detail says so.
func sampleSwap() (float64, map[string]any, error) {
	total, free, err := readSwap()
	if err != nil {
		return 0, nil, err
	}
	if total == 0 {
		return 0, map[string]any{"total_bytes": 0, "note": "no swap configured"}, nil
	}
	pct, err := swapPercent(total, free)
	return pct, map[string]any{"total_bytes": total, "free_bytes": free}, err
}

// sampleInodes reports the percent of a filesystem's inodes in use: a disk can be out of inodes with space to spare.
func sampleInodes(path string) (float64, map[string]any, error) {
	if path == "" || !filepath.IsAbs(path) || strings.ContainsRune(path, 0) || len(path) > 256 {
		return 0, nil, fmt.Errorf("inodes target must be inodes:/absolute/path")
	}
	total, free, err := inodeUsage(filepath.Clean(path))
	if err != nil {
		return 0, nil, err
	}
	pct, err := inodePercent(total, free)
	return pct, map[string]any{"total_inodes": total, "free_inodes": free}, err
}

// swapPercent is the share of swap in use.
func swapPercent(total, free uint64) (float64, error) {
	if total == 0 {
		return 0, fmt.Errorf("swap total is zero")
	}
	if free > total {
		free = total
	}
	return float64(total-free) / float64(total) * 100, nil
}

// inodePercent is the share of inodes in use. Some filesystems (btrfs, for one) have no fixed inode count and report
// zero: that is an error, not a pass, so the check does not quietly watch nothing.
func inodePercent(total, free uint64) (float64, error) {
	if total == 0 {
		return 0, fmt.Errorf("this filesystem does not report a fixed number of inodes")
	}
	if free > total {
		free = total
	}
	return float64(total-free) / float64(total) * 100, nil
}

func sampleDisk(path string) (float64, map[string]any, error) {
	if path == "" || !filepath.IsAbs(path) || strings.ContainsRune(path, 0) || len(path) > 256 {
		return 0, nil, fmt.Errorf("disk target must be disk:/absolute/path")
	}
	total, used, avail, err := diskUsage(filepath.Clean(path))
	if err != nil {
		return 0, nil, err
	}
	pct, err := diskPercent(used, avail)
	return pct, map[string]any{"total_bytes": total, "used_bytes": used, "available_bytes": avail}, err
}

// ---- pure parsing and arithmetic (tested on every OS) ------------------

// parseProcStat reads the aggregate "cpu" line of /proc/stat and returns the
// idle and total jiffies. Idle includes iowait; total is user through steal
// (guest time is already counted inside user).
func parseProcStat(content string) (idle, total uint64, err error) {
	for _, line := range strings.Split(content, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 || f[0] != "cpu" {
			continue
		}
		var v []uint64
		for _, x := range f[1:] {
			n, perr := strconv.ParseUint(x, 10, 64)
			if perr != nil {
				return 0, 0, fmt.Errorf("unreadable /proc/stat")
			}
			v = append(v, n)
		}
		if len(v) > 8 {
			v = v[:8]
		}
		for _, n := range v {
			total += n
		}
		idle = v[3]
		if len(v) > 4 {
			idle += v[4]
		}
		return idle, total, nil
	}
	return 0, 0, fmt.Errorf("no cpu line in /proc/stat")
}

func cpuPercent(idle1, total1, idle2, total2 uint64) (float64, error) {
	if total2 <= total1 || idle2 < idle1 {
		return 0, fmt.Errorf("CPU counters did not advance between samples")
	}
	dTotal, dIdle := float64(total2-total1), float64(idle2-idle1)
	if dIdle > dTotal {
		dIdle = dTotal
	}
	return 100 * (1 - dIdle/dTotal), nil
}

// parseMeminfo returns total and available bytes from /proc/meminfo.
func parseMeminfo(content string) (total, avail uint64, err error) {
	var haveTotal, haveAvail bool
	for _, line := range strings.Split(content, "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			continue
		}
		n, perr := strconv.ParseUint(f[0], 10, 64)
		if perr != nil {
			continue
		}
		if len(f) > 1 && strings.EqualFold(f[1], "kB") {
			n *= 1024
		}
		switch name {
		case "MemTotal":
			total, haveTotal = n, true
		case "MemAvailable":
			avail, haveAvail = n, true
		}
	}
	if !haveTotal {
		return 0, 0, fmt.Errorf("MemTotal missing from /proc/meminfo")
	}
	if !haveAvail {
		return 0, 0, fmt.Errorf("this kernel does not report MemAvailable (needs Linux 3.14 or newer)")
	}
	return total, avail, nil
}

// parseSwap reads SwapTotal and SwapFree (kB) from /proc/meminfo content and returns bytes. A kernel without swap
// support has neither line: that reads as no swap.
func parseSwap(content string) (total, free uint64, err error) {
	var haveTotal, haveFree bool
	for _, line := range strings.Split(content, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		var dst *uint64
		switch f[0] {
		case "SwapTotal:":
			dst, haveTotal = &total, true
		case "SwapFree:":
			dst, haveFree = &free, true
		default:
			continue
		}
		kb, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil {
			return 0, 0, fmt.Errorf("bad %s line in /proc/meminfo", f[0])
		}
		*dst = kb * 1024
	}
	if haveTotal != haveFree {
		return 0, 0, fmt.Errorf("/proc/meminfo has only one of SwapTotal and SwapFree")
	}
	return total, free, nil
}

func memoryPercent(total, avail uint64) (float64, error) {
	if total == 0 || avail > total {
		return 0, fmt.Errorf("memory figures are inconsistent")
	}
	return 100 * float64(total-avail) / float64(total), nil
}

// diskPercent matches df: used / (used + space available to unprivileged users),
// so the filesystem's reserved blocks do not make a full disk look 95% full.
func diskPercent(used, avail uint64) (float64, error) {
	if used+avail == 0 {
		return 0, fmt.Errorf("filesystem reports no capacity")
	}
	return 100 * float64(used) / float64(used+avail), nil
}

// runLoad reads this machine's load average and judges it.
func runLoad(s Spec) Result {
	l, cpus, err := readLoadAvg()
	if err != nil {
		if _, ok := loadIndex[s.Target]; !ok {
			return Result{Error: fmt.Sprintf("unknown host metric %q (use cpu, memory, load, load5, load15 or disk:/path)", s.Target)}
		}
		return Result{Error: oneLine(err.Error())}
	}
	return evalLoad(s.Target, s.Config, l, cpus)
}

var loadIndex = map[string]int{"load": 0, "load5": 1, "load15": 2}

// evalLoad compares one of the three averages, per logical CPU, with max_per_cpu. A load of 1.0 per CPU means every
// CPU always has something to run: the usual point where work starts to queue.
func evalLoad(target string, cfg map[string]any, l [3]float64, cpus int) Result {
	idx, known := loadIndex[target]
	if !known {
		return Result{Error: fmt.Sprintf("unknown host metric %q (use cpu, memory, load, load5, load15 or disk:/path)", target)}
	}
	max := cfgFloat(cfg, "max_per_cpu", 1.0)
	if max <= 0 || max > 1000 {
		max = 1.0
	}
	if cpus < 1 {
		cpus = 1
	}
	per := l[idx] / float64(cpus)
	detail := map[string]any{"load1": round2(l[0]), "load5": round2(l[1]), "load15": round2(l[2]), "cpus": cpus, "per_cpu": round2(per), "max_per_cpu": max}
	if round2(per) <= max {
		return Result{OK: true, Detail: detail}
	}
	return Result{Error: fmt.Sprintf("%s average %.2f on %d CPUs (%.2f per CPU), above the %.2f limit", [3]string{"1-minute", "5-minute", "15-minute"}[idx], l[idx], cpus, per, max), Detail: detail}
}

func round2(f float64) float64 { return float64(int(f*100+0.5)) / 100 }

// parseLoadAvg reads /proc/loadavg: "0.52 0.58 0.59 1/467 12345".
func parseLoadAvg(content string) (l [3]float64, err error) {
	f := strings.Fields(content)
	if len(f) < 3 {
		return l, fmt.Errorf("unreadable /proc/loadavg")
	}
	for i := 0; i < 3; i++ {
		v, perr := strconv.ParseFloat(f[i], 64)
		if perr != nil || v < 0 {
			return l, fmt.Errorf("unreadable /proc/loadavg")
		}
		l[i] = v
	}
	return l, nil
}
