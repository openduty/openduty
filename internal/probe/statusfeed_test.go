package probe

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestVendorFeed(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	rss := func(items string) string { return "<rss><channel><title>Status</title>" + items + "</channel></rss>" }
	atom := `<feed xmlns="http://www.w3.org/2005/Atom"><title>GitHub</title><entry><title>Actions</title><content type="html">&lt;strong&gt;Resolved&lt;/strong&gt; &lt;strong&gt;Investigating&lt;/strong&gt;</content></entry><entry><title>API</title><content>&lt;strong&gt;Monitoring&lt;/strong&gt;</content></entry></feed>`
	aws := func(date string) string {
		return rss("<generator>AWS Service Health Dashboard RSS Generator</generator><item><title>Service disruption: errors</title><pubDate>" + date + "</pubDate></item>")
	}
	for _, tc := range []struct {
		body, filter string
		ok, incident bool
	}{
		{atom, "actions", true, false}, {atom, "", false, true},
		{rss(""), "", true, false},
		{rss("<item><title>Maintenance</title><description><![CDATA[<strong>Scheduled</strong>]]></description></item>"), "", true, false},
		{rss("<item><title>[Investigating] RPC</title></item>"), "rpc", false, true},
		{aws("Fri, 18 Dec 2026 01:00:00 PST"), "", false, true},
		{aws("Tue, 15 Sep 2026 03:27:10 PDT"), "", true, false},
		{rss("<item><title>unclear</title></item>"), "", false, false},
		{rss("") + "<broken", "", false, false},
		{"<feed>", "", false, false}, {"<html/>", "", false, false},
	} {
		r := parseStatusFeed([]byte(tc.body), tc.filter, now)
		if r.OK != tc.ok || (r.Detail["vendor_incident"] == true) != tc.incident {
			t.Errorf("%s %q: %+v", tc.body, tc.filter, r)
		}
	}
}

func TestVendorFeedTransport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/", 302)
			return
		}
		w.Write([]byte("<rss><channel><title>RPC</title></channel></rss>"))
	}))
	defer server.Close()
	s := Spec{Kind: "status_feed", Target: server.URL}
	if r := Run(context.Background(), s); !r.OK {
		t.Fatal(r)
	}
	s.Target += "/redirect"
	if r := Run(context.Background(), s); r.OK || r.Detail != nil {
		t.Fatal(r)
	}
	s.Target = server.URL
	s.Public = true
	if r := Run(context.Background(), s); r.OK || r.Detail != nil {
		t.Fatal(r)
	}
}
