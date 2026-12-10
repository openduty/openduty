package agentpb

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"
)

var update = flag.Bool("update-proto-golden", false, "rewrite proto/agent/v1/schema.golden.json from the current descriptor")

const goldenPath = "../../proto/agent/v1/schema.golden.json"

// schema maps "Message.field" -> "number:kind:cardinality", plus "service/Method" entries.
func schema() map[string]string {
	out := map[string]string{}
	fd := File_agent_v1_agent_proto
	msgs := fd.Messages()
	for i := 0; i < msgs.Len(); i++ {
		m := msgs.Get(i)
		fs := m.Fields()
		for j := 0; j < fs.Len(); j++ {
			f := fs.Get(j)
			t := f.Kind().String()
			if f.Message() != nil {
				t = string(f.Message().FullName())
			}
			out[fmt.Sprintf("%s.%s", m.Name(), f.Name())] = fmt.Sprintf("%d:%s:%s", f.Number(), t, f.Cardinality())
		}
	}
	svcs := fd.Services()
	for i := 0; i < svcs.Len(); i++ {
		ms := svcs.Get(i).Methods()
		for j := 0; j < ms.Len(); j++ {
			m := ms.Get(j)
			out[fmt.Sprintf("rpc %s/%s", svcs.Get(i).Name(), m.Name())] = fmt.Sprintf("%s>%s:%v:%v", m.Input().Name(), m.Output().Name(), m.IsStreamingClient(), m.IsStreamingServer())
		}
	}
	return out
}

// TestProtocolIsAdditiveOnly fails if a field or RPC that was ever shipped is
// removed, renumbered or retyped. New fields and messages are fine. Agents up
// to two minor versions old must keep working, so the wire contract can only grow.
func TestProtocolIsAdditiveOnly(t *testing.T) {
	cur := schema()
	if *update {
		b, _ := json.MarshalIndent(cur, "", "  ")
		if err := os.WriteFile(goldenPath, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("missing golden schema (run with -update-proto-golden once): %v", err)
	}
	var golden map[string]string
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for k := range golden {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		got, ok := cur[k]
		if !ok {
			t.Errorf("%s was removed: the protocol is additive-only (reserve the number and deprecate instead)", k)
		} else if got != golden[k] {
			t.Errorf("%s changed from %s to %s: renumbering or retyping breaks older agents", k, golden[k], got)
		}
	}
}

var _ = protoreflect.FullName("")
