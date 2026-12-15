package mapping

import (
	"encoding/json"
	"testing"
)

// Paths come from users and run against payloads from strangers: neither may ever panic.
func FuzzPathAndExtract(f *testing.F) {
	for _, s := range []string{"a.b", "a[0].b", "a[*]", "", "[", "]", "a..b", "a[-1]", "a['x']", "$.a", `a["b.c"]`, "a[99999999999999999999]", "...", "a[0][0][0]"} {
		f.Add(s, `{"a":{"b":"x"},"c":[1,2,{"d":null}]}`)
	}
	f.Fuzz(func(t *testing.T, path, doc string) {
		var v any
		_ = json.Unmarshal([]byte(doc), &v)
		_ = ValidatePath(path)
		_, _ = Extract(path, v)
	})
}
