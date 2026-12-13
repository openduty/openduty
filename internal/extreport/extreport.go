// Package extreport posts results to an OpenDuty external check. The browser runner and the plugin runner
// share it: they are API clients, so everything they know about OpenDuty is this one request.
package extreport

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Reporter posts results to OpenDuty.
type Reporter struct {
	Server string
	HTTP   *http.Client
	Log    *slog.Logger
	// Backoff is the wait before the first retry (then doubled each time); default 2 seconds.
	Backoff time.Duration
}

// Report sends one result. It retries a transient failure a few times, then gives up: a result that never
// arrives is exactly what OpenDuty's silence detection is for.
func (r *Reporter) Report(ctx context.Context, checkID, token string, payload map[string]any) error {
	cl := r.HTTP
	if cl == nil {
		cl = &http.Client{Timeout: 20 * time.Second}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(r.Server, "/") + "/api/v1/checks/" + url.PathEscape(checkID) + "/result"
	backoff := r.Backoff
	if backoff <= 0 {
		backoff = 2 * time.Second
	}
	var last error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff << uint(attempt-1)):
			}
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := cl.Do(req)
		if err != nil {
			last = err
			continue
		}
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		switch {
		case resp.StatusCode/100 == 2:
			return nil
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
			last = fmt.Errorf("OpenDuty answered %d", resp.StatusCode)
		default:
			// The token is wrong, the check is gone, or the result was refused: retrying changes nothing.
			return fmt.Errorf("OpenDuty refused the result (%d): %s", resp.StatusCode, strings.TrimSpace(string(msg)))
		}
	}
	return last
}
