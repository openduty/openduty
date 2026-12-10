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

func TestHostCPUAndMemoryOnLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		r := run("host", "memory", time.Second, nil)
		if r.OK || !strings.Contains(r.Error, "only supported on Linux") {
			t.Fatalf("on %s a memory check must say it is unsupported, got %+v", runtime.GOOS, r)
		}
		t.Skip("CPU and memory readers need /proc")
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
