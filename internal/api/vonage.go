package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/twilio"
	"github.com/openduty/openduty/internal/vonage"
)

// Inbound Vonage SMS replies and voice keypresses, using the operator's own
// credentials. Unlike the Twilio-compatible handlers these cannot answer with
// markup: an SMS webhook is simply acknowledged with 200, and a voice event is
// answered with a short NCCO. Anyone who sends a reply therefore gets no text
// back; the action shows on the incident timeline and stops further pages.

func (s *Server) vonageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /webhooks/vonage/sms", s.handleVonageSMS)
	mux.HandleFunc("POST /webhooks/vonage/sms", s.handleVonageSMS)
	mux.HandleFunc("POST /webhooks/vonage/voice", s.handleVonageVoice)
}

// vonageParams reads the parameters of an inbound SMS however Vonage was told to
// deliver them: query string, form body or JSON body. Values are flattened to
// strings, which is what the signature is computed over.
func vonageParams(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	out := url.Values{}
	for k, v := range r.URL.Query() {
		out[k] = v
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, false
		}
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			dec := json.NewDecoder(strings.NewReader(string(raw)))
			dec.UseNumber()
			var m map[string]any
			if dec.Decode(&m) != nil {
				return nil, false
			}
			for k, v := range m {
				switch x := v.(type) {
				case string:
					out.Set(k, x)
				case json.Number:
					out.Set(k, x.String())
				case bool:
					if x {
						out.Set(k, "true")
					} else {
						out.Set(k, "false")
					}
				}
			}
		} else if f, err := url.ParseQuery(string(raw)); err == nil {
			for k, v := range f {
				out[k] = v
			}
		}
	}
	return out, true
}

func (s *Server) handleVonageSMS(w http.ResponseWriter, r *http.Request) {
	p, ok := vonageParams(w, r)
	if !ok || !vonage.ValidSMS(s.VonageSignatureSecret, s.VonageSignatureMethod, p, time.Now()) {
		httpErr(w, http.StatusForbidden, "forbidden")
		return
	}
	// Whatever happens next, Vonage gets a 200 so it does not redeliver.
	defer w.WriteHeader(http.StatusOK)
	cmd, ok := twilio.ParseReply(p.Get("text"))
	if !ok {
		return
	}
	from := "+" + strings.TrimPrefix(p.Get("msisdn"), "+")
	cands, err := s.Store.SMSCandidates(r.Context(), from)
	if err != nil {
		s.log().Error("vonage sms candidates", "err", err)
		return
	}
	var match []int
	for i, c := range cands {
		if cmd.Code == "" || s.Signer.SMSCode(c.IncidentID) == cmd.Code {
			match = append(match, i)
		}
	}
	if len(match) != 1 { // none, or ambiguous: never guess which incident was meant
		return
	}
	c := cands[match[0]]
	act := map[string]ackurl.Action{"ack": ackurl.Ack, "snooze": ackurl.Snooze1h, "resolve": ackurl.Resolve}[cmd.Action]
	if _, err := s.performAction(r.Context(), c.OrgID, c.UserID, "sms:"+maskPhone(from), c.IncidentID, act); err != nil {
		s.log().Warn("vonage sms action failed", "err", err)
	}
}

func ncco(text string) []map[string]any {
	return []map[string]any{{"action": "talk", "text": text}}
}

func nccoJSON(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(ncco(text))
}

func (s *Server) handleVonageVoice(w http.ResponseWriter, r *http.Request) {
	bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if _, err := vonage.VerifyHS256(bearer, s.VonageSignatureSecret, time.Now()); err != nil {
		httpErr(w, http.StatusForbidden, "forbidden")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var ev struct {
		DTMF struct {
			Digits string `json:"digits"`
		} `json:"dtmf"`
		To string `json:"to"`
	}
	if json.NewDecoder(r.Body).Decode(&ev) != nil {
		httpErr(w, http.StatusBadRequest, "bad request")
		return
	}
	pick := map[string]struct {
		param string
		act   ackurl.Action
	}{"1": {"a", ackurl.Ack}, "2": {"s", ackurl.Snooze1h}, "3": {"r", ackurl.Resolve}}
	sel, ok := pick[ev.DTMF.Digits]
	if !ok {
		nccoJSON(w, "That was not one of the options. Goodbye.")
		return
	}
	claims, err := s.Signer.Verify(r.URL.Query().Get(sel.param), time.Now())
	if err != nil || claims.Action != sel.act {
		nccoJSON(w, "This call link is no longer valid. Please use the alert link.")
		return
	}
	msg, err := s.performAction(r.Context(), claims.OrgID, claims.UserID, "voice:"+maskPhone(ev.To), claims.IncidentID, claims.Action)
	if err != nil {
		s.log().Warn("vonage voice action failed", "err", err)
		msg = "Could not complete that. Please use the alert link."
	}
	nccoJSON(w, msg+". Goodbye.")
}
