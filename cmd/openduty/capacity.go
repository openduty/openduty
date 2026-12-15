package main

import (
	"context"
	"fmt"
	"os"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/tenancy"
)

// Each role uses its own ceiling even if the primary DSN sets pool_max_conns.
func reservedPool(ctx context.Context, url, key string, def, minSize int) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	n := def
	if raw := os.Getenv(key); raw != "" {
		n, err = strconv.Atoi(raw)
		if err != nil || n < minSize || n > 1024 {
			return nil, fmt.Errorf("%s must be between %d and 1024", key, minSize)
		}
	}
	cfg.MaxConns = int32(n)
	cfg.MinConns = 0
	cfg.MinIdleConns = 0
	return pgxpool.NewWithConfig(ctx, cfg)
}

func configureBudgets(s *tenancy.Store) error {
	var b tenancy.Budgets
	for key, dst := range map[string]*int{"LOGIN_CLIENT": &b.LoginClient, "LOGIN_ACCOUNT": &b.LoginAccount, "INGEST_ORG": &b.IngestOrg, "INGEST_SERVICE": &b.IngestService} {
		name := "OPENDUTY_" + key + "_PER_MINUTE"
		if raw := os.Getenv(name); raw != "" {
			v, err := strconv.ParseInt(raw, 10, 32)
			if err != nil || v < 1 {
				return fmt.Errorf("%s must be a positive integer", name)
			}
			*dst = int(v)
		}
	}
	s.SetBudgets(b)
	return nil
}
