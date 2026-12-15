package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/tenancy"
)

// Source types. They are part of the fingerprint, so a trigger and its later
// resolve must arrive through the same producer type.
const (
	sourceEventsV2     = "events_v2"
	sourceAPI          = "api"
	sourceAlertmanager = "alertmanager"
)

func urgencyFor(severity string) string {
	switch strings.ToLower(severity) {
	case "warning", "info":
		return "low"
	}
	return "high"
}

type enqueueEvent struct {
	RoutingKey  string `json:"routing_key"`
	EventAction string `json:"event_action"`
	DedupKey    string `json:"dedup_key"`
	Payload     struct {
		Summary       string          `json:"summary"`
		Source        string          `json:"source"`
		Severity      string          `json:"severity"`
		CustomDetails json.RawMessage `json:"custom_details"`
	} `json:"payload"`
}

func eventsErr(w http.ResponseWriter, code int, status, msg string, errs ...string) {
	writeJSON(w, code, map[string]any{"status": status, "message": msg, "errors": errs})
}

// handleEnqueue speaks the Events API v2 shape so existing integrations work
// by changing a single URL. The routing key is an OpenDuty service token.
func (s *Server) handleEnqueue(w http.ResponseWriter, r *http.Request) {
	var ev enqueueEvent
	if !s.decode(w, r, &ev) {
		return
	}
	var errs []string
	if ev.RoutingKey == "" {
		errs = append(errs, "routing_key is required")
	}
	switch ev.EventAction {
	case "trigger":
		if ev.Payload.Summary == "" {
			errs = append(errs, "payload.summary is required")
		}
		if ev.Payload.Source == "" {
			errs = append(errs, "payload.source is required")
		}
		switch strings.ToLower(ev.Payload.Severity) {
		case "critical", "error", "warning", "info":
		default:
			errs = append(errs, "payload.severity must be one of critical, error, warning, info")
		}
	case "acknowledge", "resolve":
		if ev.DedupKey == "" {
			errs = append(errs, "dedup_key is required for "+ev.EventAction)
		}
	default:
		errs = append(errs, "event_action must be one of trigger, acknowledge, resolve")
	}
	if len(errs) > 0 {
		eventsErr(w, http.StatusBadRequest, "invalid event", "Event object is invalid", errs...)
		return
	}
	org, svc, ok, err := s.resolveService(r.Context(), ev.RoutingKey)
	if err != nil {
		s.log().Error("resolve routing key", "err", err)
		eventsErr(w, http.StatusInternalServerError, "error", "internal error")
		return
	}
	if !ok {
		eventsErr(w, http.StatusBadRequest, "invalid event", "Invalid routing key")
		return
	}
	if !s.allowIngest(w, r, org, svc, 1, ev.EventAction != "trigger") {
		return
	}
	in := incident.AlertIn{Action: ev.EventAction, Source: sourceEventsV2, DedupKey: ev.DedupKey,
		Severity: strings.ToLower(ev.Payload.Severity), Summary: ev.Payload.Summary, Urgency: urgencyFor(ev.Payload.Severity),
		Payload: ev.Payload.CustomDetails}
	var res incident.Result
	err = s.Store.InTenant(r.Context(), org, "", func(tx tenancy.TenantTx) (e error) {
		res, e = s.Engine.Ingest(r.Context(), tx, svc, in)
		return
	})
	if err != nil {
		s.log().Error("ingest", "err", err)
		eventsErr(w, http.StatusInternalServerError, "error", "internal error")
		return
	}
	if res.Status == incident.StatusArchived {
		eventsErr(w, http.StatusConflict, "service archived", archivedAlertMsg)
		return
	}
	// The generated dedup_key is returned so the caller can ack/resolve later.
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "success", "message": "Event processed", "dedup_key": res.DedupKey})
}

type nativeAlert struct {
	Action   string          `json:"action"`
	DedupKey string          `json:"dedup_key"`
	Summary  string          `json:"summary"`
	Severity string          `json:"severity"`
	Urgency  string          `json:"urgency"`
	Details  json.RawMessage `json:"details"`
}

