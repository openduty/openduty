package hosted

import "testing"

func FuzzParseCatalog(f *testing.F) {
	for _, s := range []string{"", "{}", "[]", `{"plans":[]}`, "free:1,pro:5", "a:b:c", ":", "\x00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) { _, _ = Parse(s) })
}
