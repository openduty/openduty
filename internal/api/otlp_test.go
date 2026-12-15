package api

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"testing"

	traces "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestOTLPIngest(t *testing.T) {
	e := newEnv(t)
	send := func(path, token, media, encoding string, b []byte, want int) {
		t.Helper()
		req, err := http.NewRequest("POST", e.srv.URL+path, bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", media)
		req.Header.Set("Content-Encoding", encoding)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want || resp.Header.Get("Content-Type") != media {
			t.Fatalf("%d: %s", resp.StatusCode, body)
		}
		if want == 200 && media == "application/json" && string(body) != "{}" {
			t.Fatal(string(body))
		}
	}
	const jsonType = "application/json"
	send("/v1/traces", "invalid", jsonType, "", nil, 401)
	send("/v1/traces", e.svcTok, jsonType, "", []byte("{"), 400)
	send("/v1/metrics", e.svcTok, jsonType, "", make([]byte, 1<<20+1), 413)
	span := &tracepb.Span{Status: &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}}
	batch := &traces.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{span, span}}}}}}
	data, err := proto.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	writer := gzip.NewWriter(&gz)
	writer.Write(data)
	writer.Close()
	for range 2 {
		send("/v1/traces", e.svcTok, "application/x-protobuf", "gzip", gz.Bytes(), 200)
	}
	gauge := func(value string) {
		send("/v1/metrics?metric=depth&above=10", e.svcTok, jsonType, "", []byte(`{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"depth","gauge":{"dataPoints":[{"asInt":"`+value+`"},{"asDouble":1}]}}]}]}]}`), 200)
	}
	gauge("11")
	if n := e.count("SELECT count(*) FROM incident WHERE org_id=$1 AND state='triggered'", e.org); n != 2 {
		t.Fatal(n)
	}
	gauge("10")
	if n := e.count("SELECT count(*) FROM incident WHERE org_id=$1 AND state='resolved'", e.org); n != 1 {
		t.Fatal(n)
	}
}

func TestOTLPTraceJSON(t *testing.T) {
	const id = "00112233445566778899aabbccddeeff"
	var batch traces.ExportTraceServiceRequest
	if err := protojson.Unmarshal([]byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"`+id+`","name":"private","status":{"code":2,"message":"private"}}]}]}]}`), &batch); err != nil {
		t.Fatal(err)
	}
	alert := traceAlert(&batch, true)
	if alert == nil || !bytes.Contains(alert.Payload, []byte(id)) || bytes.Contains(alert.Payload, []byte("private")) {
		t.Fatal(alert)
	}
	batch.ResourceSpans[0].ScopeSpans[0].Spans[0].Status = nil
	if traceAlert(&batch, true) != nil {
		t.Fatal("unset status triggered")
	}
}
