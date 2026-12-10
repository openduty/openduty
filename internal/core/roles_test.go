package core

import "testing"

func TestParseRoles(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", "api,timer,web", false},
		{"api,web", "api,web", false},
		{" timer ", "timer", false},
		{"api,api", "api", false},
		{"bogus", "", true},
		{"api,,web", "", true},
	}
	for _, c := range cases {
		got, err := ParseRoles(c.in)
		if (err != nil) != c.wantErr {
			t.Fatalf("%q: err=%v wantErr=%v", c.in, err, c.wantErr)
		}
		if err == nil && got.String() != c.want {
			t.Fatalf("%q: got %q want %q", c.in, got, c.want)
		}
	}
}
