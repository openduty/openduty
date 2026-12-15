package status

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestBadgeEscapesEveryCallerSuppliedValue(t *testing.T) {
	hostile := `"><script>alert(1)</script>&'`
	svg := renderBadge(hostile, hostile, "#2a7", false)
	// It must be well-formed XML with no script element and no attribute broken out of.
	dec := xml.NewDecoder(strings.NewReader(svg))
	texts := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			if err.Error() != "EOF" {
				t.Fatalf("not well-formed: %v\n%s", err, svg)
			}
			break
		}
		if se, ok := tok.(xml.StartElement); ok {
			if se.Name.Local == "script" {
				t.Fatalf("script element in %s", svg)
			}
			for _, a := range se.Attr {
				if strings.HasPrefix(a.Name.Local, "on") {
					t.Fatalf("event attribute %s", a.Name.Local)
				}
			}
		}
		if cd, ok := tok.(xml.CharData); ok && strings.Contains(string(cd), "<script>alert(1)</script>") {
			texts++ // the hostile text is shown as text
		}
	}
	if texts == 0 {
		t.Fatal("the label was dropped instead of shown as text")
	}
}

func TestBadgeStylesAndSize(t *testing.T) {
	flat := renderBadge("status", "operational", "#2a7", false)
	sq := renderBadge("status", "operational", "#2a7", true)
	if !strings.Contains(flat, `rx="3"`) || !strings.Contains(flat, "url(#s)") {
		t.Fatal(flat)
	}
	if !strings.Contains(sq, `rx="0"`) || strings.Contains(sq, "url(#s)") || strings.Contains(sq, "fill-opacity") {
		t.Fatal(sq)
	}
	if renderBadge("a", "b", "#2a7", false) == renderBadge("a much longer label", "b", "#2a7", false) {
		t.Fatal("width does not follow the text")
	}
}

func TestStatusTextAndColour(t *testing.T) {
	for s, want := range map[string][2]string{
		"operational": {"operational", "#2a7"}, "degraded": {"degraded", "#c80"},
		"major_outage": {"major outage", "#d33"}, "maintenance": {"maintenance", "#47a"}, "weird": {"operational", "#2a7"},
	} {
		if statusText(s) != want[0] || statusColor(s) != want[1] {
			t.Errorf("%s: %s %s", s, statusText(s), statusColor(s))
		}
	}
}

func TestUptimeIsTheShareOfIncidentFreeDays(t *testing.T) {
	ok := func(n int) []string {
		d := make([]string, n)
		for i := range d {
			d[i] = "operational"
		}
		return d
	}
	if v, c := uptimeValue(ok(90)); v != "100%" || c != "#2a7" {
		t.Fatal(v, c)
	}
	one := append(ok(89), "degraded")
	if v, c := uptimeValue(one); v != "98.9%" || c != "#c80" {
		t.Fatal(v, c)
	}
	many := append(ok(80), make([]string, 10)...)
	for i := 80; i < 90; i++ {
		many[i] = "major_outage"
	}
	if v, c := uptimeValue(many); v != "88.9%" || c != "#d33" {
		t.Fatal(v, c)
	}
	if v, c := uptimeValue(nil); v != "n/a" || c == "#2a7" {
		t.Fatal(v, c)
	}
}

func TestPageWideDaysCountADayClearOnlyIfEveryComponentWas(t *testing.T) {
	p := Page{Components: []Component{
		{Name: "a", Days: []string{"operational", "operational", "degraded"}},
		{Name: "b", Days: []string{"operational", "major_outage", "operational"}},
	}}
	got := allClearDays(p)
	want := []string{"operational", "major_outage", "degraded"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%v want %v", got, want)
	}
	// A component with a shorter history is aligned from today backwards and does not shorten the others' days.
	p = Page{Components: []Component{{Name: "a", Days: []string{"operational", "degraded"}}, {Name: "b", Days: []string{"major_outage"}}}}
	if g := allClearDays(p); len(g) != 1 || g[0] != "degraded" {
		t.Fatalf("%v", g)
	}
	if len(allClearDays(Page{})) != 0 {
		t.Fatal("empty page")
	}
}

func TestCleanLabel(t *testing.T) {
	if got := cleanLabel("  my\x00 api\n\x7f "); got != "my api" {
		t.Fatalf("%q", got)
	}
	if got := cleanLabel(strings.Repeat("é", 100)); len([]rune(got)) != 30 {
		t.Fatalf("%d", len([]rune(got)))
	}
	if cleanLabel("\x01\x02") != "" {
		t.Fatal("control characters survived")
	}
}

func TestAssetKind(t *testing.T) {
	for rel, want := range map[string]string{"/badge.svg": "/badge.svg", "/uptime.svg": "/uptime.svg", "/embed": "/embed", "/widget.js": "/widget.js", "/": "", "/json": "", "/badge.svg/": "", "/x/badge.svg": ""} {
		if assetKind(rel) != want {
			t.Errorf("%q -> %q", rel, assetKind(rel))
		}
	}
}
