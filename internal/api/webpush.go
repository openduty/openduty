package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/webpush"
)

const maxWebPushPerUser = 10

func (s *Server) webPushRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/webpush/key", s.with(tenancy.ActionRead, s.webPushKey))
	mux.HandleFunc("POST /api/v1/me/webpush", s.with(tenancy.ActionRead, s.subscribeWebPush))
	mux.HandleFunc("POST /api/v1/me/webpush/{id}/test", s.with(tenancy.ActionRead, s.testWebPush))
	mux.HandleFunc("POST /api/v1/webpush/renew", s.renewWebPush)
}

// webPushKey tells the web app whether Web Push is on and which application server key to subscribe with.
// The key is public by design: it is what the browser checks the sender's signature against.
func (s *Server) webPushKey(_ context.Context, _ tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	if s.WebPush == nil {
		return map[string]any{"enabled": false}, http.StatusOK, nil
	}
	return map[string]any{"enabled": true, "public_key": s.WebPush.PublicKey()}, http.StatusOK, nil
}

// subscribeWebPush stores a browser's push subscription as a contact method. The body is what the
// browser's PushSubscription.toJSON() returns, plus an optional label such as "Chrome on Android".
// Subscribing again from the same browser (same endpoint) refreshes it instead of adding a second one.
func (s *Server) subscribeWebPush(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	if s.WebPush == nil {
		return nil, 0, apiError{http.StatusServiceUnavailable, "web push is not configured on this instance"}
	}
	var in struct {
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
		Label string `json:"label"`
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad("endpoint and keys are required")
	}
	sub := webpush.Subscription{Endpoint: in.Endpoint, Label: strings.TrimSpace(in.Label), Added: s.WebPush.Clock().Unix()}
	sub.Keys.P256dh, sub.Keys.Auth = in.Keys.P256dh, in.Keys.Auth
	if err := s.WebPush.Validate(sub); err != nil {
		return nil, 0, bad(err.Error())
	}
	if len(sub.Encode()) > webpush.MaxAddress {
		return nil, 0, bad("subscription is too long")
	}

	rows, err := tx.Query(ctx, `SELECT id::text, address FROM contact_method WHERE kind = 'webpush' ORDER BY id`)
	if err != nil {
		return nil, 0, err
	}
	type have struct{ id, addr string }
	var mine []have
	for rows.Next() {
		var h have
		if err := rows.Scan(&h.id, &h.addr); err != nil {
			rows.Close()
			return nil, 0, err
		}
		mine = append(mine, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	for _, h := range mine {
		if old, err := s.WebPush.ParseAddress(h.addr); err == nil && sameEndpoint(old.Endpoint, sub.Endpoint) {
			if old.Added != 0 {
				sub.Added = old.Added // the same subscription, refreshed: it keeps its age
			}
			if _, err := tx.Exec(ctx, `UPDATE contact_method SET address = $2 WHERE id = $1::uuid`, h.id, sub.Encode()); err != nil {
				return nil, 0, err
			}
			return map[string]any{"contact_method_id": h.id, "created": false, "note": noteNeverOnly, "renew_token": s.renewToken(h.id, sub.Endpoint)}, http.StatusOK, nil
		}
	}
	if len(mine) >= maxWebPushPerUser {
		return nil, 0, bad("you can have at most 10 web push devices; remove one first")
	}
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO contact_method (user_id, kind, address) VALUES ($1::uuid,'webpush',$2) RETURNING id::text`, userID, sub.Encode()).Scan(&id); err != nil {
		return nil, 0, err
	}
	return map[string]any{"contact_method_id": id, "created": true, "note": noteNeverOnly, "renew_token": s.renewToken(id, sub.Endpoint)}, http.StatusCreated, nil
}

// renewToken lets the service worker, which holds no login, replace this one subscription if the browser rotates it.
// It is bound to the contact method and the endpoint in use, so it stops working the moment the subscription changes:
// a token that leaks after a renewal is useless, and a token can never be used for another device or person.
func (s *Server) renewToken(contactMethodID, endpoint string) string {
	return s.Signer.Tag("webpush-renew", contactMethodID, endpoint)
}

// renewWebPush swaps a rotated browser subscription in. It takes no login: the signed token is the proof, and the
// new subscription goes through the same checks as a first one (a real push service, valid keys).
func (s *Server) renewWebPush(w http.ResponseWriter, r *http.Request) {
	if s.WebPush == nil {
		httpErr(w, http.StatusServiceUnavailable, "web push is not configured on this instance")
		return
	}
	var in struct {
		ContactMethodID string `json:"contact_method_id"`
		OldEndpoint     string `json:"old_endpoint"`
		Token           string `json:"token"`
		Endpoint        string `json:"endpoint"`
		Keys            struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
		Label string `json:"label"`
	}
	if !s.decode(w, r, &in) {
		return
	}
	if !s.Signer.TagOK(in.Token, "webpush-renew", in.ContactMethodID, in.OldEndpoint) {
		httpErr(w, http.StatusForbidden, "invalid token")
		return
	}
	sub := webpush.Subscription{Endpoint: in.Endpoint, Label: strings.TrimSpace(in.Label), Added: s.WebPush.Clock().Unix()}
	sub.Keys.P256dh, sub.Keys.Auth = in.Keys.P256dh, in.Keys.Auth
	if err := s.WebPush.Validate(sub); err != nil || len(sub.Encode()) > webpush.MaxAddress {
		httpErr(w, http.StatusBadRequest, "not a valid subscription")
		return
	}
	ok, err := s.Store.WebPushRenew(r.Context(), in.ContactMethodID, in.OldEndpoint, sub.Encode())
	if err != nil {
		s.log().Error("webpush renew", "err", err)
		httpErr(w, http.StatusInternalServerError, "could not renew")
		return
	}
	if !ok {
		httpErr(w, http.StatusConflict, "this subscription was removed or already replaced")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"contact_method_id": in.ContactMethodID, "renew_token": s.renewToken(in.ContactMethodID, sub.Endpoint)})
}

const noteNeverOnly = "push is never your only contact method: add a rule for another kind first"

func sameEndpoint(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	return errA == nil && errB == nil && ua.String() == ub.String()
}

// pushClass is true for the channels that depend on a phone or browser and a vendor in between.
func pushClass(kind string) bool { return kind == "push" || kind == "webpush" }

// maskFor is what a contact method list shows instead of the address. For web push that is the device's
// label and the push service's host; the endpoint path is a delivery address and stays hidden.
func maskFor(kind, addr string) string {
	if kind != "webpush" {
		return mask(addr)
	}
	var sub webpush.Subscription
	if json.Unmarshal([]byte(addr), &sub) != nil {
		return "browser"
	}
	label := sub.Label
	if label == "" {
		label = "browser"
	}
	if u, err := url.Parse(sub.Endpoint); err == nil && u.Hostname() != "" {
		return label + " via " + u.Hostname()
	}
	return label
}

// testGap is the least time between test notifications to one device.
const testGap = 10 * time.Second

var testSent sync.Map // contact method id -> time of the last test

// testWebPush sends one notification to one of the caller's own browsers, so they can see that it works
// before an incident depends on it. It goes straight from this server to the push service. If the push
// service says the subscription is gone, it is removed, as it would be after a real page.
func (s *Server) testWebPush(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	if s.WebPush == nil {
		return nil, 0, apiError{http.StatusServiceUnavailable, "web push is not configured on this instance"}
	}
	id := strings.ToLower(r.PathValue("id"))
	var addr string
	if err := tx.QueryRow(ctx, `SELECT address FROM contact_method WHERE id::text = $1 AND kind = 'webpush'`, id).Scan(&addr); err != nil {
		return nil, 0, notFound("device not found")
	}
	if last, ok := testSent.Load(id); ok && time.Since(last.(time.Time)) < testGap {
		return nil, 0, apiError{http.StatusTooManyRequests, "wait a few seconds between tests"}
	}
	testSent.Store(id, time.Now())
	sub, err := s.WebPush.ParseAddress(addr)
	if err != nil {
		return nil, 0, bad("this device's stored subscription is not valid; enable notifications on it again")
	}
	payload, _ := json.Marshal(map[string]any{"v": 1, "test": true, "title": "OpenDuty test notification", "urgency": "low", "url": "/app/settings/"})
	switch err := s.WebPush.Send(ctx, sub, payload, "normal", 5*time.Minute); {
	case err == nil:
		return map[string]string{"status": "sent"}, http.StatusOK, nil
	case errors.Is(err, webpush.ErrGone) && !sub.Settled(s.WebPush.Clock()):
		// Do not delete a subscription that was made moments ago on one "gone": the push service may not
		// know it yet. Say so, and let the person try again.
		return nil, 0, apiError{http.StatusConflict, "the push service does not recognise this device yet; try again in a minute"}
	case errors.Is(err, webpush.ErrGone):
		if _, err := tx.Exec(ctx, `DELETE FROM contact_method WHERE id::text = $1 AND kind = 'webpush'`, id); err != nil {
			return nil, 0, err
		}
		// Not an error return: that would roll the delete back. The body has the shape of an error.
		return map[string]string{"error": "the browser's push subscription has expired and was removed; enable notifications on this device again"}, http.StatusGone, nil
	case errors.Is(err, webpush.ErrRejected):
		s.log().Warn("web push test rejected", "err", err)
		return nil, 0, apiError{http.StatusBadGateway, "the push service rejected the message"}
	default:
		s.log().Warn("web push test failed", "err", err)
		return nil, 0, apiError{http.StatusBadGateway, "could not reach the push service"}
	}
}
