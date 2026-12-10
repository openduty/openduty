package agent

import "testing"

func TestUniformPrefixNeverMixesOfflineAndLiveResults(t *testing.T) {
	off, live := Entry{Offline: true}, Entry{Offline: false}
	cases := []struct {
		in   []Entry
		want int
	}{
		{nil, 0},
		{[]Entry{off, off, off}, 3},
		{[]Entry{off, off, live, live}, 2},
		{[]Entry{live, off, off}, 1},
		{[]Entry{live, live}, 2},
	}
	for i, c := range cases {
		if got := len(uniformPrefix(c.in)); got != c.want {
			t.Errorf("case %d: got %d want %d", i, got, c.want)
		}
	}
}

func TestBufferKeepsOrderAcrossAckAndReload(t *testing.T) {
	dir := t.TempDir()
	b, _ := OpenBuffer(dir, 100)
	for i := 0; i < 5; i++ {
		b.Add(Entry{CheckID: "c", TSMillis: int64(i)})
	}
	es, _ := b.Peek(3)
	if len(es) != 3 || es[0].TSMillis != 0 {
		t.Fatal("peek")
	}
	// Peeking removes nothing: a lost connection loses nothing.
	if b.Len() != 5 {
		t.Fatal("peek consumed entries")
	}
	b.Ack(3, false)
	b2, _ := OpenBuffer(dir, 100)
	es, _ = b2.Peek(10)
	if len(es) != 2 || es[0].TSMillis != 3 {
		t.Fatalf("reload after ack: %+v", es)
	}
}
