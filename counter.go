package main

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"
)

// counter counts visits in memory and writes them to the store once per interval, so the
// database gets at most one write per pod per interval, whatever the traffic.
type counter struct {
	pending  atomic.Int64 // visits not written yet
	inflight atomic.Int64 // visits of the write that runs now
	total    atomic.Int64 // total in the store after the last flush or read
}

// Hit counts one visit and returns the count to show.
func (c *counter) Hit() int64 {
	p := c.pending.Add(1)
	return c.total.Load() + c.inflight.Load() + p
}

// Flush writes the pending visits in one statement. With nothing pending it only reads the
// total, so the page also shows the visits of the other pods. On an error the visits stay
// pending for the next flush.
func (c *counter) Flush(ctx context.Context, s Store) error {
	n := c.pending.Swap(0)
	if n == 0 {
		t, err := s.Total(ctx)
		if err == nil {
			c.total.Store(t)
		}
		return err
	}
	c.inflight.Store(n)
	t, err := s.Add(ctx, n)
	if err != nil {
		c.pending.Add(n)
		c.inflight.Store(0)
		return err
	}
	c.total.Store(t)
	c.inflight.Store(0)
	return nil
}

// flushLoop flushes every interval until stop closes, then once more. It closes done when
// it has returned.
func (c *counter) flushLoop(s Store, every time.Duration, stop <-chan struct{}, done chan<- struct{}, log *slog.Logger) {
	defer close(done)
	t := time.NewTicker(every)
	defer t.Stop()
	flush := func(last bool) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.Flush(ctx, s); err != nil {
			if last {
				log.Warn("last flush failed, visits lost", "err", err, "pending", c.pending.Load())
			} else {
				log.Warn("flush failed, will retry", "err", err, "pending", c.pending.Load())
			}
		}
	}
	for {
		select {
		case <-t.C:
			flush(false)
		case <-stop:
			flush(true)
			return
		}
	}
}
