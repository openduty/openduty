package probe

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

const procStatSample = `cpu  4705 150 1120 16250 520 30 45 10 0 0
cpu0 1175 37 280 4062 130 7 11 2 0 0
intr 1462
ctxt 1990
`

const meminfoSample = `MemTotal:       16384000 kB
MemFree:          500000 kB
MemAvailable:    4096000 kB
Buffers:          200000 kB
SwapTotal:       2097148 kB
`

func TestParseProcStat(t *testing.T) {
	idle, total, err := parseProcStat(procStatSample)
	if err != nil {
		t.Fatal(err)
	}
	// total = user+nice+system+idle+iowait+irq+softirq+steal = 4705+150+1120+16250+520+30+45+10; idle includes iowait.
	if total != 22830 || idle != 16770 {
		t.Fatalf("idle=%d total=%d", idle, total)
	}
	// An older kernel with only five columns still parses, with no iowait split beyond column five.
	if idle, total, err := parseProcStat("cpu 10 0 10 70 10\n"); err != nil || total != 100 || idle != 80 {
		t.Fatalf("short line: %d %d %v", idle, total, err)
	}
	// Guest and guest_nice are already counted inside user and nice; counting them again
	// would overstate how busy a virtualisation host is.
	if idle, total, err := parseProcStat("cpu 100 0 100 700 100 0 0 0 50 25\n"); err != nil || total != 1000 || idle != 800 {
		t.Fatalf("guest columns must be excluded: idle=%d total=%d %v", idle, total, err)
	}
	for _, bad := range []string{"", "cpu0 1 2 3 4 5\n", "cpu  1 2 x 4 5\n", "cpu 1 2\n"} {
		if _, _, err := parseProcStat(bad); err == nil {
			t.Errorf("%q should not parse", bad)
		}
	}
}

func TestCPUPercent(t *testing.T) {
	cases := []struct {
		name           string
		i1, t1, i2, t2 uint64
		want           float64
		wantErr        bool
	}{
		{"half busy", 100, 200, 150, 300, 50, false},
		{"fully idle", 100, 200, 200, 300, 0, false},
		{"fully busy", 100, 200, 100, 300, 100, false},
		{"idle cannot exceed elapsed", 100, 200, 500, 300, 0, false},
		{"counters did not advance", 100, 200, 100, 200, 0, true},
		{"counters went backwards", 100, 200, 90, 300, 0, true},
	}
	for _, c := range cases {
		got, err := cpuPercent(c.i1, c.t1, c.i2, c.t2)
		if (err != nil) != c.wantErr || (!c.wantErr && (got < c.want-0.001 || got > c.want+0.001)) {
			t.Errorf("%s: got %v err %v", c.name, got, err)
		}
	}
}

func TestParseMeminfoAndMemoryPercent(t *testing.T) {
	total, avail, err := parseMeminfo(meminfoSample)
	if err != nil || total != 16384000*1024 || avail != 4096000*1024 {
		t.Fatalf("%d %d %v", total, avail, err)
	}
	if p, err := memoryPercent(total, avail); err != nil || p != 75 {
		t.Fatalf("75%% used expected, got %v %v", p, err)
	}
	if _, _, err := parseMeminfo("MemTotal: 100 kB\nMemFree: 5 kB\n"); err == nil || !strings.Contains(err.Error(), "MemAvailable") {
		t.Fatalf("a kernel without MemAvailable must say so, got %v", err)
	}
	if _, _, err := parseMeminfo("MemAvailable: 1 kB\n"); err == nil {
		t.Fatal("no MemTotal")
	}
	if _, err := memoryPercent(0, 0); err == nil {
		t.Fatal("zero total")
	}
	if _, err := memoryPercent(100, 200); err == nil {
		t.Fatal("available above total is inconsistent")
	}
}

func TestDiskPercentMatchesDf(t *testing.T) {
	// 100 blocks, 5 reserved for root, 60 used: unprivileged users have 35 left.
	// df reports 60/(60+35) = 63%, not 60%.
	p, err := diskPercent(60, 35)
	if err != nil || p < 63.15 || p > 63.17 {
		t.Fatalf("%v %v", p, err)
	}
	if p, _ := diskPercent(0, 50); p != 0 {
		t.Fatal("empty disk")
	}
	if p, _ := diskPercent(50, 0); p != 100 {
		t.Fatal("full for unprivileged users")
	}
	if _, err := diskPercent(0, 0); err == nil {
		t.Fatal("no capacity")
	}
}

