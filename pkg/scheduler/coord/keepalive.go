package coord

import (
	"context"
	"time"
)

// DefaultRenewEvery is the renewal interval used when none is given; it is a
// third of the 30 second lease lifetime.
const DefaultRenewEvery = 10 * time.Second

// KeepLease renews lease every interval (zero means DefaultRenewEvery) until
// the returned stop function is called or ctx ends. When a renewal fails the
// lease is lost: onLost is called with the error and the renewal stops, so the
// caller can abort the work the lease protected.
func KeepLease(ctx context.Context, lease Lease, every time.Duration, onLost func(error)) (stop func()) {
	if every <= 0 {
		every = DefaultRenewEvery
	}
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				if err := lease.Renew(ctx); err != nil {
					onLost(err)
					return
				}
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}