// handleNativeAlert is the richer native ingest: Authorization: Bearer <token>.
func (s *Server) handleNativeAlert(w http.ResponseWriter, r *http.Request) {
	org, svc, ok, err := s.resolveService(r.Context(), bearer(r))
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !ok {
		httpErr(w, http.StatusUnauthorized, "invalid token")
		return
	}
	var a nativeAlert
	if !s.decode(w, r, &a) {
		return
	}
	if a.Action == "" {
		a.Action = "trigger"
	}
	if a.Action == "trigger" && a.Summary == "" {
		httpErr(w, http.StatusBadRequest, "summary is required")
		return
	}
	if !s.allowIngest(w, r, org, svc, 1, a.Action == "acknowledge" || a.Action == "resolve") {
		return
	}
	urg := a.Urgency
	if urg == "" {
		urg = urgencyFor(a.Severity)
	}
	if urg != "high" && urg != "low" {
		httpErr(w, http.StatusBadRequest, "urgency must be high or low")
		return
	}
	var res incident.Result
	err = s.Store.InTenant(r.Context(), org, "", func(tx tenancy.TenantTx) (e error) {
		res, e = s.Engine.Ingest(r.Context(), tx, svc, incident.AlertIn{Action: a.Action, Source: sourceAPI, DedupKey: a.DedupKey,
			Severity: strings.ToLower(a.Severity), Summary: a.Summary, Urgency: urg, Payload: a.Details})
		return
	})
	if err != nil {
		if strings.Contains(err.Error(), "dedup_key is required") || strings.Contains(err.Error(), "unknown action") {
			httpErr(w, http.StatusBadRequest, err.Error())
			return
		}
		s.log().Error("native ingest", "err", err)
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if res.Status == incident.StatusArchived {
		httpErr(w, http.StatusConflict, archivedAlertMsg)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"status": res.Status, "dedup_key": res.DedupKey, "incident_id": res.IncidentID})
}

// archivedAlertMsg is what a sender is told when the service it posts to has been archived.
const archivedAlertMsg = "the service this alert is for is archived and takes no alerts (an alert rule may route it there): unarchive the service, or send to another one"

type amAlert struct {
	Status       string            `json:"status"`
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	Fingerprint  string            `json:"fingerprint"`
	StartsAt     time.Time         `json:"startsAt"`
	GeneratorURL string            `json:"generatorURL"`
}

type amWebhook struct {
	Alerts []amAlert `json:"alerts"`
}

func amDedupKey(a amAlert) string {
	if a.Fingerprint != "" {
		return a.Fingerprint
	}
	keys := make([]string, 0, len(a.Labels))
	for k := range a.Labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		fmt.Fprintf(h, "%d:%s=%d:%s;", len(k), k, len(a.Labels[k]), a.Labels[k])
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// handleAlertmanager accepts the Alertmanager webhook shape and fans out
// alerts[], using Alertmanager's own per-alert fingerprint as the dedup key.
func (s *Server) handleAlertmanager(w http.ResponseWriter, r *http.Request) {
	tok := bearer(r)
	if tok == "" {
		tok = r.URL.Query().Get("token")
	}
	org, svc, ok, err := s.resolveService(r.Context(), tok)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !ok {
		httpErr(w, http.StatusUnauthorized, "invalid token")
		return
	}
	var wh amWebhook
	if !s.decode(w, r, &wh) {
		return
	}
	recovery := len(wh.Alerts) > 0
	for _, a := range wh.Alerts {
		if a.Status != "resolved" {
			recovery = false
			break
		}
	}
	if !s.allowIngest(w, r, org, svc, len(wh.Alerts), recovery) {
		return
	}
	counts := map[string]int{}
	err = s.Store.InTenant(r.Context(), org, "", func(tx tenancy.TenantTx) error {
		for _, a := range wh.Alerts {
			action := "trigger"
			if a.Status == "resolved" {
				action = "resolve"
			}
			summary := a.Annotations["summary"]
			if summary == "" {
				summary = a.Annotations["description"]
			}
			if summary == "" {
				summary = a.Labels["alertname"]
			}
			details, _ := json.Marshal(map[string]any{"labels": a.Labels, "annotations": a.Annotations, "generator_url": a.GeneratorURL})
			res, err := s.Engine.Ingest(r.Context(), tx, svc, incident.AlertIn{Action: action, Source: sourceAlertmanager,
				DedupKey: amDedupKey(a), Severity: a.Labels["severity"], Summary: summary,
				Urgency: urgencyFor(a.Labels["severity"]), Payload: details})
			if err != nil {
				return err
			}
			counts[res.Status]++
		}
		return nil
	})
	if err != nil {
		s.log().Error("alertmanager ingest", "err", err)
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if len(wh.Alerts) > 0 && counts[incident.StatusArchived] == len(wh.Alerts) {
		httpErr(w, http.StatusConflict, archivedAlertMsg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "alerts": len(wh.Alerts), "results": counts})
}