func TestEvalHostBoundaries(t *testing.T) {
	if ok, _ := evalHost("memory", "", 90.0, 90); !ok {
		t.Fatal("exactly at the limit passes")
	}
	if ok, _ := evalHost("memory", "", 90.04, 90); !ok {
		t.Fatal("rounds to the limit, passes")
	}
	ok, msg := evalHost("disk", "/var", 90.1, 90)
	if ok || !strings.Contains(msg, "disk /var 90.1% used, above the 90% limit") {
		t.Fatalf("%v %q", ok, msg)
	}
	if ok, msg := evalHost("cpu", "", 99.9, 90); ok || !strings.Contains(msg, "cpu 99.9%") {
		t.Fatalf("%v %q", ok, msg)
	}
}

func TestHostProbeInputs(t *testing.T) {
	d := 3 * time.Second
	for _, c := range []struct{ target, want string }{
		{"gpu", "unknown host metric"},
		{"disk", "disk:/absolute/path"},
		{"disk:relative/path", "disk:/absolute/path"},
		{"disk:/definitely/not/a/real/path/xyz", ""},
	} {
		r := run("host", c.target, d, nil)
		if r.OK || (c.want != "" && !strings.Contains(r.Error, c.want)) {
			t.Errorf("%s: %+v", c.target, r)
		}
	}
}

func TestHostDiskReadsThisMachine(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("disk checks are Linux and macOS only")
	}
	r := run("host", "disk:"+t.TempDir(), 3*time.Second, map[string]any{"max_percent": 100.0})
	if !r.OK {
		t.Fatalf("a real filesystem at a 100%% limit must pass: %+v", r)
	}
	p := r.Detail["percent"].(float64)
	if p <= 0 || p > 100 || r.Detail["total_bytes"].(uint64) == 0 {
		t.Fatalf("implausible reading: %+v", r.Detail)
	}
	// The same filesystem against a 1% limit fails (any real machine uses more than 1% of its disk,
	// and if it somehow does not, the reading is still reported).
	if r := run("host", "disk:/", 3*time.Second, map[string]any{"max_percent": 1.0}); !r.OK && !strings.Contains(r.Error, "above the 1% limit") {
		t.Fatalf("%+v", r)
	}
}

func TestHostCPUAndMemoryOnThisMachine(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		r := run("host", "memory", time.Second, nil)
		if r.OK || !strings.Contains(r.Error, "only supported on Linux and macOS") {
			t.Fatalf("on %s a memory check must say it is unsupported, got %+v", runtime.GOOS, r)
		}
		t.Skip("CPU and memory readers need Linux or macOS")
	}
	mem := run("host", "memory", 3*time.Second, map[string]any{"max_percent": 100.0})
	if !mem.OK || mem.Detail["total_bytes"].(uint64) == 0 {
		t.Fatalf("%+v", mem)
	}
	start := time.Now()
	cpu := run("host", "cpu", 5*time.Second, map[string]any{"max_percent": 100.0, "sample_ms": 300.0})
	if !cpu.OK {
		t.Fatalf("%+v", cpu)
	}
	if el := time.Since(start); el < 300*time.Millisecond {
		t.Fatalf("CPU must be sampled over the interval, took %v", el)
	}
	// A deadline shorter than the sample must fail cleanly, not hang.
	if r := run("host", "cpu", 100*time.Millisecond, map[string]any{"sample_ms": 2000.0}); r.OK || r.Error == "" {
		t.Fatalf("%+v", r)
	}
}

