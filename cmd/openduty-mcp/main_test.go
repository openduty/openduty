package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestShimForwardsEachLineWithTheTokenAndWritesTheAnswers(t *testing.T) {
	var gotAuth, gotOrg []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		gotOrg = append(gotOrg, r.Header.Get("X-OpenDuty-Org"))
		if r.URL.Path != "/mcp" {
			t.Errorf("path %s", r.URL.Path)
		}
		b := new(bytes.Buffer)
		b.ReadFrom(r.Body)
		if strings.Contains(b.String(), "notifications/") {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if strings.Contains(b.String(), `"id":9`) {
			http.Error(w, `{"error":"invalid token"}`, http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}` + "\n"))
	}))
	defer srv.Close()
	in := `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n\n" + `{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" + `{"jsonrpc":"2.0","id":9,"method":"ping"}` + "\n"
	var out, errOut bytes.Buffer
	if err := run(strings.NewReader(in), &out, &errOut, srv.URL, "odagt_x", "org-1"); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"result"`) || !strings.Contains(lines[1], `"id":9`) || !strings.Contains(lines[1], "401") {
		t.Fatalf("%q", out.String())
	}
	if len(gotAuth) != 3 || gotAuth[0] != "Bearer odagt_x" || gotOrg[0] != "org-1" {
		t.Fatalf("%v %v", gotAuth, gotOrg)
	}
	if !strings.Contains(errOut.String(), "401") {
		t.Fatalf("%q", errOut.String())
	}
}

func TestShimAnswersARequestItCannotDeliver(t *testing.T) {
	var out, errOut bytes.Buffer
	in := `{"jsonrpc":"2.0","id":"abc","method":"ping"}` + "\n" + `{"jsonrpc":"2.0","method":"notifications/x"}` + "\n"
	if err := run(strings.NewReader(in), &out, &errOut, "http://127.0.0.1:1", "t", ""); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out.String(), "\n"); n != 1 || !strings.Contains(out.String(), `"id":"abc"`) || !strings.Contains(out.String(), "could not reach") {
		t.Fatalf("%q", out.String())
	}
}
