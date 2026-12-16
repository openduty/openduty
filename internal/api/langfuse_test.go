package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func langfuseSign(secret, body string, now time.Time) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.%s", now.Unix(), body)
	return fmt.Sprintf("t=%d,v1=%x", now.Unix(), mac.Sum(nil))
}

func TestLangfuseSignature(t *testing.T) {
	now := time.Unix(1720701136, 0)
	const body = " { \"number\" : 1 }\n"
	sig := langfuseSign("key", body, now)
	for _, tc := range []struct {
		header, raw string
		valid       bool
	}{
		{sig, body, true}, {sig, strings.TrimSpace(body), false}, {sig + ",v1=bad", body, false},
		{langfuseSign("key", body, now.Add(-301*time.Second)), body, false},
		{langfuseSign("key", body, now.Add(301*time.Second)), body, false},
		{langfuseSign("other", body, now), body, false},
	} {
		if validLangfuseSignature(tc.header, []byte("key"), []byte(tc.raw), now) != tc.valid {
			t.Errorf("signature check failed for %q %q", tc.header, tc.raw)
		}
	}
}

func TestLangfuseHook(t *testing.T) {
	e := newEnv(t)
	const path = "/api/v1/langfuse-hooks"
	secret := "lf-whsec_" + uuid.NewString()
	var hook struct{ ID string }
	config := map[string]string{"service_id": e.svc, "project_id": "proj", "secret": secret}
	e.call("POST", path, e.token, config, 201, &hook)
	list := string(e.call("GET", path, e.token, nil, 200, nil))
	if !strings.Contains(list, hook.ID) || strings.Contains(list, "secret") || strings.Contains(list, secret) {
		t.Fatal("unexpected hook list")
	}
	url := fmt.Sprintf("/api/v1/langfuse/%s/%s/proj", e.org, e.svc)
	post := func(endpoint, body, key string, code int, want string) string {
		t.Helper()
		req, err := http.NewRequest("POST", e.srv.URL+endpoint, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Langfuse-Signature", langfuseSign(key, body, time.Now()))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct {
			Status   string
			Incident string `json:"incident_id"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != code || out.Status != want {
			t.Fatalf("got %d %+v %v, want %d %s", resp.StatusCode, out, err, code, want)
		}
		return out.Incident
	}
	fixture := func(level string, sec int) string {
		return fmt.Sprintf(`{"id":"%s","timestamp":"2025-01-02T00:00:00Z","type":"monitor-alert","apiVersion":"v1","payload":{"projectId":"proj","monitorId":"latency","message":{"title":"High latency"},"severity":"%s","timestamp":"2025-01-01T00:00:%02dZ"}}`, uuid.NewString(), level, sec)
	}
	alert := fixture("ALERT", 2)
	post(url, "{", "wrong", 401, "")
	post(url, "{", secret, 400, "")
	post(strings.Replace(url, e.svc, uuid.NewString(), 1), alert, secret, 401, "")
	post(strings.Replace(url, e.org, uuid.NewString(), 1), alert, secret, 401, "")
	post(url, strings.Replace(alert, "proj\"", "wrong\"", 1), secret, 400, "")
	post(url, fixture("UNKNOWN", 1), secret, 400, "")
	id := post(url, fixture("WARNING", 1), secret, 202, "triggered")
	if id == "" || post(url, alert, secret, 202, "deduped") != id {
		t.Fatal("expected same incident")
	}
	post(url, alert, secret, 202, "ignored")
	other := strings.Replace(alert, "latency", "cost", 1)
	post(url, other, secret, 202, "triggered")
	config["project_id"] = "second"
	e.call("POST", path, e.token, config, 400, nil)
	config["secret"] = "lf-whsec_" + uuid.NewString()
	e.call("POST", path, e.token, config, 201, nil)
	secondURL := strings.TrimSuffix(url, "proj") + "second"
	post(secondURL, alert, secret, 401, "")
	post(secondURL, strings.Replace(alert, `"proj"`, `"second"`, 1), config["secret"], 202, "triggered")
	post(url, fixture("OK", 3), secret, 202, "resolved")
	post(url, alert, secret, 202, "ignored")
	post(url, fixture("ALERT", 3), secret, 202, "ignored")
	post(url, fixture("NO_DATA", 4), secret, 202, "triggered")
	post(url, fixture("OK", 3), secret, 202, "ignored")
	post(url, fixture("OK", 5), secret, 202, "resolved")
	e.call("DELETE", path+"/"+hook.ID, e.token, nil, 200, nil)
	post(url, alert, secret, 401, "")
}
