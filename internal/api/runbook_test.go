package api

import (
	"strings"
	"testing"
)

func TestValidateRunbookURL(t *testing.T) {
	good := []string{"", "https://wiki.test/rb", "http://wiki.test", "https://wiki.test:8443/a/b?x=1&y=2#frag", "https://[2001:db8::1]/rb", "HTTPS://WIKI.TEST/RB"}
	for _, u := range good {
		if err := validateRunbookURL(u); err != nil {
			t.Errorf("%q should be accepted: %v", u, err)
		}
	}
	bad := map[string]string{
		"javascript:alert(1)":                            "http or https",
		"data:text/html,x":                               "http or https",
		"ftp://files.test/x":                             "http or https",
		"file:///etc/passwd":                             "http or https",
		"//wiki.test/x":                                  "http or https",
		"wiki.test/x":                                    "http or https",
		"https://":                                       "http or https",
		"https:///path":                                  "http or https",
		"https://user@wiki.test/x":                       "username or password",
		"https://user:pw@wiki.test/x":                    "username or password",
		"https://wiki.test/a b":                          "spaces",
		"https://wiki.test/\tx":                          "spaces",
		"https://wiki.test/\r\nHost: evil":               "spaces",
		"https://wiki.test/\x00":                         "spaces",
		"https://wiki.test/" + strings.Repeat("a", 2100): "2048",
	}
	for u, want := range bad {
		err := validateRunbookURL(u)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: want an error mentioning %q, got %v", u, want, err)
		}
	}
}
