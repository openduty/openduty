package notify

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func vonageSMSAgainst(t *testing.T, status, errText string) error {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"message-count":"1","messages":[{"status":"` + status + `","error-text":"` + errText + `","message-id":"M1"}]}`))
	}))
	defer srv.Close()
	_, err := VonageSMS{API: VonageAPI{Key: "the-key", Secret: "the-secret", From: "+15559990000", SMSBase: srv.URL}}.
		Send(context.Background(), Delivery{Address: "+15550001", Message: Message{Body: "x"}})
	return err
}

func TestVonageRefusalsAreClassifiedByStatusNotHTTPCode(t *testing.T) {
	if err := vonageSMSAgainst(t, "0", ""); err != nil {
		t.Fatal(err)
	}
	// 200 OK with a non-zero status is a refusal. Throttled and internal errors are worth a retry.
	for _, s := range []string{"1", "5"} {
		err := vonageSMSAgainst(t, s, "Throttled")
		var p Permanent
		if err == nil || errors.As(err, &p) {
			t.Fatalf("status %s should be retried, got %v", s, err)
		}
	}
	// Bad credentials, invalid number, no balance, barred: retrying cannot help.
	for _, s := range []string{"2", "3", "4", "9", "29"} {
		err := vonageSMSAgainst(t, s, "refused")
		var p Permanent
		if !errors.As(err, &p) {
			t.Fatalf("status %s should be permanent, got %v", s, err)
		}
	}
}

func TestVonageErrorsNeverContainTheCredentials(t *testing.T) {
	// An error text that echoes the credentials back, and an HTTP failure whose URL could carry them.
	err := vonageSMSAgainst(t, "4", "Bad Credentials for the-key / the-secret")
	if err == nil || strings.Contains(err.Error(), "the-secret") || strings.Contains(err.Error(), "the-key") {
		t.Fatalf("credentials leaked: %v", err)
	}
}

func TestVonageUnconfiguredIsPermanentAndSendsNothing(t *testing.T) {
	_, err := VonageSMS{}.Send(context.Background(), Delivery{Address: "+1", Message: Message{}})
	var p Permanent
	if !errors.As(err, &p) {
		t.Fatalf("%v", err)
	}
	_, err = VonageVoice{API: VonageAPI{Key: "k", Secret: "s", From: "+1"}}.Send(context.Background(), Delivery{Address: "+1", Message: Message{}})
	if !errors.As(err, &p) {
		t.Fatalf("voice without an application: %v", err)
	}
}

func TestFromEnvUsesVonageOnlyWhenTwilioIsAbsent(t *testing.T) {
	for _, k := range []string{"OPENDUTY_TWILIO_ACCOUNT_SID", "OPENDUTY_TWILIO_AUTH_TOKEN"} {
		t.Setenv(k, "")
	}
	t.Setenv("OPENDUTY_VONAGE_API_KEY", "k")
	t.Setenv("OPENDUTY_VONAGE_API_SECRET", "s")
	t.Setenv("OPENDUTY_VONAGE_FROM", "+15559990000")
	n := FromEnv(Config{})
	if _, ok := n["sms"].(VonageSMS); !ok {
		t.Fatalf("sms adapter: %T", n["sms"])
	}
	if n["voice"] != nil {
		t.Fatal("voice needs an application id and private key")
	}
	t.Setenv("OPENDUTY_TWILIO_ACCOUNT_SID", "AC1")
	t.Setenv("OPENDUTY_TWILIO_AUTH_TOKEN", "tok")
	if _, ok := FromEnv(Config{})["sms"].(SMS); !ok {
		t.Fatal("Twilio must win when both are configured")
	}
}
