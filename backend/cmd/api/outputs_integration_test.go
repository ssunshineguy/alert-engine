//go:build integration

package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func testOutputs(t *testing.T, a testAPI, sql func(string) string) {
	const rules = "/users/outputs/rules"
	create := func(name, interval, output string, want int) string {
		t.Helper()
		if output != "" {
			output = `,"output":` + output
		}
		raw := fmt.Sprintf(`{"name":"lines","symbols":["LINE/USD"],"condition":{"left":{"indicator":{"name":"%s","interval":"%s"%s}},"op":"gt","right":{"value":0.1}}}`, name, interval, output)
		return a.request(t, "POST", rules, raw, want)
	}
	for _, bad := range []string{`"missing"`, `"macd_signal"`, `""`, `false`, `null`, `1`} {
		if problem := create("bbands", "1day", bad, 400); !strings.Contains(problem, "output") {
			t.Fatal("missing reason for invalid output", problem)
		}
	}
	if problem := create("macd", "1min", `"upper_band"`, 400); !strings.Contains(problem, "macd_signal") {
		t.Fatal("missing line options", problem)
	}
	if problem := create("stoch", "1day", `"not_a_line"`, 400); !strings.Contains(problem, "slow_k, slow_d") {
		t.Fatal("missing STOCH line options", problem)
	}
	if a.request(t, "GET", rules, "", 200) != `{"rules":[]}` {
		t.Fatal("invalid output saved")
	}
	sql(`INSERT INTO alert_engine.t_daily_candle(symbol,date,open,high,low,close,indicators)
 VALUES ('LINE/USD',(now() AT TIME ZONE 'UTC')::date-1,1,1,1,1,
 '{"bbands":0,"bbands?output=upper_band":0.10000000000000001,"bbands?output=middle_band":0,"macd?output=macd":0,"macd?output=macd_signal":1,"stoch?output=slow_k":1,"stoch?output=slow_d":0}');`)
	for _, tc := range []struct{ name, output, expected string }{
		{"bbands", "", "0.10000000000000001"},
		{"bbands", `"upper_band"`, "0.10000000000000001"},
		{"bbands", `"middle_band"`, ""},
		{"macd", "", ""},
		{"macd", `"macd_signal"`, "1"},
		{"stoch", "", "1"},
		{"stoch", `"slow_d"`, ""},
	} {
		body := create(tc.name, "1day", tc.output, 201)
		var created struct {
			ID string `json:"rule_id"`
		}
		if json.Unmarshal([]byte(body), &created) != nil || created.ID == "" {
			t.Fatal("missing rule ID")
		}
		reply := a.request(t, "GET", rules+"/"+created.ID+"/backtest?days=1", "", 200)
		if tc.expected == "" {
			if reply != `{"alerts":[]}` {
				t.Fatal("wrong output line", reply)
			}
		} else if !strings.Contains(reply, `"`+tc.name+`":`+tc.expected) {
			t.Fatalf("incorrect %s %s: %s", tc.name, tc.output, reply)
		}
	}
	if !strings.Contains(a.request(t, "GET", rules, "", 200), `"output":"macd_signal"`) {
		t.Fatal("explicit output not retained")
	}
}
