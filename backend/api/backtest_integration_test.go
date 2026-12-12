//go:build integration

package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func testBacktest(t *testing.T, a testAPI, sql func(string) string) {
	const rules = "/users/backtest/rules"
	create := func(symbols, condition string) string {
		t.Helper()
		body := `{"name":"test","symbols":` + symbols + `,"condition":` + condition + `}`
		raw := a.request(t, "POST", rules, body, 201)
		var created struct {
			ID string `json:"rule_id"`
		}
		if err := json.Unmarshal([]byte(raw), &created); err != nil || created.ID == "" {
			t.Fatalf("missing backtest rule ID: %v", err)
		}
		return rules + "/" + created.ID + "/backtest?days="
	}

	type expected struct {
		symbol     string
		age        int
		price, sma string
	}
	today, err := time.Parse(time.DateOnly, sql(`SELECT (now() AT TIME ZONE 'UTC')::date;`))
	if err != nil {
		t.Fatal(err)
	}
	check := func(path string, want ...expected) {
		t.Helper()
		body := a.request(t, "GET", path, "", 200)
		var result struct {
			Alerts []struct {
				Symbol string                     `json:"symbol"`
				Date   string                     `json:"triggered_at"`
				Values map[string]json.RawMessage `json:"values"`
			} `json:"alerts"`
		}
		if err := json.Unmarshal([]byte(body), &result); err != nil || result.Alerts == nil || len(result.Alerts) != len(want) {
			t.Fatalf("expected %d historical alerts, got %s", len(want), body)
		}
		for i, w := range want {
			date := today.AddDate(0, 0, -w.age).Format(time.DateOnly)
			got := result.Alerts[i]
			if got.Symbol != w.symbol || got.Date != date || string(got.Values["price"]) != w.price || string(got.Values["sma"]) != w.sma {
				t.Fatalf("firing %d: want %s on %s at %s with SMA %q, got %s", i, w.symbol, date, w.price, w.sma, body)
			}
		}
	}

	const crossing = `{"left":{"price":{}},"op":"crosses_above","right":{"indicator":{"name":"sma","interval":"1day","time_period":2}}}`
	path := create(`["X/USD","Y/USD"]`, crossing) + "30"
	sql(`WITH samples AS (
 SELECT symbol, (now() AT TIME ZONE 'UTC')::date - age AS day, sma,
 CASE WHEN symbol='X/USD' AND age IN (30,6,0) THEN 0.10000000000000001
      WHEN symbol='Y/USD' AND age IN (21,3,0) THEN 11 ELSE sma END AS price
 FROM (VALUES ('X/USD',0.1),('Y/USD',10)) AS symbols(symbol,sma)
 CROSS JOIN generate_series(0,31) AS days(age)
 )
 INSERT INTO alert_engine.t_daily_candle(symbol,date,open,high,low,close,indicators)
 SELECT symbol,day,price,price,price,price,jsonb_build_object('sma?time_period=2',sma) FROM samples;
 INSERT INTO alert_engine.t_daily_state(rule_id,symbol,date,matched)
 SELECT r.id,'X/USD','2000-01-01',true FROM alert_engine.t_rule r JOIN alert_engine.t_user u ON r.user_id=u.id
 WHERE u.login='backtest';
 INSERT INTO alert_engine.t_alert(rule_id,symbol,triggered_dt,triggered_extra_ns,detected_dt,price)
 SELECT rule_id,symbol,'2000-01-02 00:00Z',0,'2000-01-02 00:01Z',42
 FROM alert_engine.t_daily_state WHERE symbol='X/USD';`)
	const snapshot = `SELECT
 (SELECT jsonb_agg(a ORDER BY a.id) FROM alert_engine.t_alert a),
 (SELECT jsonb_agg(s ORDER BY s.rule_id,s.symbol) FROM alert_engine.t_daily_state s);`
	before := sql(snapshot)
	for range 2 {
		check(path,
			expected{"X/USD", 30, "0.10000000000000001", "0.1"},
			expected{"Y/USD", 21, "11", "10"},
			expected{"X/USD", 6, "0.10000000000000001", "0.1"},
			expected{"Y/USD", 3, "11", "10"})
		if sql(snapshot) != before {
			t.Fatal("backtest changed saved alerts or daily evaluation state")
		}
	}

	sql(`INSERT INTO alert_engine.t_fundamental(symbol,endpoint,payload,fetched_dt) VALUES
 ('X/USD','statistics','{"statistics":{"valuations_metrics":{"trailing_pe":19.99}}}',now()),
 ('X/USD','earnings','{"earnings":[{"surprise_prc":0.10000000000000001}]}',now())`)
	const combined = `{"all":[{"left":{"field":"statistics.valuations_metrics.trailing_pe"},"op":"lt","right":{"value":20}},{"left":{"price":{}},"op":"gte","right":{"field":"earnings.earnings.0.surprise_prc"}}]}`
	got := a.request(t, "GET", create(`["X/USD"]`, combined)+"30", "", 200)
	if strings.Count(got, `"earnings.earnings.0.surprise_prc":0.10000000000000001`) != 2 || strings.Count(got, `"statistics.valuations_metrics.trailing_pe":19.99`) != 2 {
		t.Fatal(got)
	}
	check(create(`["X/USD"]`, strings.Replace(combined, "earnings.0", "earnings.9", 1)) + "30")
	if sql(snapshot) != before {
		t.Fatal("field backtest changed live state")
	}
	const price = `{"left":{"price":{}},"op":"gt","right":{"value":10}}`
	const intraday = `{"left":{"indicator":{"name":"sma","interval":"5min"}},"op":"gt","right":{"value":10}}`
	a.request(t, "GET", create(`["EVAL:A"]`, price)+"30", "", 400)
	a.request(t, "GET", create(`["X/USD"]`, intraday)+"30", "", 400)
	a.request(t, "GET", create(`["MISSING/USD"]`, price)+"30", "", 503)

	sql(`INSERT INTO alert_engine.t_daily_candle(symbol,date,open,high,low,close)
 VALUES ('SINGLE/USD',(now() AT TIME ZONE 'UTC')::date-1,11,11,11,11);`)
	const single = `["SINGLE/USD"]`
	const crossPrice = `{"left":{"price":{}},"op":"crosses_above","right":{"value":10}}`
	check(create(single, price)+"1", expected{"SINGLE/USD", 1, "11", ""})
	oneDay := create(single, crossPrice) + "1"
	a.request(t, "GET", oneDay, "", 503)
	sql(`INSERT INTO alert_engine.t_daily_candle(symbol,date,open,high,low,close)
 VALUES ('SINGLE/USD',(now() AT TIME ZONE 'UTC')::date-2,10,10,10,10);`)
	check(oneDay, expected{"SINGLE/USD", 1, "11", ""})
}
