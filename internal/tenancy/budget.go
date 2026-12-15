package tenancy

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"strings"
	"time"
)

// Budgets are per minute. Configure once, before serving traffic.
type Budgets struct{ LoginClient, LoginAccount, IngestOrg, IngestService int }

func (s *Store) SetBudgets(b Budgets) { s.budgets = b }

func (s *Store) spend(ctx context.Context, a string, al int, b string, bl, cost int) (int, error) {
	digest := func(v string) []byte {
		mac := hmac.New(sha256.New, s.key)
		mac.Write([]byte("budget/v1/" + v))
		return mac.Sum(nil)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var wait int
	err := s.pool.QueryRow(ctx, "SELECT spend_budget($1,$2,$3,$4,$5)", digest(a), al, digest(b), bl, cost).Scan(&wait)
	return wait, err
}

func (s *Store) LoginBudget(ctx context.Context, client, email string) (int, error) {
	ip, account := s.budgets.LoginClient, s.budgets.LoginAccount
	if ip == 0 {
		ip = 120
	}
	if account == 0 {
		account = 10
	}
	return s.spend(ctx, "ip/"+client, ip, "account/"+strings.ToLower(strings.TrimSpace(email)), account, 1)
}

// Allow acknowledgements and recovery traffic their own smaller budget so a
// full trigger bucket does not keep an incident open.
func (s *Store) IngestBudget(ctx context.Context, org, svc string, cost int, recovery bool) (int, error) {
	o, v := s.budgets.IngestOrg, s.budgets.IngestService
	if o == 0 {
		o = 30000
	}
	if v == 0 {
		v = 6000
	}
	prefix := "alert/"
	if recovery {
		prefix = "recover/"
		o = max(1, o/4)
		v = max(1, v/4)
	}
	return s.spend(ctx, prefix+"org/"+org, o, prefix+"service/"+svc, v, max(1, cost))
}
