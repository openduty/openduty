package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// CloudflareEmail sends the email kind through Cloudflare Email Service's HTTPS API. It exists for hosts that block
// outbound SMTP ports (many clouds do) but allow HTTPS. The token needs the Email Sending permission, and From must
// be on a domain onboarded to Email Service.
type CloudflareEmail struct {
	Cfg     Config
	Account string // Cloudflare account id
	Token   string
	From    string
	APIBase string // default https://api.cloudflare.com
}

func (CloudflareEmail) Kind() string { return "email" }

func (c CloudflareEmail) Send(ctx context.Context, d Delivery) (string, error) {
	if c.Account == "" || c.Token == "" || c.From == "" {
		return "", Permanent{fmt.Errorf("Cloudflare email is not configured")}
	}
	if !validEmailAddress(d.Address) {
		return "", Permanent{fmt.Errorf("invalid email address")}
	}
	subject, text, unsub := emailContent(d)
	body := map[string]any{"from": c.From, "to": d.Address, "subject": subject, "text": text}
	if unsub != "" {
		body["headers"] = map[string]string{"List-Unsubscribe": "<" + unsub + ">", "List-Unsubscribe-Post": "List-Unsubscribe=One-Click"}
	}
	base := c.APIBase
	if base == "" {
		base = "https://api.cloudflare.com"
	}
	req, err := jsonReq(ctx, "POST", base+"/client/v4/accounts/"+url.PathEscape(c.Account)+"/email/sending/send", body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	resp, err := post(ctx, c.Cfg.client(), req)
	if err != nil {
		return "", redact(err, c.Token)
	}
	var r struct {
		Success bool `json:"success"`
		Errors  []struct {
			Code    int
			Message string
		}
		Result struct {
			MessageID        string   `json:"message_id"`
			PermanentBounces []string `json:"permanent_bounces"`
		}
	}
	if err := json.Unmarshal(resp, &r); err != nil {
		return "", fmt.Errorf("Cloudflare email: unreadable answer")
	}
	if !r.Success {
		msg := "not accepted"
		if len(r.Errors) > 0 {
			msg = fmt.Sprintf("%d %s", r.Errors[0].Code, trim(r.Errors[0].Message, 120))
		}
		return "", Permanent{fmt.Errorf("Cloudflare email: %s", msg)}
	}
	if len(r.Result.PermanentBounces) > 0 {
		return "", Permanent{fmt.Errorf("Cloudflare email: the address bounced permanently")}
	}
	return strings.TrimSpace(r.Result.MessageID), nil
}
