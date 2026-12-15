package subtoken

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/sealed"
)

var slackPath = regexp.MustCompile("^/services/[A-Za-z0-9_-]+/[A-Za-z0-9_-]+/[A-Za-z0-9_-]+$")

// ValidEndpoint checks the submitted URL. The sender also checks resolved IPs at dial time.
func ValidEndpoint(channel, address string) bool {
	u, err := url.Parse(address)
	if err != nil || len(address) > 2048 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || strings.Contains(u.Host, "%") {
		return false
	}
	if channel == "slack" {
		return (u.Host == "hooks.slack.com" || u.Host == "hooks.slack-gov.com") && slackPath.MatchString(u.EscapedPath()) && u.RawQuery == ""
	}
	ip := net.ParseIP(u.Hostname())
	return channel == "webhook" && !strings.EqualFold(u.Hostname(), "localhost") && (ip == nil || (ip.IsGlobalUnicast() && !ip.IsPrivate()))
}

// SealEndpoint keeps webhook credentials out of the address list and queue.
func SealEndpoint(secret []byte, channel, address string) (string, []byte, error) {
	alias := fmt.Sprintf("%x", Hash(secret, "endpoint", channel+"|"+address))
	ciphertext, err := sealed.Seal(sealed.Key(secret), "status/"+channel+"/"+alias, []byte(address), 0, time.Now())
	return alias, ciphertext, err
}

func OpenEndpoint(secret []byte, channel, alias string, ciphertext []byte) (string, error) {
	raw, err := sealed.Open(sealed.Key(secret), "status/"+channel+"/"+alias, ciphertext, time.Now())
	if err != nil || !ValidEndpoint(channel, string(raw)) {
		return "", sealed.ErrInvalid
	}
	return string(raw), nil
}
