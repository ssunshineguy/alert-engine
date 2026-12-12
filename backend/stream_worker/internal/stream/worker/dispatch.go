package worker

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"alert-engine/backend/library/condition"
	"alert-engine/backend/stream_worker/internal/stream"
)

type Worker struct {
	ctx      context.Context
	stop     context.CancelCauseFunc
	store    Store
	history  History
	now      func() time.Time
	mu       sync.RWMutex
	routes   map[string]*route
	rules    map[string]Rule
	changed  chan struct{}
	eval     chan struct{}
	writes   chan write
	finished chan struct{}
	warmers  chan struct{}
	Sync     func(context.Context) error
}

type route struct {
	plan     atomic.Pointer[ruleset]
	inbox    chan job
	draining chan struct{}
	done     chan struct{}
}

type job struct {
	ctx   context.Context
	ticks []tick
	plan  *ruleset
	batch *batch
}

type result struct {
	update Update
	err    error
}

// All participating instruments wait for one decision, including on an invalid suffix.
type batch struct {
	replies   chan result
	done      chan struct{}
	committed bool
}

func New(ctx context.Context, store Store, history History, now func() time.Time) *Worker {
	run, stop := context.WithCancelCause(ctx)
	w := &Worker{
		ctx: run, stop: stop, store: store, history: history, now: now,
		routes: make(map[string]*route), rules: make(map[string]Rule),
		changed: make(chan struct{}, 1), eval: make(chan struct{}, 1),
		writes: make(chan write, maxBatch), finished: make(chan struct{}),
		warmers: make(chan struct{}, 8),
	}
	go w.writer()
	return w
}

func (w *Worker) Done() <-chan struct{}    { return w.ctx.Done() }
func (w *Worker) Err() error               { return context.Cause(w.ctx) }
func (w *Worker) Changes() <-chan struct{} { return w.changed }

func (w *Worker) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, r := range w.routes {
		close(r.draining)
		close(r.inbox)
	}
	for _, r := range w.routes {
		<-r.done
	}
	close(w.writes)
	<-w.finished
	w.stop(context.Canceled)
}

func (w *Worker) Symbols(context.Context) ([]string, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	out := make([]string, 0, len(w.routes))
	for symbol := range w.routes {
		if !strings.HasPrefix(symbol, "EVAL:") {
			out = append(out, symbol)
		}
	}
	return out, nil
}

// Reload replaces a full snapshot on startup or reconnect. Otherwise only
// the symbols touched by the notified rule IDs get a new immutable index.
func (w *Worker) Reload(ids []string, active []Rule) {
	w.mu.Lock()
	defer w.mu.Unlock()
	edits := make(map[string]map[string]*condition.Condition)
	edit := func(symbol string) map[string]*condition.Condition {
		if edits[symbol] == nil {
			if r := w.routes[symbol]; r != nil {
				edits[symbol] = maps.Clone(r.plan.Load().rules)
			} else {
				edits[symbol] = make(map[string]*condition.Condition)
			}
		}
		return edits[symbol]
	}
	if ids == nil {
		for symbol := range w.routes {
			edits[symbol] = make(map[string]*condition.Condition)
		}
		clear(w.rules)
	} else {
		for _, id := range ids {
			for _, symbol := range w.rules[id].Symbols {
				delete(edit(symbol), id)
			}
			delete(w.rules, id)
		}
	}
	for _, r := range active {
		w.rules[r.ID] = r
		for _, symbol := range r.Symbols {
			edit(symbol)[r.ID] = r.Condition
		}
	}
	changed, removed := false, false
	for symbol, rules := range edits {
		r := w.routes[symbol]
		if len(rules) == 0 {
			if r != nil {
				close(r.draining)
				close(r.inbox)
				<-r.done
				delete(w.routes, symbol)
				changed, removed = true, true
			}
			continue
		}
		plan := compile(rules)
		if r == nil {
			r = &route{inbox: make(chan job, 64), draining: make(chan struct{}), done: make(chan struct{})}
			w.routes[symbol] = r
			r.plan.Store(plan)
			go w.run(r, symbol)
			changed = true
		} else {
			r.plan.Store(plan)
		}
	}
	// Restore must see the final live update even if a rule is recreated immediately.
	if removed {
		if err := w.flush(w.ctx, nil); err != nil {
			w.stop(err)
			return
		}
	}
	if changed {
		select {
		case w.changed <- struct{}{}:
		default:
		}
	}
}

