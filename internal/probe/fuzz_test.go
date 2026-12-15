package probe

import "testing"

// These read /proc files; a hostile or truncated file must produce an error, not a panic or a divide by zero.
func FuzzProcParsers(f *testing.F) {
	for _, s := range []string{"", "cpu 1 2 3 4 5 6 7 8", "cpu", "MemTotal: 10 kB\nMemAvailable: 5 kB\n", "0.1 0.2 0.3 1/2 3", "x y z", "Name: a\nSwapTotal: -1 kB", "cpu 99999999999999999999 1 1 1"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		_, _, _ = parseProcStat(s)
		_, _, _ = parseMeminfo(s)
		_, _, _ = parseSwap(s)
		_, _ = parseLoadAvg(s)
	})
}
