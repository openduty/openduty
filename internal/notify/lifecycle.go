package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/subtoken"
	"github.com/openduty/openduty/internal/tenancy"
)

type destination struct{ URL, Key string }

func (w *Worker) prepareOutbound(ctx context.Context, tx tenancy.TenantTx, n Notification, p *prepared) error {
	var blob []byte
	var addr string
	var err error
	purpose := "hook/"
	if n.Purpose == "lifecycle" {
		err = tx.QueryRow(ctx, "SELECT destination FROM lifecycle_hook WHERE id=$1 AND broadcast_only=($2::jsonb ? 'payload')", n.Subject, n.Message).Scan(&blob)
	} else {
		purpose = "invite/"
		err = tx.QueryRow(ctx, `SELECT i.email,i.delivery_token FROM member_invite i JOIN membership m ON m.org_id=i.org_id AND m.user_id=i.issuer
 WHERE i.id=$1 AND i.expires_at>now() AND m.role IN ('owner','admin')`, n.Subject).Scan(&addr, &blob)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		p.skip = true
		_, err = tx.Exec(ctx, "UPDATE notification SET state='cancelled' WHERE id=$1", n.ID)
		return err
	}
	if err != nil {
		return err
	}
	raw, err := w.Store.OpenOutbound(purpose+n.OrgID+"/"+n.Subject, blob)
	if err != nil {
		p.failed = "outbound credentials unavailable"
		return nil
	}
	if n.Purpose == "lifecycle" {
		if json.Unmarshal(raw, &p.hook) != nil || p.hook.Key == "" || !subtoken.ValidEndpoint("webhook", p.hook.URL) {
			p.failed = "invalid webhook configuration"
		}
		return nil
	}
	link := strings.TrimRight(w.Cfg.BaseURL, "/") + "/app/account/#invite=" + string(raw)
	title := "Invitation to OpenDuty"
	p.d = Delivery{Notification: n, Address: addr, Message: Message{Title: title, Subject: title, Body: "Use this private link within 48 hours to join your team.", ViewURL: link, Urgency: "low"}}
	return nil
}

func sendLifecycle(ctx context.Context, client *http.Client, hook destination, n Notification, now time.Time) error {
	ts := strconv.FormatInt(now.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(hook.Key))
	io.WriteString(mac, ts+"."+n.Message)
	req, err := http.NewRequestWithContext(ctx, "POST", hook.URL, strings.NewReader(n.Message))
	if err != nil {
		return Permanent{errors.New("invalid webhook URL")}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-OpenDuty-Delivery", n.ID)
	req.Header.Set("X-OpenDuty-Timestamp", ts)
	req.Header.Set("X-OpenDuty-Signature", "v1="+hex.EncodeToString(mac.Sum(nil)))
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("webhook unreachable")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponse))
	code := resp.StatusCode
	if code >= 200 && code < 300 {
		return nil
	}
	err = fmt.Errorf("webhook returned HTTP %d", code)
	if code == 408 || code == 429 || code >= 500 {
		return err
	}
	return Permanent{err}
}
