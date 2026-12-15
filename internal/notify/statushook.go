package notify

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/openduty/openduty/internal/subtoken"
)

// Public subscribers choose arbitrary destinations even on single-org installs.
// Never use the incident client's relaxed settings, credentials or action links.
var subscriberClient = NewHTTPClient(true)

func sendStatusHook(ctx context.Context, d Delivery, client *http.Client) (string, error) {
	n, m := d.Notification, d.Message
	if !subtoken.ValidEndpoint(n.Kind, d.Address) {
		return "", Permanent{errors.New("invalid subscription endpoint")}
	}
	payload := map[string]any{"event": n.Purpose, "version": 1, "delivery_id": n.ID, "subject": m.Subject, "message": m.Body, "page_url": m.ViewURL}
	if n.Purpose == PurposeStatusConfirm {
		payload["confirm_url"] = m.ConfirmURL
	} else {
		payload["unsubscribe_url"] = m.UnsubscribeURL
	}
	if n.Kind == "slack" {
		// Prevent a page author from mentioning users or channels.
		text := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(m.Body)
		payload = map[string]any{"text": text, "mrkdwn": false, "unfurl_links": false, "unfurl_media": false}
	}
	req, err := jsonReq(ctx, http.MethodPost, d.Address, payload)
	if err != nil {
		return "", Permanent{errors.New("invalid subscription request")}
	}
	req.Header.Set("X-OpenDuty-Delivery", n.ID)
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New("subscription endpoint unreachable")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponse))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return "", nil
	}
	// Never record a URL or response body. Both can contain secrets.
	failure := fmt.Errorf("subscription endpoint returned HTTP %d", resp.StatusCode)
	if resp.StatusCode == 429 || resp.StatusCode == 408 || resp.StatusCode >= 500 {
		return "", failure
	}
	return "", Permanent{failure}
}
