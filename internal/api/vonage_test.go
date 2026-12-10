package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/notify"
	"github.com/openduty/openduty/internal/timerq"
	"github.com/openduty/openduty/internal/vonage"
)

const vSecret = "vonage-signature-secret"

// vonageMock records what core sends to the (mock) Vonage SMS and Voice APIs.
type vonageMock struct {
	mu    sync.Mutex
	sms   []url.Values
	calls []map[string]any
	auth  []string
}

func (m *vonageMock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	m.mu.Lock()
	defer m.mu.Unlock()
	switch r.URL.Path {
	case "/sms/json":
		v, _ := url.ParseQuery(string(b))
		m.sms = append(m.sms, v)
		w.Write([]byte(`{"message-count":"1","messages":[{"to":"15550001","message-id":"VM-1","status":"0"}]}`))
	case "/v1/calls":
		var j map[string]any
		json.Unmarshal(b, &j)
		m.calls = append(m.calls, j)
		m.auth = append(m.auth, r.Header.Get("Authorization"))
		w.WriteHeader(201)
		w.Write([]byte(`{"uuid":"call-1","status":"started"}`))
	default:
		w.WriteHeader(404)
	}
}

func (e *env) deliverVonage(prov *httptest.Server) {
	e.t.Helper()
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	cfg := notify.Config{BaseURL: e.s.BaseURL, Signer: e.s.Signer}
	api := notify.VonageAPI{Cfg: cfg, Key: "vkey", Secret: "vsecret", From: "+15559990000", AppID: "app-1", PrivateKey: key, SMSBase: prov.URL, VoiceBase: prov.URL}
	tw := &timerq.Worker{ID: "t", Store: e.store, ClaimPool: e.claim, Handlers: e.s.Engine.Handlers()}
	e.drain(tw)
	nw := &notify.Worker{ID: "n", Store: e.store, ClaimPool: e.claim, Cfg: cfg,
		Notifiers: map[string]notify.Notifier{"sms": notify.VonageSMS{API: api}, "voice": notify.VonageVoice{API: api}}}
	for i := 0; i < 5; i++ {
		if n, err := nw.RunOnce(context.Background()); err != nil {
			e.t.Fatal(err)
		} else if n == 0 {
			break
		}
	}
}

