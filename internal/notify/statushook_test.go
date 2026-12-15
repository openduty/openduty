package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/openduty/openduty/internal/subtoken"
	"github.com/openduty/openduty/internal/tenancy"
)

func TestStatusHooksConfirmRetryAndUnsubscribe(t *testing.T) {
	for ch, endpoint := range map[string]string{
		"webhook": "https://receiver.example.test/WebHook?token=Private",
		"slack":   "https://hooks.slack.com/services/TEAM/ROOM/Private",
	} {
		t.Run(ch, func(t *testing.T) {
			e := subSetup(t, "email", false)
			alias, cipher, err := subtoken.SealEndpoint(subSecret, ch, endpoint)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := subtoken.OpenEndpoint([]byte("other"), ch, alias, cipher); err == nil {
				t.Fatal("opened with wrong secret")
			}
			e.in(func(tx tenancy.TenantTx) error {
				_, err := tx.Exec(context.Background(), "UPDATE status_subscriber SET channel=$1,address=$2,endpoint=$3 WHERE id=$4", ch, alias, cipher, e.sub)
				return err
			})
			worker := e.subWorker(true)
			orig := subscriberClient
			t.Cleanup(func() { subscriberClient = orig })
			code := 200
			var got map[string]any
			var delivery string
			subscriberClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != endpoint || r.Method != "POST" {
					t.Error("wrong destination or method")
				}
				delivery = r.Header.Get("X-OpenDuty-Delivery")
				got = nil
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("Private"))}, nil
			})}
			id := e.queue(PurposeStatusConfirm, ch, "Confirm", "Confirm below")
			e.run(worker)
			if delivery != id {
				t.Fatal("confirmation not delivered")
			}
			key := "confirm_url"
			if ch == "slack" {
				key = "text"
			}
			if value, _ := got[key].(string); !strings.Contains(value, "/confirm/"+e.sub+".") {
				t.Fatal("missing confirmation")
			}
			e.in(func(tx tenancy.TenantTx) error {
				_, err := tx.Exec(context.Background(), "UPDATE status_subscriber SET confirmed_at=now() WHERE id=$1", e.sub)
				return err
			})
			code = 503
			id = e.queue(PurposeStatusUpdate, ch, "Update", "Investigating <!channel>")
			e.run(worker)
			if st, msg, attempts := e.row(id); st != "pending" || attempts != 1 || strings.Contains(msg, "Private") {
				t.Fatalf("transient result: %s %d", st, attempts)
			}
			if delivery != id {
				t.Fatal("wrong delivery")
			}
			key = "unsubscribe_url"
			if ch == "slack" {
				key = "text"
				if strings.Contains(got[key].(string), "<!channel>") || got["mrkdwn"] != false {
					t.Fatal("Slack mention left active")
				}
			} else if got["delivery_id"] != id || got["event"] != PurposeStatusUpdate || got["incident"] != nil {
				t.Fatal("wrong status payload")
			}
			if v, _ := got[key].(string); !strings.Contains(v, "/unsubscribe/"+e.sub+".") {
				t.Fatal("missing unsubscribe")
			}
			e.in(func(tx tenancy.TenantTx) error {
				_, err := tx.Exec(context.Background(), "UPDATE notification SET claimed_until=NULL WHERE id=$1", id)
				return err
			})
			delivery = ""
			code = 200
			e.run(worker)
			if st, _, attempts := e.row(id); st != "sent" || attempts != 2 || delivery != id {
				t.Fatal("retry did not preserve delivery ID")
			}
			code = 410
			id = e.queue(PurposeStatusUpdate, ch, "Update", "Resolved")
			e.run(worker)
			if st, msg, _ := e.row(id); st != "failed" || strings.Contains(msg, "Private") {
				t.Fatal("permanent failure leaked endpoint or response")
			}
		})
	}
}
