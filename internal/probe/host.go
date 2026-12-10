package probe

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// A host check reads the agent's own machine: CPU, memory or disk usage, and
// fails when it passes a threshold. There is no metrics store: each probe is one
// reading, compared and thrown away, and the check's normal history records it.
//
// target: "cpu", "memory" or "disk:/absolute/path".
// config: max_percent (default 90), sample_ms for cpu (default 1000).
//
// CPU and memory are read from /proc, so they are Linux-only. Disk works on
// Linux and macOS. Inside a container, /proc describes the host, not the
// container's own limits.

// runHost dispatches on the target.
func runHost(ctx context.Context, s Spec) Result {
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
	case "disk":
		pct, detail, err = sampleDisk(arg)
	default:
		return Result{Error: fmt.Sprintf("unknown host metric %q (use cpu, memory or disk:/path)", s.Target)}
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
	if metric == "disk" {
		what = "disk " + path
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