func (w *Worker) run(r *route, symbol string) {
	defer close(r.done)
	var state instrument
	var wake <-chan time.Time
	// An idle symbol may still owe alerts from before the restart.
	initial := r.plan.Load()
	if w.history != nil && len(initial.indicators) > 0 && !strings.HasPrefix(symbol, "EVAL:") {
		if saved, err := w.store.Restore(w.ctx, symbol); err == nil {
			state.State = saved
			if saved.Pending != nil {
				state.usePlan(initial)
				w.retryHistory(&state, symbol)
			}
		} else {
			stream.Logger(w.ctx).Warn("Will restore stream state on the first quote")
		}
	}
	for {
		if state.Pending == nil {
			wake = nil
		} else if wake == nil {
			now := time.Now()
			wake = time.After(nextMinute(now).Sub(now))
		}
		var j job
		select {
		case <-wake:
			wake = nil
			state.usePlan(r.plan.Load())
			w.retryHistory(&state, symbol)
			continue
		case incoming, ok := <-r.inbox:
			if !ok {
				return
			}
			j = incoming
		}
		if w.ctx.Err() != nil {
			return
		}
		first := j.ticks[0]
		if j.batch == nil && !first.ReceivedAt.IsZero() && first.Timestamp.Before(first.ReceivedAt.Truncate(time.Minute)) {
			if err := w.correct(&state, j.plan, first); err != nil {
				stream.Logger(w.ctx).Warn("Could not correct stream candle")
			}
			continue
		}
		next, u, err := w.applyJob(state, j, r.draining)
		if j.batch != nil {
			j.batch.replies <- result{u, err}
			<-j.batch.done
			if j.batch.committed {
				state = next
			}
			continue
		}
		if err != nil {
			stream.Logger(w.ctx).Warn("Live tick processing failed")
			if !errors.Is(err, stream.ErrOrder) && !errors.Is(err, stream.ErrInvalid) {
				return
			}
			continue
		}
		select {
		case w.writes <- write{updates: []Update{u}}:
			state = next
		case <-w.ctx.Done():
		}
	}
}

func (w *Worker) retryHistory(state *instrument, symbol string) {
	next := *state
	u := Update{Symbol: symbol}
	if err := w.resume(w.ctx, &next, &u); err != nil || next.Pending != nil {
		return
	}
	u.State = next.State
	select {
	case w.writes <- write{updates: []Update{u}}:
		*state = next
	case <-w.ctx.Done():
	}
}

// Retry the same live quote before advancing this symbol. apply reads storage
// but only returns tentative state. HTTP batches report failures to their caller.
func (w *Worker) applyJob(state instrument, j job, draining <-chan struct{}) (instrument, Update, error) {
	for attempt := 0; ; attempt++ {
		next, update, err := state.apply(j.ctx, w, j.plan, j.ticks)
		if err == nil || j.batch != nil || errors.Is(err, stream.ErrOrder) || errors.Is(err, stream.ErrInvalid) || j.ctx.Err() != nil {
			return next, update, err
		}
		// A broken symbol must not cancel the shared writer. Keep its bounded
		// queue in order while active, but allow removal and shutdown to finish.
		var stop <-chan struct{}
		if attempt >= 2 {
			stop = draining
			if attempt == 2 {
				stream.Logger(j.ctx).Warn("Live quote waiting for storage recovery")
			}
		}
		select {
		case <-j.ctx.Done():
			return state, Update{}, j.ctx.Err()
		case <-stop:
			return state, Update{}, err
		case <-time.After(100 * time.Millisecond << min(attempt, 4)):
		}
	}
}

