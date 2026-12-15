package tenancy

import (
	"context"
	"time"
)

func (s *Store) PurgeExpiredAuth(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := s.pool.Exec(ctx, "SELECT purge_expired_auth()")
	return err
}

func (s *Store) PurgeDeliveryHistory(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// Commit each batch before locking the next.
	for range 10 {
		var removed int
		if err := s.pool.QueryRow(ctx, "SELECT purge_delivery_history()").Scan(&removed); err != nil {
			return err
		}
		if removed < 500 {
			break
		}
	}
	return nil
}
