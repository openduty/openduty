package core

import "testing"

func FuzzParseRoles(f *testing.F) {
	for _, s := range []string{"", "owner", "owner,admin", ",,", "OWNER", "nope", " owner , viewer "} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) { _, _ = ParseRoles(s) })
}
