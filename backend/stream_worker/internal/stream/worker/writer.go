package worker

import (
	"context"
	"errors"
	"time"

	"alert-engine/backend/stream_worker/internal/stream"
)

const (
	maxBatch      = 1000
	flushInterval = 100 * time.Millisecond
)

type write struct {
	updates []Update
	ctx     context.Context
	ack     chan error
}

// Once admitted, the caller must learn the transaction outcome even if HTTP disconnects.
func (w *Worker) flush(ctx context.Context, updates []Update) error {
	req := write{updates, ctx, make(chan error, 1)}
	select {
	case <-w.ctx.Done():
		return w.Err()
	case <-ctx.Done():
		return ctx.Err()
	case w.writes <- req:
	}
	select {
	case err := <-req.ack:
		return err
	case <-w.finished:
		return w.Err()
	}
}

func (w *Worker) writer() {
	defer close(w.finished)
	timer := time.NewTicker(flushInterval)
	defer timer.Stop()
	pending := make(map[string]Update)
	count := 0
	drain := func() bool {
		if count == 0 {
			return true
		}
		rows := make([]Update, 0, len(pending))
		for _, u := range pending {
			rows = append(rows, u)
		}
		clear(pending)
		count = 0
		ctx, cancel := context.WithTimeout(w.ctx, 9*time.Second)
		defer cancel()
		for retry := 0; ; retry++ {
			err := w.store.Save(ctx, rows)
			if err == nil {
				return true
			}
			if retry >= 2 || !errors.Is(err, stream.ErrRetry) || ctx.Err() != nil {
				w.stop(err)
				return false
			}
			select {
			case <-ctx.Done():
				w.stop(ctx.Err())
				return false
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	for {
		select {
		case <-timer.C:
			if !drain() {
				return
			}
		case req, ok := <-w.writes:
			if !ok {
				drain()
				return
			}
			if req.ack != nil {
				if !drain() {
					return
				}
				var err error
				if len(req.updates) > 0 {
					err = w.store.Save(req.ctx, req.updates)
				}
				req.ack <- err
				if err != nil && !errors.Is(err, stream.ErrRetry) && !errors.Is(err, stream.ErrInvalid) {
					// An indeterminate commit requires restoring the cache from PostgreSQL.
					w.stop(err)
					return
				}
				continue
			}
			for _, u := range req.updates {
				old := pending[u.Symbol]
				count += 1 + len(u.Bars) + len(u.Alerts)
				old.Symbol, old.State = u.Symbol, u.State
				old.Prune = old.Prune || u.Prune
				old.Bars = append(old.Bars, u.Bars...)
				old.Alerts = append(old.Alerts, u.Alerts...)
				pending[u.Symbol] = old
			}
			if count >= maxBatch && !drain() {
				return
			}
		}
	}
}
