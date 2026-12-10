package api

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/twilio"
)

// Inbound SMS replies and voice keypresses, for Twilio-compatible providers
// (Twilio, SignalWire) using the operator's own credentials. Both endpoints
// verify the provider's request signature before reading anything, and both
// answer in TwiML, so core makes no outbound call to answer.

func (s *Server) smsRoutes(mux *http.ServeMux) {
	s.vonageRoutes(mux)
	mux.HandleFunc("POST /webhooks/sms", s.handleSMS)
	mux.HandleFunc("POST /webhooks/voice", s.handleVoice)
}

func xml(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	_, _ = w.Write([]byte(body))
}

// verifyProvider checks X-Twilio-Signature (or SignalWire's equivalent) over the
// URL the provider was configured with, which is BaseURL plus the request URI.
func (s *Server) verifyProvider(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil || s.TwilioAuthToken == "" {
		httpErr(w, http.StatusForbidden, "forbidden")
		return nil, false
	}
	sig := r.Header.Get("X-Twilio-Signature")
	if sig == "" {
		sig = r.Header.Get("X-SignalWire-Signature")
	}
	if !twilio.Valid(s.TwilioAuthToken, strings.TrimRight(s.BaseURL, "/")+r.URL.RequestURI(), r.PostForm, sig) {
		httpErr(w, http.StatusForbidden, "forbidden")
		return nil, false
	}
	return r.PostForm, true
}

func maskPhone(p string) string {
	if len(p) <= 4 {
		return "****"
	}
	return "…" + p[len(p)-4:]
}

func (s *Server) handleSMS(w http.ResponseWriter, r *http.Request) {
	form, ok := s.verifyProvider(w, r)
	if !ok {
		return
	}
	cmd, ok := twilio.ParseReply(form.Get("Body"))
	if !ok {
		xml(w, twilio.Message("Reply ACK, SNZ or RES, optionally followed by the 4-character code from the alert."))
		return
	}
	cands, err := s.Store.SMSCandidates(r.Context(), form.Get("From"))
	if err != nil {
		s.log().Error("sms candidates", "err", err)
		xml(w, twilio.Message("Something went wrong. Please use the link in the alert."))
		return
	}
	var match []int
	for i, c := range cands {
		if cmd.Code == "" || s.Signer.SMSCode(c.IncidentID) == cmd.Code {
			match = append(match, i)
		}
	}
	switch {
	case len(match) == 0:
		xml(w, twilio.Message("No matching open incident for this number."))
		return
	case len(match) > 1:
		xml(w, twilio.Message("More than one incident is open: reply with the command and the code from the alert you mean."))
		return
	}
	c := cands[match[0]]
	act := map[string]ackurl.Action{"ack": ackurl.Ack, "snooze": ackurl.Snooze1h, "resolve": ackurl.Resolve}[cmd.Action]
	msg, err := s.performAction(r.Context(), c.OrgID, c.UserID, "sms:"+maskPhone(form.Get("From")), c.IncidentID, act)
	if err != nil {
		s.log().Warn("sms action failed", "err", err)
		msg = "Could not complete that. Please use the link in the alert."
	}
	xml(w, twilio.Message(msg))
}

func (s *Server) handleVoice(w http.ResponseWriter, r *http.Request) {
	form, ok := s.verifyProvider(w, r)
	if !ok {
		return
	}
	// Which signed token the pressed digit selects, and the action it must carry.
	pick := map[string]struct {
		param string
		act   ackurl.Action
	}{"1": {"a", ackurl.Ack}, "2": {"s", ackurl.Snooze1h}, "3": {"r", ackurl.Resolve}}
	sel, ok := pick[form.Get("Digits")]
	if !ok {
		xml(w, twilio.Say("That was not one of the options. Goodbye."))
		return
	}
	claims, err := s.Signer.Verify(r.URL.Query().Get(sel.param), time.Now())
	if err != nil || claims.Action != sel.act {
		xml(w, twilio.Say("This call link is no longer valid. Please use the alert link."))
		return
	}
	msg, err := s.performAction(r.Context(), claims.OrgID, claims.UserID, "voice:"+maskPhone(form.Get("To")), claims.IncidentID, claims.Action)
	if err != nil {
		s.log().Warn("voice action failed", "err", err)
		msg = "Could not complete that. Please use the alert link."
	}
	xml(w, twilio.Say(msg+". Goodbye."))
}
