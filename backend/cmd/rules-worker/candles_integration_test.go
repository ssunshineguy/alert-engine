//go:build integration

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func testMirroredCrossings(t *testing.T, api workerAPI, send func(int, ...testTick)) {
	t.Helper()
	const sma = `{"indicator":{"name":"sma","interval":"1min","time_period":2}}`
	const price = `{"price":{}}`
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	tick := func(second int, value json.Number) testTick {
		return testTick{"EVAL:MIRROR", value, start.Add(time.Duration(second) * time.Second)}
	}
	fall, rise := tick(121, "99"), tick(123, "101")
	cases := []struct {
		user, left, op, right string
		want                  testTick
	}{
		{"sma-up", sma, "crosses_above", price, fall},
		{"price-down", price, "crosses_below", sma, fall},
		{"sma-down", sma, "crosses_below", price, rise},
		{"price-up", price, "crosses_above", sma, rise},
	}
	for _, tc := range cases {
		body := `{"name":"mirror","symbols":["EVAL:MIRROR"],"condition":{"left":` + tc.left + `,"op":"` + tc.op + `","right":` + tc.right + `}}`
		var created struct {
			ID string `json:"rule_id"`
		}
		if err := api.request(http.MethodPost, api.webURL+"/users/"+tc.user+"/rules", []byte(body), http.StatusCreated, &created); err != nil {
			t.Fatal(err)
		}
	}
	send(200, tick(0, "100"), tick(60, "100"), tick(120, "101"), fall, tick(122, "99"), rise, tick(124, "101"))
	for _, tc := range cases {
		got := api.checkAlerts(t, tc.user, time.Unix(0, 0), tc.want)
		if string(got[0].Values.SMA) != "100" {
			t.Fatalf("%s: expected closed SMA 100, got %s", tc.user, got[0].Values.SMA)
		}
	}
}

