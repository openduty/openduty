package tenancy

import (
	"context"
	"crypto/rand"
	"errors"

	"github.com/jackc/pgx/v5"
)

func (s *Store) AcceptInvite(ctx context.Context, token, uid, name, password string) (string, error) {
	var hash *string
	if uid == "" {
		h, err := HashPassword(password)
		if err != nil {
			return "", err
		}
		hash = &h
	}
	var org *string
	err := s.pool.QueryRow(ctx, `SELECT accept_invite($1,nullif($2,'')::uuid,$3,$4)::text`, tokenHash(token), uid, name, hash).Scan(&org)
	if q, ok := AsQuotaError(err); ok {
		return "", q
	}
	if err != nil || org == nil {
		return "", err
	}
	return *org, nil
}

func (s *Store) QueuePasswordReset(ctx context.Context, email string) error {
	var uid, org string
	err := s.pool.QueryRow(ctx, `SELECT uid::text,oid::text FROM reset_recipient($1)`, email).Scan(&uid, &org)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.InTenant(ctx, org, "", func(tx TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO notification(org_id,user_id,kind,urgency,idempotency_key,send_after,purpose,subject,message)
   VALUES($1,$2,'email','low',$3,now(),'password_reset','Reset your OpenDuty password','This link expires in 30 minutes. If you did not request it, ignore this message.')`, org, uid, "reset:"+rand.Text())
		return err
	})
}

// The worker creates the secret only when sending. It never enters the queue.
func (tx TenantTx) IssueReset(ctx context.Context, id string) (string, string, error) {
	token := rand.Text()
	var email *string
	err := tx.QueryRow(ctx, `SELECT issue_reset($1,$2)`, id, tokenHash(token)).Scan(&email)
	if err != nil || email == nil {
		return "", "", err
	}
	return *email, token, nil
}

func (s *Store) replacePassword(ctx context.Context, uid, old string, digest []byte, password string) error {
	if len(password) > 200 {
		return errors.New("password exceeds 200 bytes")
	}
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	var ok bool
	err = s.pool.QueryRow(ctx, `SELECT replace_password(nullif($1,'')::uuid,$2,$3,$4)`, uid, old, digest, hash).Scan(&ok)
	if err == nil && !ok {
		return ErrInvalidCredentials
	}
	return err
}

func (s *Store) ResetPassword(ctx context.Context, token, password string) error {
	return s.replacePassword(ctx, "", "", tokenHash(token), password)
}

func (s *Store) ChangePassword(ctx context.Context, uid, current, password string) error {
	var old *string
	if err := s.pool.QueryRow(ctx, `SELECT password_for_change($1)`, uid).Scan(&old); err != nil {
		return err
	}
	if old == nil || !verifyPassword(current, *old) {
		return ErrInvalidCredentials
	}
	return s.replacePassword(ctx, uid, *old, nil, password)
}

// OperatorResetPassword is only for the local administrator command.
func (s *Store) OperatorResetPassword(ctx context.Context, email, password string) error {
	var uid, old string
	err := s.pool.QueryRow(ctx, `SELECT user_id::text,password_hash FROM get_login($1)`, email).Scan(&uid, &old)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNoAccount
	}
	if err != nil {
		return err
	}
	return s.replacePassword(ctx, uid, old, nil, password)
}
