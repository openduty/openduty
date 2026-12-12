package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"
)

// Chat adapters that need only a webhook URL (or, for Matrix, a bot token). None
// needs a vendor SDK. The links are OpenDuty's confirm pages: opening one shows
// a button, and only that POST acts, so a chat app's link preview cannot
// acknowledge an incident by itself.

func hostIs(host string, suffixes ...string) bool {
	host = strings.ToLower(host)
	for _, s := range suffixes {
		if host == s || strings.HasSuffix(host, "."+s) {
			return true
		}
	}
	return false
}

func httpsURL(addr string) (*url.URL, bool) {
	u, err := url.Parse(addr)
	return u, err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

type chatLink struct{ Label, URL string }

func links(m Message) []chatLink {
	var out []chatLink
	if m.AckURL != "" {
		out = append(out, chatLink{"Acknowledge", m.AckURL}, chatLink{"Snooze 1h", m.Snooze1hURL}, chatLink{"Resolve", m.ResolveURL})
	}
	return append(out, chatLink{"Open", m.ViewURL})
}

func headline(m Message) string { return fmt.Sprintf("%s — %s", strings.ToUpper(m.Urgency), m.Title) }

// ---- Discord (contact kind "discord"; address = channel webhook URL) ----

type Discord struct{ Cfg Config }

func (Discord) Kind() string { return "discord" }

// ValidDiscordAddress is the shape Discord issues: https://discord.com/api/webhooks/<id>/<token>.
func ValidDiscordAddress(addr string) bool {
	u, ok := httpsURL(addr)
	return ok && hostIs(u.Hostname(), "discord.com", "discordapp.com") && strings.HasPrefix(u.Path, "/api/webhooks/")
}

func (x Discord) Send(ctx context.Context, d Delivery) (string, error) {
	if !ValidDiscordAddress(d.Address) {
		return "", Permanent{fmt.Errorf("discord address must be a https://discord.com/api/webhooks/… URL")}
	}
	m := d.Message
	var desc []string
	for _, l := range links(m) {
		desc = append(desc, fmt.Sprintf("[%s](%s)", l.Label, l.URL))
	}
	color := 0x6366f1
	if m.Urgency == "high" {
		color = 0xdc2626
	}
	payload := map[string]any{
		// No @mentions can be triggered by alert text.
		"allowed_mentions": map[string]any{"parse": []string{}},
		"embeds": []any{map[string]any{
			"title": trim(headline(m), 250), "url": m.ViewURL, "color": color,
			"description": strings.Join(desc, "  ·  "),
		}},
	}
	// ?wait=true makes Discord return the created message, whose id we record.
	req, err := jsonReq(ctx, "POST", d.Address+"?wait=true", payload)
	if err != nil {
		return "", err
	}
	body, err := post(ctx, x.Cfg.client(), req)
	return jsonField(body, "id"), err
}

// ---- Mattermost (contact kind "mattermost"; address = incoming webhook URL) ----

// Mattermost is self-hosted, so any https host is allowed: the address is the server's own URL, typically
// https://chat.example.com/hooks/<id>, or under a path prefix when the server is served from a sub-path. Where
// OpenDuty runs for many organizations, BlockPrivate keeps the connection away from internal addresses.
type Mattermost struct{ Cfg Config }

func (Mattermost) Kind() string { return "mattermost" }

var reMattermostHook = regexp.MustCompile(`(^|/)hooks/[A-Za-z0-9]{8,64}/?$`)

// ValidMattermostAddress is the shape Mattermost issues: https://<server>[/prefix]/hooks/<id>.
func ValidMattermostAddress(addr string) bool {
	u, ok := httpsURL(addr)
	return ok && u.RawQuery == "" && u.Fragment == "" && reMattermostHook.MatchString(u.Path)
}

// mmPlain makes alert text inert in Mattermost. It only ever goes into an attachment title, which is plain text, so
// the one thing to stop is a mention: a zero-width space after each @ means the text cannot notify @channel,
// @all, @here or a person. Line breaks are folded so the title stays one line.
func mmPlain(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ", "@", "@\u200b").Replace(s)
}

func (x Mattermost) Send(ctx context.Context, d Delivery) (string, error) {
	if !ValidMattermostAddress(d.Address) {
		return "", Permanent{fmt.Errorf("mattermost address must be an https://<server>/hooks/<id> incoming webhook URL")}
	}
	m := d.Message
	var parts []string
	for _, l := range links(m) {
		parts = append(parts, fmt.Sprintf("[%s](%s)", l.Label, l.URL))
	}
	color := "#6366f1"
	if m.Urgency == "high" {
		color = "#dc2626"
	}
	title := trim(headline(m), 250)
	payload := map[string]any{
		"attachments": []any{map[string]any{
			"fallback": mmPlain(title) + " " + m.ViewURL, "color": color,
			"title": mmPlain(title), "title_link": m.ViewURL,
			"text": strings.Join(parts, "  ·  "),
		}},
	}
	req, err := jsonReq(ctx, "POST", d.Address, payload)
	if err != nil {
		return "", err
	}
	_, err = post(ctx, x.Cfg.client(), req)
	return "", err
}

// ---- Microsoft Teams (contact kind "teams"; address = Workflows / incoming webhook URL) ----

type Teams struct{ Cfg Config }

func (Teams) Kind() string { return "teams" }

func (x Teams) Send(ctx context.Context, d Delivery) (string, error) {
	if _, ok := httpsURL(d.Address); !ok {
		return "", Permanent{fmt.Errorf("teams address must be an https webhook URL")}
	}
	m := d.Message
	var actions []any
	for _, l := range links(m) {
		actions = append(actions, map[string]any{"type": "Action.OpenUrl", "title": l.Label, "url": l.URL})
	}
	card := map[string]any{
		"type": "AdaptiveCard", "version": "1.4", "$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
		"body": []any{
			map[string]any{"type": "TextBlock", "weight": "Bolder", "size": "Medium", "wrap": true, "text": headline(m),
				"color": map[bool]string{true: "Attention", false: "Default"}[m.Urgency == "high"]},
		},
		"actions": actions,
	}
	payload := map[string]any{"type": "message", "attachments": []any{
		map[string]any{"contentType": "application/vnd.microsoft.card.adaptive", "content": card},
	}}
	req, err := jsonReq(ctx, "POST", d.Address, payload)
	if err != nil {
		return "", err
	}
	_, err = post(ctx, x.Cfg.client(), req)
	return "", err
}

// ---- Google Chat (contact kind "gchat"; address = space webhook URL) ----

type GoogleChat struct{ Cfg Config }

func (GoogleChat) Kind() string { return "gchat" }

func ValidGoogleChatAddress(addr string) bool {
	u, ok := httpsURL(addr)
	return ok && hostIs(u.Hostname(), "chat.googleapis.com")
}

func (x GoogleChat) Send(ctx context.Context, d Delivery) (string, error) {
	if !ValidGoogleChatAddress(d.Address) {
		return "", Permanent{fmt.Errorf("gchat address must be a https://chat.googleapis.com/… webhook URL")}
	}
	m := d.Message
	var buttons []any
	for _, l := range links(m) {
		buttons = append(buttons, map[string]any{"text": l.Label, "onClick": map[string]any{"openLink": map[string]any{"url": l.URL}}})
	}
	payload := map[string]any{
		"text": headline(m),
		"cardsV2": []any{map[string]any{"cardId": "incident-" + m.IncidentID, "card": map[string]any{
			"header":   map[string]any{"title": trim(m.Title, 200), "subtitle": strings.ToUpper(m.Urgency) + " urgency"},
			"sections": []any{map[string]any{"widgets": []any{map[string]any{"buttonList": map[string]any{"buttons": buttons}}}}},
		}}},
	}
	req, err := jsonReq(ctx, "POST", d.Address, payload)
	if err != nil {
		return "", err
	}
	body, err := post(ctx, x.Cfg.client(), req)
	return jsonField(body, "name"), err
}

// ---- Matrix (contact kind "matrix"; address = room id like !abc:example.org) ----

type Matrix struct {
	Cfg         Config
	Homeserver  string // https://matrix.example.org
	AccessToken string // a bot account's token; the bot must already be in the room
}

func (Matrix) Kind() string { return "matrix" }

// ValidMatrixRoom accepts room IDs (!id:server). Aliases are refused: they resolve
// to different rooms over time, and a notification must go where it was set up to.
func ValidMatrixRoom(addr string) bool {
	i := strings.Index(addr, ":")
	return len(addr) <= 255 && strings.HasPrefix(addr, "!") && i > 1 && i < len(addr)-1 && !strings.ContainsAny(addr, " /?#\r\n")
}

func (x Matrix) Send(ctx context.Context, d Delivery) (string, error) {
	if x.Homeserver == "" || x.AccessToken == "" {
		return "", Permanent{fmt.Errorf("matrix homeserver or access token not configured")}
	}
	if !ValidMatrixRoom(d.Address) {
		return "", Permanent{fmt.Errorf("matrix address must be a room id like !abc:example.org")}
	}
	m := d.Message
	var plain, rich []string
	for _, l := range links(m) {
		plain = append(plain, l.Label+": "+l.URL)
		rich = append(rich, fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(l.URL), html.EscapeString(l.Label)))
	}
	payload := map[string]any{
		"msgtype": "m.text", "body": headline(m) + "\n" + strings.Join(plain, "\n"),
		"format": "org.matrix.custom.html", "formatted_body": "<b>" + html.EscapeString(headline(m)) + "</b><br>" + strings.Join(rich, " · "),
	}
	// The transaction id is the notification id, so a retry after a timeout is
	// de-duplicated by the homeserver instead of posting twice.
	txn := url.PathEscape(d.Notification.ID)
	endpoint := strings.TrimRight(x.Homeserver, "/") + "/_matrix/client/v3/rooms/" + url.PathEscape(d.Address) + "/send/m.room.message/" + txn
	req, err := jsonReq(ctx, "PUT", endpoint, payload)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+x.AccessToken)
	body, err := post(ctx, x.Cfg.client(), req)
	return jsonField(body, "event_id"), err
}

// jsonField returns a top-level string field of a JSON object, or "" if absent.
func jsonField(body []byte, key string) string {
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return ""
	}
	v, _ := m[key].(string)
	return trim(v, 200)
}
