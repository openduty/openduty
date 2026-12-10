package tenancy

import "context"

// EnqueueShiftReminders queues a reminder for every shift that begins within its person's lead
// time and returns how many were new. It is idempotent, so the timer can call it every minute.
func (s *Store) EnqueueShiftReminders(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT enqueue_shift_reminders()`).Scan(&n)
	return n, err
}
