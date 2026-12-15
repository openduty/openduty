package notify

import (
	"github.com/openduty/openduty/internal/relay"
	"github.com/openduty/openduty/internal/vonage"
	"github.com/openduty/openduty/internal/webpush"
	"os"
	"sort"
)

// FromEnv builds the adapter set from OPENDUTY_* environment variables.
// Adapters that need a credential are enabled only when it is present.
func FromEnv(cfg Config) map[string]Notifier {
	n := map[string]Notifier{}
	add := func(x Notifier) { n[x.Kind()] = x }
	add(Webhook{Cfg: cfg, Secret: os.Getenv("OPENDUTY_WEBHOOK_SECRET")})
	add(Slack{Cfg: cfg})
	add(Ntfy{Cfg: cfg})
	// Webhook-URL chat channels need no credential of ours: the URL is the address.
	add(Discord{Cfg: cfg})
	add(Mattermost{Cfg: cfg})
	add(Teams{Cfg: cfg})
	add(GoogleChat{Cfg: cfg})
	if hs, tok := os.Getenv("OPENDUTY_MATRIX_HOMESERVER"), os.Getenv("OPENDUTY_MATRIX_ACCESS_TOKEN"); hs != "" && tok != "" {
		add(Matrix{Cfg: cfg, Homeserver: hs, AccessToken: tok})
	}
	if t := os.Getenv("OPENDUTY_TELEGRAM_BOT_TOKEN"); t != "" {
		add(Telegram{Cfg: cfg, Token: t})
	}
	if t := os.Getenv("OPENDUTY_PUSHOVER_APP_TOKEN"); t != "" {
		add(Pushover{Cfg: cfg, Token: t})
	}
	if sid, tok := os.Getenv("OPENDUTY_TWILIO_ACCOUNT_SID"), os.Getenv("OPENDUTY_TWILIO_AUTH_TOKEN"); sid != "" && tok != "" {
		api := TwilioAPI{Cfg: cfg, SID: sid, Token: tok, From: os.Getenv("OPENDUTY_TWILIO_FROM"), Base: os.Getenv("OPENDUTY_TWILIO_API_BASE")}
		add(SMS{API: api})
		add(Voice{API: api})
	}
	// Vonage fills the sms and voice kinds only when Twilio-compatible credentials
	// are absent: one provider owns each kind, and Twilio wins if both are set.
	if k, sec := os.Getenv("OPENDUTY_VONAGE_API_KEY"), os.Getenv("OPENDUTY_VONAGE_API_SECRET"); k != "" && sec != "" && n["sms"] == nil {
		api := VonageAPI{Cfg: cfg, Key: k, Secret: sec, From: os.Getenv("OPENDUTY_VONAGE_FROM"),
			AppID: os.Getenv("OPENDUTY_VONAGE_APPLICATION_ID"), SMSBase: os.Getenv("OPENDUTY_VONAGE_SMS_BASE"), VoiceBase: os.Getenv("OPENDUTY_VONAGE_VOICE_BASE")}
		add(VonageSMS{API: api})
		if f := os.Getenv("OPENDUTY_VONAGE_PRIVATE_KEY_FILE"); f != "" && api.AppID != "" {
			if pem, err := os.ReadFile(f); err == nil {
				if key, err := vonage.ParsePrivateKey(pem); err == nil {
					api.PrivateKey = key
					add(VonageVoice{API: api})
				}
			}
		}
	}
	if a := os.Getenv("OPENDUTY_SMTP_ADDR"); a != "" {
		add(SMTP{Addr: a, From: os.Getenv("OPENDUTY_SMTP_FROM"), Username: os.Getenv("OPENDUTY_SMTP_USER"), Password: os.Getenv("OPENDUTY_SMTP_PASSWORD")})
	}
	// The same kind over HTTPS, for hosts that block SMTP ports. SMTP wins when both are set: one provider owns a kind.
	if acc, tok := os.Getenv("OPENDUTY_CLOUDFLARE_EMAIL_ACCOUNT_ID"), os.Getenv("OPENDUTY_CLOUDFLARE_EMAIL_API_TOKEN"); acc != "" && tok != "" && n["email"] == nil {
		from := os.Getenv("OPENDUTY_EMAIL_FROM")
		if from == "" {
			from = os.Getenv("OPENDUTY_SMTP_FROM")
		}
		add(CloudflareEmail{Cfg: cfg, Account: acc, Token: tok, From: from, APIBase: os.Getenv("OPENDUTY_CLOUDFLARE_API_BASE")})
	}
	if rc, err := relay.ClientFromEnv(); err == nil && rc != nil {
		add(Push{Client: rc})
	}
	// Web Push needs no outside account: only our own VAPID key (see guides/push-and-mobile.md).
	if wp, err := webpush.FromEnv(cfg.BlockPrivate); err == nil && wp != nil {
		add(WebPush{WP: wp})
	}
	return n
}

// Kinds returns the adapter kinds, sorted.
func Kinds(n map[string]Notifier) []string {
	out := make([]string, 0, len(n))
	for k := range n {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
