package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/openduty/openduty/incidentverify"
)

func TestVerifyIncident(t *testing.T) {
	const dir = "../../incidentverify/testdata/"
	args := []string{"-trust", dir + "trust.json", "-network", "cosmos:cosmoshub-4", "-at", "1797411600", dir + "open.json"}
	var out bytes.Buffer
	var result incidentverify.Result
	if runVerifyIncident(args, &out) != 1 || json.Unmarshal(out.Bytes(), &result) != nil || result.Code != "expired" || !result.Authentic || result.Fresh {
		t.Fatal(out.String())
	}
	out.Reset()
	if runVerifyIncident(append(args, dir+"update.json"), &out) != 0 || json.Unmarshal(out.Bytes(), &result) != nil || result.Code != "ok" || !result.Fresh || result.Latest.Sequence != 2 {
		t.Fatal(out.String())
	}
}