func (w *Worker) correct(s *instrument, plan *ruleset, t tick) error {
	if err := w.flush(w.ctx, nil); err != nil {
		return err
	}
	state := s.State
	if s.plan == nil && s.Timestamp.IsZero() {
		var err error
		state, err = w.store.Restore(w.ctx, t.Symbol)
		if err != nil {
			return err
		}
	}
	if state.Timestamp.IsZero() || t.Timestamp.Before(Cutoff(state.Timestamp)) {
		return nil
	}
	history, err := w.store.Candles(w.ctx, t.Symbol, time.Time{})
	if err != nil {
		return err
	}
	state.Book = state.Book.Snapshot()
	bars := state.Book.Correct(t.Timestamp, t.Price, history)
	// Preserve matches while a history outage leaves no studies to correct.
	if state.Pending == nil && len(state.Book.Studies) != 0 {
		current := condition.Observation{Price: state.Price, Indicators: state.Book.Values()}
		state.Matches = maps.Clone(state.Matches)
		for id := range state.Matches {
			if rule := plan.rules[id]; rule != nil && len(rule.Indicators()) != 0 {
				state.Matches[id] = rule.MatchStream(current, nil, nil)
			}
		}
	}
	if err = w.flush(w.ctx, []Update{{Symbol: t.Symbol, State: state, Bars: bars}}); err != nil {
		return err
	}
	s.State = state
	if state.Pending != nil {
		s.usePlan(plan)
	}
	return nil
}

// Cutoff is the first retained timestamp, relative to the symbol clock.
func Cutoff(at time.Time) time.Time { return at.UTC().Truncate(24*time.Hour).AddDate(0, 0, -1) }

func valid(t stream.Tick) bool {
	return strings.TrimSpace(t.Symbol) != "" && !strings.ContainsRune(t.Symbol, 0) && len(t.Symbol) <= 1024 && t.Price.Exponent() >= -16383 && t.Price.Exponent() <= 131071
}

// Live returns after bounded admission. A feed disconnect must not cancel an admitted tick.
func (w *Worker) Live(ctx context.Context, ticks []stream.Tick) error {
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	for _, t := range ticks {
		if !valid(t) || t.ReceivedAt.IsZero() {
			return stream.ErrInvalid
		}
		r := w.routes[t.Symbol]
		if r == nil {
			continue
		}
		select {
		case r.inbox <- job{ctx: w.ctx, ticks: []tick{{Tick: t}}, plan: r.plan.Load()}:
		case <-ctx.Done():
			return ctx.Err()
		case <-w.ctx.Done():
			return w.Err()
		}
	}
	return nil
}

// Process serializes HTTP batches, while live symbols outside a batch keep running.
func (w *Worker) Process(ctx context.Context, ticks []stream.Tick) error {
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
	}
	if len(ticks) == 0 {
		return nil
	}
	groups := make(map[string][]tick)
	for i, t := range ticks {
		if !valid(t) {
			return stream.ErrInvalid
		}
		groups[t.Symbol] = append(groups[t.Symbol], tick{t, i})
	}
	if w.Sync != nil {
		if err := w.Sync(ctx); err != nil {
			return err
		}
	}
	select {
	case w.eval <- struct{}{}:
		defer func() { <-w.eval }()
	case <-ctx.Done():
		return ctx.Err()
	case <-w.ctx.Done():
		return w.Err()
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	b := &batch{replies: make(chan result, len(groups)), done: make(chan struct{})}
	defer close(b.done)
	updates := make([]Update, 0, len(groups))
	for symbol, group := range groups {
		r := w.routes[symbol]
		if r == nil {
			// An untracked symbol still has ordering and candle state, but no permanent goroutine.
			_, u, err := new(instrument).apply(ctx, w, &ruleset{}, group)
			b.replies <- result{update: u, err: err}
			continue
		}
		select {
		case r.inbox <- job{ctx, group, r.plan.Load(), b}:
		case <-ctx.Done():
			return ctx.Err()
		case <-w.ctx.Done():
			return w.Err()
		}
	}
	var failure error
	for range groups {
		select {
		case res := <-b.replies:
			if res.err != nil {
				var curr, prev stream.OrderError
				if failure == nil || errors.As(res.err, &curr) && errors.As(failure, &prev) && curr.Index < prev.Index {
					failure = res.err
				}
			}
			updates = append(updates, res.update)
		case <-ctx.Done():
			return ctx.Err()
		case <-w.ctx.Done():
			return w.Err()
		}
	}
	if failure != nil {
		return failure
	}
	if err := w.flush(ctx, updates); err != nil {
		return err
	}
	b.committed = true
	return nil
}