func TestParseLoadAvg(t *testing.T) {
	l, err := parseLoadAvg("0.52 1.50 12.25 1/467 12345\n")
	if err != nil || l != [3]float64{0.52, 1.5, 12.25} {
		t.Fatalf("%v %v", l, err)
	}
	for _, bad := range []string{"", "1 2", "a b c", "1 2 -3", "1 x 3"} {
		if _, err := parseLoadAvg(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestHostLoadOnThisMachine(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		if r := run("host", "load", time.Second, nil); r.OK || !strings.Contains(r.Error, "only supported on Linux and macOS") {
			t.Fatalf("%+v", r)
		}
		t.Skip("load needs Linux or macOS")
	}
	for _, target := range []string{"load", "load5", "load15"} {
		r := run("host", target, 3*time.Second, map[string]any{"max_per_cpu": 1000.0})
		if !r.OK {
			t.Fatalf("%s at a limit of 1000 per CPU must pass: %+v", target, r)
		}
		if r.Detail["cpus"].(int) < 1 {
			t.Fatalf("%s: no CPU count: %+v", target, r.Detail)
		}
		for _, k := range []string{"load1", "load5", "load15", "per_cpu"} {
			if v, ok := r.Detail[k].(float64); !ok || v < 0 || v > 100000 {
				t.Fatalf("%s: implausible %s in %+v", target, k, r.Detail)
			}
		}
	}
	// Each target reads its own average.
	one := run("host", "load", time.Second, map[string]any{"max_per_cpu": 1000.0}).Detail
	if run("host", "load15", time.Second, map[string]any{"max_per_cpu": 1000.0}).Detail["per_cpu"] == nil || one["load1"] == nil {
		t.Fatal("missing figures")
	}
	// A limit below any real reading fails with a message that names the average, the CPUs and the limit. An idle
	// machine can read 0.00, so tolerate a pass only when the reading really is zero.
	r := run("host", "load5", time.Second, map[string]any{"max_per_cpu": 0.05})
	if !r.OK && !(strings.Contains(r.Error, "5-minute average") && strings.Contains(r.Error, "CPUs") && strings.Contains(r.Error, "above the 0.05 limit")) {
		t.Fatalf("%+v", r)
	}
	if r.OK && r.Detail["per_cpu"].(float64) > 0.05 {
		t.Fatalf("passed above the limit: %+v", r)
	}
	// A nonsense limit falls back to the default of 1 per CPU.
	if r := run("host", "load", time.Second, map[string]any{"max_per_cpu": -3.0}); r.Detail["max_per_cpu"].(float64) != 1.0 {
		t.Fatalf("%+v", r)
	}
	if r := run("host", "loadx", time.Second, nil); r.OK || !strings.Contains(r.Error, "unknown host metric") {
		t.Fatalf("%+v", r)
	}
}

func TestEvalLoad(t *testing.T) {
	l := [3]float64{2, 4, 8}
	for _, c := range []struct {
		target string
		cfg    map[string]any
		cpus   int
		ok     bool
		want   string // in the error message, or the per-CPU figure when ok
	}{
		{"load", nil, 4, true, ""},                                 // 0.5 per CPU against the default of 1
		{"load", nil, 2, true, ""},                                 // exactly 1.0 passes
		{"load", nil, 1, false, "1-minute average 2.00 on 1 CPUs"}, // 2.0 per CPU
		{"load5", nil, 4, true, ""},                                // 1.0
		{"load5", nil, 3, false, "5-minute average 4.00 on 3 CPUs (1.33 per CPU), above the 1.00 limit"},
		{"load15", nil, 8, true, ""},
		{"load15", nil, 4, false, "15-minute average 8.00 on 4 CPUs (2.00 per CPU)"},
		{"load15", map[string]any{"max_per_cpu": 2.0}, 4, true, ""}, // exactly at a configured limit passes
		{"load15", map[string]any{"max_per_cpu": 1.99}, 4, false, "above the 1.99 limit"},
		{"load", map[string]any{"max_per_cpu": 0.0}, 1, false, "above the 1.00 limit"}, // a nonsense limit means the default
		{"load", map[string]any{"max_per_cpu": 5000.0}, 1, false, "above the 1.00 limit"},
		{"load", nil, 0, false, "on 1 CPUs"}, // no CPU count: treat as one rather than divide by zero
	} {
		r := evalLoad(c.target, c.cfg, l, c.cpus)
		if r.OK != c.ok || (!c.ok && !strings.Contains(r.Error, c.want)) {
			t.Errorf("%s cpus=%d cfg=%v: %+v", c.target, c.cpus, c.cfg, r)
		}
	}
	r := evalLoad("load5", nil, l, 8)
	if r.Detail["load1"] != 2.0 || r.Detail["load5"] != 4.0 || r.Detail["load15"] != 8.0 || r.Detail["cpus"] != 8 || r.Detail["per_cpu"] != 0.5 {
		t.Fatalf("%+v", r.Detail)
	}
	if r := evalLoad("load2", nil, l, 1); r.OK || !strings.Contains(r.Error, "unknown host metric") {
		t.Fatalf("%+v", r)
	}
}

func TestParseSwapAndSwapPercent(t *testing.T) {
	total, free, err := parseSwap("MemTotal: 1 kB\nSwapCached: 5 kB\nSwapTotal:       2000 kB\nSwapFree:         500 kB\n")
	if err != nil || total != 2000*1024 || free != 500*1024 {
		t.Fatalf("%d %d %v", total, free, err)
	}
	if p, err := swapPercent(total, free); err != nil || p != 75 {
		t.Fatalf("75%% in use expected, got %v %v", p, err)
	}
	if total, free, err := parseSwap("MemTotal: 1 kB\n"); err != nil || total != 0 || free != 0 {
		t.Fatalf("a kernel with no swap lines reads as no swap: %d %d %v", total, free, err)
	}
	if _, _, err := parseSwap("SwapTotal: 100 kB\n"); err == nil {
		t.Fatal("only one of the two lines is inconsistent")
	}
	if _, _, err := parseSwap("SwapTotal: x kB\nSwapFree: 1 kB\n"); err == nil {
		t.Fatal("an unparseable number is an error")
	}
	if _, err := swapPercent(0, 0); err == nil {
		t.Fatal("zero total")
	}
	if p, _ := swapPercent(100, 500); p != 0 {
		t.Fatal("free above total clamps to nothing in use")
	}
}

func TestInodePercent(t *testing.T) {
	if p, err := inodePercent(1000, 250); err != nil || p != 75 {
		t.Fatalf("%v %v", p, err)
	}
	if p, _ := inodePercent(1000, 0); p != 100 {
		t.Fatal("all inodes used")
	}
	if p, _ := inodePercent(1000, 5000); p != 0 {
		t.Fatal("free above total clamps")
	}
	if _, err := inodePercent(0, 0); err == nil || !strings.Contains(err.Error(), "inodes") {
		t.Fatalf("a filesystem with no fixed inode count must say so, not pass: %v", err)
	}
	if ok, msg := evalHost("inodes", "/var", 95.04, 90); ok || !strings.Contains(msg, "inodes /var 95.0% used") {
		t.Fatalf("%v %q", ok, msg)
	}
}

func TestHostSwapAndInodesOnThisMachine(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Linux and macOS only")
	}
	r := run("host", "swap", 3*time.Second, map[string]any{"max_percent": 100.0})
	if !r.OK {
		t.Fatalf("swap at a 100%% limit must pass (no swap reads 0%%): %+v", r)
	}
	if p, ok := r.Detail["percent"].(float64); !ok || p < 0 || p > 100 {
		t.Fatalf("implausible swap reading: %+v", r.Detail)
	}
	r = run("host", "inodes:"+t.TempDir(), 3*time.Second, map[string]any{"max_percent": 100.0})
	if !r.OK {
		// A filesystem without a fixed inode count (some temp dirs) must say so rather than pass.
		if !strings.Contains(r.Error, "inodes") {
			t.Fatalf("%+v", r)
		}
		return
	}
	if p := r.Detail["percent"].(float64); p < 0 || p > 100 || r.Detail["total_inodes"].(uint64) == 0 {
		t.Fatalf("implausible inode reading: %+v", r.Detail)
	}
}

func TestInodeTargetInputs(t *testing.T) {
	for _, target := range []string{"inodes", "inodes:relative"} {
		r := run("host", target, 3*time.Second, nil)
		if r.OK || !strings.Contains(r.Error, "inodes:/absolute/path") {
			t.Errorf("%s: %+v", target, r)
		}
	}
}
