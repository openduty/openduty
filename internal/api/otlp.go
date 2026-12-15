package api

import (
	"compress/gzip"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/tenancy"
	metrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	traces "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	metricpb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// Each export produces at most one alert. Never persist the raw export:
// span attributes, events and resource labels can carry sensitive data.
func (s *Server) handleOTLP(w http.ResponseWriter, r *http.Request) {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" && media != "application/x-protobuf" {
		httpErr(w, 415, "expected application/json or application/x-protobuf")
		return
	}
	reply := func(code int, msg proto.Message) {
		var b []byte
		if media == "application/json" {
			b, _ = protojson.Marshal(msg)
		} else {
			b, _ = proto.Marshal(msg)
		}
		w.Header().Set("Content-Type", media)
		w.WriteHeader(code)
		_, _ = w.Write(b)
	}
	fail := func(code int, c codes.Code, msg string) { reply(code, &status.Status{Code: int32(c), Message: msg}) }
	org, svc, ok, err := s.resolveService(r.Context(), bearer(r))
	if err != nil {
		fail(503, codes.Unavailable, "token lookup failed")
		return
	}
	if !ok {
		fail(401, codes.Unauthenticated, "invalid token")
		return
	}
	var reader io.Reader = http.MaxBytesReader(w, r.Body, s.maxBody())
	switch strings.ToLower(r.Header.Get("Content-Encoding")) {
	case "", "identity":
	case "gzip":
		gz, err := gzip.NewReader(reader)
		if err != nil {
			fail(400, codes.InvalidArgument, "invalid gzip")
			return
		}
		defer gz.Close()
		reader = gz
	default:
		fail(415, codes.InvalidArgument, "unsupported encoding")
		return
	}
	b, err := io.ReadAll(io.LimitReader(reader, s.maxBody()+1))
	var tooLarge *http.MaxBytesError
	if int64(len(b)) > s.maxBody() || errors.As(err, &tooLarge) {
		fail(413, codes.ResourceExhausted, "export too large")
		return
	}
	if err != nil {
		fail(400, codes.InvalidArgument, "invalid body")
		return
	}
	var req, resp proto.Message
	if r.URL.Path == "/v1/traces" {
		req = &traces.ExportTraceServiceRequest{}
		resp = &traces.ExportTraceServiceResponse{}
	} else {
		req = &metrics.ExportMetricsServiceRequest{}
		resp = &metrics.ExportMetricsServiceResponse{}
	}
	if media == "application/json" {
		err = (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(b, req)
	} else {
		err = proto.Unmarshal(b, req)
	}
	if err != nil {
		fail(400, codes.InvalidArgument, "invalid OTLP export")
		return
	}
	var alert *incident.AlertIn
	switch batch := req.(type) {
	case *traces.ExportTraceServiceRequest:
		alert = traceAlert(batch, media == "application/json")
	case *metrics.ExportMetricsServiceRequest:
		name := r.URL.Query().Get("metric")
		if name == "" {
			name = "openduty.alert"
		}
		var above float64
		if v := r.URL.Query().Get("above"); v != "" {
			above, err = strconv.ParseFloat(v, 64)
		}
		if err != nil || math.IsNaN(above) || math.IsInf(above, 0) || len(name) > 255 || strings.ContainsAny(name, "\x00\r\n") {
			fail(400, codes.InvalidArgument, "invalid metric or above threshold")
			return
		}
		alert = metricAlert(batch, name, above)
	}
	wait, err := s.Store.IngestBudget(r.Context(), org, svc, 1, alert != nil && alert.Action == "resolve")
	if err != nil {
		fail(503, codes.Unavailable, "temporarily unavailable")
		return
	}
	if wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(wait))
		fail(429, codes.ResourceExhausted, "too many exports")
		return
	}
	if alert != nil {
		var result incident.Result
		err = s.Store.InTenant(r.Context(), org, "", func(tx tenancy.TenantTx) (e error) {
			result, e = s.Engine.Ingest(r.Context(), tx, svc, *alert)
			return
		})
		if err != nil {
			s.log().Error("OTLP ingest", "err", err)
			fail(503, codes.Unavailable, "ingest failed")
			return
		}
		if result.Status == incident.StatusArchived {
			fail(409, codes.FailedPrecondition, archivedAlertMsg)
			return
		}
	}
	reply(200, resp)
}

func traceAlert(batch *traces.ExportTraceServiceRequest, jsonEncoding bool) *incident.AlertIn {
	var count int
	var traceID string
	for _, rs := range batch.ResourceSpans {
		for _, ss := range rs.ScopeSpans {
			for _, span := range ss.Spans {
				if span.GetStatus().GetCode() != tracepb.Status_STATUS_CODE_ERROR {
					continue
				}
				count++
				if traceID == "" {
					id := span.TraceId
					// OTLP JSON spells trace IDs as 32 hex characters.
					// protojson reads bytes as base64, so restore that text.
					if jsonEncoding && len(id) == 24 {
						id, _ = hex.DecodeString(base64.StdEncoding.EncodeToString(id))
					}
					if len(id) == 16 {
						traceID = hex.EncodeToString(id)
					}
				}
			}
		}
	}
	if count == 0 {
		return nil
	}
	payload, _ := json.Marshal(map[string]any{"error_spans": count, "trace_id": traceID})
	return &incident.AlertIn{Source: "otlp", Action: "trigger", Severity: "error", Urgency: "high", DedupKey: "traces", Summary: fmt.Sprintf("OpenTelemetry reported %d error span(s)", count), Payload: payload}
}

func metricAlert(batch *metrics.ExportMetricsServiceRequest, name string, above float64) *incident.AlertIn {
	peak := math.Inf(-1)
	for _, rm := range batch.ResourceMetrics {
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				if m.Name != name {
					continue
				}
				for _, p := range m.GetGauge().GetDataPoints() {
					if p.Flags&uint32(metricpb.DataPointFlags_DATA_POINT_FLAGS_NO_RECORDED_VALUE_MASK) != 0 || p.Value == nil {
						continue
					}
					v := p.GetAsDouble()
					if _, ok := p.Value.(*metricpb.NumberDataPoint_AsInt); ok {
						v = float64(p.GetAsInt())
					}
					if !math.IsNaN(v) && !math.IsInf(v, 0) {
						peak = max(peak, v)
					}
				}
			}
		}
	}
	if math.IsInf(peak, -1) {
		return nil
	}
	action := "trigger"
	if peak <= above {
		action = "resolve"
	}
	payload, _ := json.Marshal(map[string]any{"metric": name, "value": peak, "above": above})
	return &incident.AlertIn{Source: "otlp", Action: action, Severity: "error", Urgency: "high", DedupKey: "gauge:" + name, Summary: fmt.Sprintf("%s measured %g (threshold %g)", name, peak, above), Payload: payload}
}
