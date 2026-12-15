package timerq

import (
	"context"
	"time"
)

// WithRenewal keeps a slow handler's lease current while it runs, up to a
// hard deadline. Renew uses a separate tenant transaction. The heartbeat
// must stop before completion or retry touches the row.
func WithRenewal(h Handler, timeout time.Duration) Handler {
	return func(ctx context.Context, handle Handle) (Outcome, error) {
		work, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		renew, stop := context.WithCancel(work)
		defer stop()
		done := make(chan error, 1)
		go func() {
			tick := time.NewTicker(max(time.Millisecond, handle.w.Lease/3))
			defer tick.Stop()
			for {
				select {
				case <-renew.Done():
					done <- nil
					return
				case <-tick.C:
					if err := handle.Renew(renew, handle.w.Lease); err != nil {
						if renew.Err() != nil {
							done <- nil
							return
						}
						cancel()
						done <- err
						return
					}
				}
			}
		}()
		out, err := h(work, handle)
		stop()
		if renewalErr := <-done; renewalErr != nil {
			return Done, renewalErr
		}
		if err == nil {
			err = work.Err()
		}
		return out, err
	}
}
