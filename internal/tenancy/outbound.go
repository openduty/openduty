package tenancy

import (
	"time"

	"github.com/openduty/openduty/internal/sealed"
)

// Outbound credentials use the stable installation secret. The process-local
// fallback for action links cannot be shared with a delivery worker.
func (s *Store) SealOutbound(purpose string, data []byte, ttl time.Duration) ([]byte, error) {
	return sealed.Seal(s.key, "outbound/"+purpose, data, ttl, time.Now())
}
func (s *Store) OpenOutbound(purpose string, data []byte) ([]byte, error) {
	return sealed.Open(s.key, "outbound/"+purpose, data, time.Now())
}
