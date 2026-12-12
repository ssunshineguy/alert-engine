//go:build integration

package main

import (
	"context"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"alert-engine/backend/library/condition"
	"alert-engine/backend/library/marketdata"
	"alert-engine/backend/stream_worker/internal/stream"
	"alert-engine/backend/stream_worker/internal/stream/candle"
	"alert-engine/backend/stream_worker/internal/stream/repository"
	"alert-engine/backend/stream_worker/internal/stream/worker"
)

type blockedHistory struct{ calls int }

func (h *blockedHistory) Load(context.Context, string, string, time.Time, int) ([]candle.Bar, error) {
	h.calls++
	return nil, marketdata.ErrLimit
}

func testBacklogRestart(t *testing.T, ctx context.Context, api workerAPI, store repository.Store, sql func(string)) {
	t.Helper()
	const symbol = "REPLAY"
	const id = "00000000-0000-4000-8000-000000000022"
	const expr = `{"all":[{"left":{"price":{}},"op":"gt","right":{"value":100}},{"left":{"indicator":{"name":"sma","interval":"1min","time_period":1}},"op":"gt","right":{"value":100}}]}`
	sql(`INSERT INTO alert_engine.t_user(login) VALUES ('replay');
 INSERT INTO alert_engine.t_rule(id,user_id,mode,name,symbols,condition)
 SELECT '` + id + `',id,'stream','replay',ARRAY['REPLAY'],'` + expr + `' FROM alert_engine.t_user WHERE login='replay';
 INSERT INTO alert_engine.t_candle_stream_1m(symbol,candle_dt,open,high,low,close)
 VALUES('REPLAY','2026-01-01 09:59Z',101,101,101,101);`)
	rule, err := condition.Compile([]byte(expr))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	h := &blockedHistory{}
	run := func(start time.Time, prices ...int64) worker.State {
		t.Helper()
		w := worker.New(ctx, store, h, func() time.Time { return at.Add(time.Hour) })
		w.Reload(nil, []worker.Rule{{ID: id, Symbols: []string{symbol}, Condition: rule}})
		for i, p := range prices {
			stamp := start.Add(time.Duration(i) * time.Second)
			if err := w.Live(ctx, []stream.Tick{{Symbol: symbol, Timestamp: stamp, ReceivedAt: stamp, Price: decimal.NewFromInt(p)}}); err != nil {
				w.Close()
				t.Fatal(err)
			}
		}
		w.Close()
		state, err := store.Restore(ctx, symbol)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	if state := run(at, 99); state.Pending != nil || h.calls != 0 {
		t.Fatal("stored SMA window should avoid REST")
	}
	gap := at.Add(2 * time.Minute)
	state := run(gap, 99, 109, 98)
	if state.Pending == nil || len(state.Pending.Ticks) != 3 || h.calls != 1 {
		t.Fatal("expected a durable backlog after quota exhaustion")
	}
	api.checkAlerts(t, "replay", time.Unix(0, 0))
	sql(`INSERT INTO alert_engine.t_candle_stream_1m(symbol,candle_dt,open,high,low,close)
 VALUES('REPLAY','2026-01-01 10:01Z',104,104,104,104);`)
	if state := run(gap); state.Pending != nil || h.calls != 1 {
		t.Fatal("restart must fill the gap from PostgreSQL without another quote")
	}
	run(gap.Add(6*time.Second), 98)
	api.checkAlerts(t, "replay", time.Unix(0, 0), testTick{symbol, "109", gap.Add(time.Second)})
	sql(`UPDATE alert_engine.t_rule SET deleted_dt=now() WHERE name='replay';`)
}