func prepareStreamCandles(t *testing.T, api workerAPI, send func(int, ...testTick), sql func(string)) func() {
	t.Helper()
	const rule = `{"name":"minute crossing","symbols":["EVAL:BAR","EVAL:OTHER"],"condition":{"all":[
 {"left":{"indicator":{"name":"sma","interval":"1min","time_period":2}},"op":"crosses_above","right":{"value":100}},
 {"left":{"price":{}},"op":"gt","right":{"value":100}}]}}`
	var created, added struct {
		ID string `json:"rule_id"`
	}
	if err := api.request(http.MethodPost, api.webURL+"/users/candles/rules", []byte(rule), http.StatusCreated, &created); err != nil {
		t.Fatal(err)
	}
	midnight := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	tick := func(offset time.Duration, price json.Number) testTick {
		return testTick{"EVAL:BAR", price, midnight.Add(offset)}
	}
	since := time.Unix(0, 0)
	send(200, tick(-7*time.Minute, "150"), tick(-3*time.Minute, "90"), tick(-2*time.Minute, "110"),
		tick(-time.Minute, "102"), tick(-50*time.Second, "109"), tick(-40*time.Second, "91"))
	api.checkAlerts(t, "candles", since)

	crossing := tick(0, "111")
	send(400, crossing, testTick{"EVAL:OTHER", "1", midnight}, testTick{"EVAL:OTHER", "2", midnight.Add(-time.Nanosecond)})
	api.checkAlerts(t, "candles", since)
	sql(`DO $$ BEGIN
 IF EXISTS (SELECT FROM alert_engine.t_stream_state WHERE symbol='EVAL:OTHER')
    OR NOT EXISTS (SELECT FROM alert_engine.t_stream_state WHERE symbol='EVAL:BAR'
                   AND book IS NOT NULL AND price=91 AND tick_dt='2026-01-01 23:59:20Z')
    OR (SELECT count(*) FROM alert_engine.t_candle_stream_1m WHERE symbol='EVAL:BAR') <> 3
    OR EXISTS (SELECT FROM alert_engine.t_candle_stream_1h WHERE symbol='EVAL:BAR') THEN
   RAISE EXCEPTION 'Rejected batch changed candle or tick state';
 END IF;
 END $$;`)
	send(200, tick(-time.Second, "92"))
	api.checkAlerts(t, "candles", since)

	return func() {
		t.Helper()
		send(200, crossing, tick(time.Second, "99"), tick(2*time.Second, "112"))
		alert := api.checkAlerts(t, "candles", since, crossing)[0]
		if alert.RuleID != created.ID || string(alert.Values.SMA) != "101" {
			t.Fatalf("expected a single crossing from SMA 100 to 101 after restart, got %s", alert.Values.SMA)
		}
		sql(`DO $$ BEGIN
 IF NOT EXISTS (SELECT FROM alert_engine.t_candle_stream_1m WHERE symbol='EVAL:BAR' AND candle_dt='2026-01-01 23:59Z'
                AND (open,high,low,close)=(102,109,91,92)
                AND EXISTS (SELECT FROM jsonb_each_text(indicators) WHERE value::numeric=101))
    OR NOT EXISTS (SELECT FROM alert_engine.t_candle_stream_5m WHERE symbol='EVAL:BAR' AND candle_dt='2026-01-01 23:55Z'
                   AND (open,high,low,close)=(90,110,90,92))
    OR NOT EXISTS (SELECT FROM alert_engine.t_candle_stream_1h WHERE symbol='EVAL:BAR' AND candle_dt='2026-01-01 23:00Z'
                   AND (open,high,low,close)=(150,150,90,92)) THEN
   RAISE EXCEPTION 'Wrong closed minute, five-minute or hourly OHLC after restart';
 END IF;
 END $$;`)
		send(200, tick(time.Minute, "88"), tick(2*time.Minute, "116"), tick(3*time.Minute, "95"), tick(3*time.Minute+time.Second, "120"))
		api.checkAlerts(t, "candles", since, crossing)

		// The first tick is still inside the open minute. Only the archived closes 112, 88 and 116 count.
		const historical = `{"name":"archived SMA","symbols":["EVAL:BAR"],"condition":{
 "left":{"indicator":{"name":"sma","interval":"1min","time_period":3}},"op":"gt","right":{"value":105.33333333333333333}}}`
		if err := api.request(http.MethodPost, api.webURL+"/users/archive/rules", []byte(historical), http.StatusCreated, &added); err != nil {
			t.Fatal(err)
		}
		warm := tick(3*time.Minute+2*time.Second, "119")
		send(200, warm)
		immediate := api.checkAlerts(t, "archive", since, warm)[0]
		if immediate.RuleID != added.ID || string(immediate.Values.SMA) != "105.3333333333333333333333333333333333" {
			t.Fatalf("expected rule %s with archived SMA(3) of 316/3, got %s with %s", added.ID, immediate.RuleID, immediate.Values.SMA)
		}
		api.checkAlerts(t, "candles", since, crossing)
		send(200, tick(24*time.Hour, "90"))
		sql(`DO $$ BEGIN
 IF EXISTS (SELECT FROM (
    SELECT min(candle_dt) AS oldest FROM alert_engine.t_candle_stream_1m WHERE symbol='EVAL:BAR'
    UNION ALL SELECT min(candle_dt) FROM alert_engine.t_candle_stream_5m WHERE symbol='EVAL:BAR'
    UNION ALL SELECT min(candle_dt) FROM alert_engine.t_candle_stream_1h WHERE symbol='EVAL:BAR'
 ) AS retained WHERE oldest IS DISTINCT FROM '2026-01-02 00:00Z'::timestamptz) THEN
   RAISE EXCEPTION 'Retention must keep the previous UTC midnight and discard older bars';
 END IF;
 END $$;`)
		api.checkAlerts(t, "candles", since, crossing)
		api.checkAlerts(t, "archive", since, warm)
	}
}

func testLargeBatch(t *testing.T, api workerAPI, send func(int, ...testTick), sql func(string)) {
	t.Helper()
	const rule = `{"name":"large batch","symbols":["EVAL:LOTS"],"condition":{"left":{"price":{}},"op":"gt","right":{"value":100}}}`
	var created struct {
		ID string `json:"rule_id"`
	}
	if err := api.request(http.MethodPost, api.webURL+"/users/large/rules", []byte(rule), http.StatusCreated, &created); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ticks := make([]testTick, 2002)
	for i := range ticks {
		price := json.Number("99")
		if i%2 == 1 {
			price = "101"
		}
		ticks[i] = testTick{"EVAL:LOTS", price, start.Add(time.Duration(i) * time.Minute)}
	}
	send(200, ticks...)
	sql(`DO $$ BEGIN
 IF (SELECT count(*) FROM alert_engine.t_alert WHERE symbol='EVAL:LOTS') <> 1001
    OR (SELECT count(*) FROM alert_engine.t_candle_stream_1m WHERE symbol='EVAL:LOTS') <> 2001
    OR (SELECT count(*) FROM alert_engine.t_candle_stream_5m WHERE symbol='EVAL:LOTS') <> 400
    OR (SELECT count(*) FROM alert_engine.t_candle_stream_1h WHERE symbol='EVAL:LOTS') <> 33 THEN
   RAISE EXCEPTION 'Missing or duplicate rows across statement boundaries';
 END IF;
 END $$;`)
}