// vonageSMS posts an inbound SMS the way Vonage does, signed with method.
func (e *env) vonageSMS(from, text, method string, mut func(url.Values), as string) int {
	e.t.Helper()
	p := url.Values{"msisdn": {from}, "to": {"15559990000"}, "text": {text}, "messageId": {"m-" + uniq("x")},
		"timestamp": {strconv.FormatInt(time.Now().Unix(), 10)}, "nonce": {"n1"}, "type": {"text"}}
	if mut != nil {
		mut(p)
	}
	if method != "none" {
		sig, _ := vonage.SMSSignature(vSecret, method, p)
		p.Set("sig", sig)
	}
	var req *http.Request
	switch as {
	case "json":
		m := map[string]any{}
		for k := range p {
			m[k] = p.Get(k)
		}
		m["timestamp"], _ = strconv.ParseInt(p.Get("timestamp"), 10, 64) // Vonage sends numbers as numbers
		b, _ := json.Marshal(m)
		req, _ = http.NewRequest("POST", e.srv.URL+"/webhooks/vonage/sms", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
	case "get":
		req, _ = http.NewRequest("GET", e.srv.URL+"/webhooks/vonage/sms?"+p.Encode(), nil)
	default:
		req, _ = http.NewRequest("POST", e.srv.URL+"/webhooks/vonage/sms", strings.NewReader(p.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func vonageJWT(secret string, iat time.Time) string {
	b := func(x []byte) string { return base64.RawURLEncoding.EncodeToString(x) }
	h := b([]byte(`{"alg":"HS256","typ":"JWT"}`))
	c, _ := json.Marshal(map[string]any{"iat": iat.Unix(), "jti": "j", "iss": "Vonage", "api_key": "vkey"})
	signing := h + "." + b(c)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(signing))
	return signing + "." + b(m.Sum(nil))
}

func TestVonageSMSDeliveryAndSignedReplyAcknowledges(t *testing.T) {
	e := newEnv(t)
	e.s.VonageSignatureSecret, e.s.VonageSignatureMethod = vSecret, "sha256"
	pm := &vonageMock{}
	prov := httptest.NewServer(pm)
	defer prov.Close()
	e.enqueue(trigger(e.svcTok, "v-sms"), 202)
	e.deliverVonage(prov)

	if len(pm.sms) != 1 {
		t.Fatalf("sms calls: %d", len(pm.sms))
	}
	id := e.openIncidents()[0].ID
	code := e.s.Signer.SMSCode(id)
	sent := pm.sms[0]
	if sent.Get("api_key") != "vkey" || sent.Get("api_secret") != "vsecret" || sent.Get("to") != "15550001" || sent.Get("from") != "15559990000" ||
		!strings.Contains(sent.Get("text"), "ACK "+code) {
		t.Fatalf("sms: %v", sent)
	}

	// Nothing unauthenticated, wrongly signed, stale or unsigned does anything.
	for name, c := range map[string]int{
		"unsigned":     e.vonageSMS("15550001", "ACK "+code, "none", nil, "form"),
		"wrong method": e.vonageSMS("15550001", "ACK "+code, "sha512", nil, "form"),
		"stale":        e.vonageSMS("15550001", "ACK "+code, "sha256", func(p url.Values) { p.Set("timestamp", strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10)) }, "form"),
		"no timestamp": e.vonageSMS("15550001", "ACK "+code, "sha256", func(p url.Values) { p.Del("timestamp") }, "form"),
	} {
		if c != 403 {
			t.Fatalf("%s: %d", name, c)
		}
	}
	if st := e.incidentState(id); st != "triggered" {
		t.Fatalf("a refused webhook acted: %s", st)
	}
	// Signed but not a command, from a stranger, or with the wrong code: accepted (200) and ignored.
	for _, c := range []struct{ from, text string }{{"15550001", "please ack the thing"}, {"15557776666", "ACK " + code}, {"15550001", "ACK ZZZZ"}} {
		if got := e.vonageSMS(c.from, c.text, "sha256", nil, "form"); got != 200 {
			t.Fatalf("%v: %d", c, got)
		}
		if st := e.incidentState(id); st != "triggered" {
			t.Fatalf("%v acted: %s", c, st)
		}
	}
	// The same message acknowledges whichever way Vonage was told to deliver it.
	if c := e.vonageSMS("15550001", "ACK "+code, "sha256", nil, "json"); c != 200 {
		t.Fatalf("json: %d", c)
	}
	if st := e.incidentState(id); st != "acknowledged" {
		t.Fatalf("state %s", st)
	}
	raw := e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, nil)
	if !strings.Contains(string(raw), "sms:…0001") || strings.Contains(string(raw), "15550001") {
		t.Fatalf("actor/mask: %s", raw)
	}
}

func TestVonageSMSAllSignatureMethodsAndGetDelivery(t *testing.T) {
	for _, m := range []string{"md5hash", "md5", "sha1", "sha256", "sha512"} {
		e := newEnv(t)
		e.s.VonageSignatureSecret, e.s.VonageSignatureMethod = vSecret, m
		e.enqueue(trigger(e.svcTok, "v-"+m), 202)
		e.deliverVonage(httptest.NewServer(&vonageMock{}))
		id := e.openIncidents()[0].ID
		as := "form"
		if m == "md5" {
			as = "get"
		}
		if c := e.vonageSMS("15550001", "ack", m, nil, as); c != 200 || e.incidentState(id) != "acknowledged" {
			t.Fatalf("%s: %d %s", m, c, e.incidentState(id))
		}
	}
}

func TestVonageCodelessReplyIsIgnoredWhenAmbiguous(t *testing.T) {
	e := newEnv(t)
	e.s.VonageSignatureSecret, e.s.VonageSignatureMethod = vSecret, "sha256"
	e.enqueue(trigger(e.svcTok, "one"), 202)
	e.enqueue(trigger(e.svcTok, "two"), 202)
	e.deliverVonage(httptest.NewServer(&vonageMock{}))
	e.vonageSMS("15550001", "ack", "sha256", nil, "form")
	// openIncidents lists only still-triggered incidents, so an acknowledged one would drop out of it.
	if n := len(e.openIncidents()); n != 2 {
		t.Fatalf("an ambiguous reply acted: %d of 2 incidents are still triggered", n)
	}
}

func TestVonageVoiceCallAndSignedKeypress(t *testing.T) {
	e := newEnv(t)
	e.s.VonageSignatureSecret = vSecret
	var vm struct{ ID string }
	e.call("POST", "/api/v1/me/contact-methods", e.token, map[string]any{"kind": "voice", "address": "+15550002"}, 201, &vm)
	e.call("POST", "/api/v1/me/notification-rules", e.token, map[string]any{"contact_method_id": vm.ID, "delay_seconds": 0}, 201, nil)
	pm := &vonageMock{}
	prov := httptest.NewServer(pm)
	defer prov.Close()
	e.enqueue(trigger(e.svcTok, "v-voice"), 202)
	e.deliverVonage(prov)

	if len(pm.calls) != 1 || !strings.HasPrefix(pm.auth[0], "Bearer ey") {
		t.Fatalf("calls: %v %v", pm.calls, pm.auth)
	}
	call := pm.calls[0]
	nc := call["ncco"].([]any)
	talk, input := nc[0].(map[string]any), nc[1].(map[string]any)
	if !strings.Contains(talk["text"].(string), "Press 1 to acknowledge") || input["action"] != "input" {
		t.Fatalf("ncco: %v", nc)
	}
	if call["to"].([]any)[0].(map[string]any)["number"] != "15550002" {
		t.Fatalf("to: %v", call["to"])
	}
	eventURL := input["eventUrl"].([]any)[0].(string)
	path := strings.TrimPrefix(eventURL, e.s.BaseURL)
	id := e.openIncidents()[0].ID

	press := func(auth, digits string) (int, string) {
		body, _ := json.Marshal(map[string]any{"dtmf": map[string]any{"digits": digits, "timed_out": false}, "to": "15550002", "uuid": "call-1"})
		req, _ := http.NewRequest("POST", e.srv.URL+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	good := vonageJWT(vSecret, time.Now())
	if c, _ := press("", "1"); c != 403 {
		t.Fatalf("no token: %d", c)
	}
	if c, _ := press(vonageJWT("someone-elses-secret", time.Now()), "1"); c != 403 {
		t.Fatalf("wrong secret: %d", c)
	}
	if c, _ := press(vonageJWT(vSecret, time.Now().Add(-time.Hour)), "1"); c != 403 {
		t.Fatalf("stale token: %d", c)
	}
	if st := e.incidentState(id); st != "triggered" {
		t.Fatalf("a refused keypress acted: %s", st)
	}
	if _, b := press(good, "9"); !strings.Contains(b, "not one of the options") || e.incidentState(id) != "triggered" {
		t.Fatalf("bad digit: %s", b)
	}
	if _, b := press(good, ""); !strings.Contains(b, "not one of the options") {
		t.Fatalf("timeout/no digit: %s", b)
	}
	// A tampered action token in the event URL is rejected even with a valid Vonage JWT.
	bad := strings.Replace(path, "a=", "a=x", 1)
	req, _ := http.NewRequest("POST", e.srv.URL+bad, strings.NewReader(`{"dtmf":{"digits":"1"},"to":"15550002"}`))
	req.Header.Set("Authorization", "Bearer "+good)
	resp, _ := http.DefaultClient.Do(req)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), "no longer valid") || e.incidentState(id) != "triggered" {
		t.Fatalf("tampered token: %s", b)
	}
	c, body := press(good, "1")
	if c != 200 || !strings.Contains(body, `"action":"talk"`) || !strings.Contains(body, "Acknowledged") {
		t.Fatalf("keypress: %d %s", c, body)
	}
	if st := e.incidentState(id); st != "acknowledged" {
		t.Fatalf("state %s", st)
	}
	raw := e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, nil)
	if !strings.Contains(string(raw), "voice:…0002") || strings.Contains(string(raw), "15550002") {
		t.Fatalf("actor/mask: %s", raw)
	}
}
