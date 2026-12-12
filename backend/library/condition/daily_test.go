package condition

import (
	"errors"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
)

const (
	priceRule    = `{"left":{"price":{}},"op":"gt","right":{"value":100}}`
	dailyRule    = `{"left":{"price":{}},"op":"lt","right":{"indicator":{"name":"sma","interval":"1day","time_period":14}}}`
	intradayRule = `{"left":{"indicator":{"name":"ema","interval":"5min"}},"op":"lte","right":{"value":0}}`
	fieldRule    = `{"left":{"field":"earnings.earnings.0.surprise_prc"},"op":"gt","right":{"value":0}}`
	newsRule     = `{"news":{}}`
)

func TestResolveMode(t *testing.T) {
	for _, tc := range []struct {
		raw, requested, want, reason string
	}{
		{priceRule, "", "stream", ""},
		{priceRule, "stream", "stream", ""},
		{priceRule, "daily", "daily", ""},
		{dailyRule, "", "daily", ""},
		{dailyRule, "daily", "daily", ""},
		{fieldRule, "", "daily", ""},
		{newsRule, "", "news", ""},
		{newsRule, "news", "news", ""},
		{priceRule, "news", "", "news"},
		{newsRule, "daily", "", "news"},
		{`{"any":[` + newsRule + `,{"all":[` + priceRule + `,` + fieldRule + `,` + dailyRule + `]}]}`, "", "daily", ""},
		{intradayRule, "", "stream", ""},
		{strings.Replace(intradayRule, "5min", "1min", 1), "stream", "stream", ""},
		{strings.Replace(intradayRule, "5min", "1h", 1), "", "stream", ""},
		{`{"any":[` + intradayRule + `,` + strings.Replace(intradayRule, "5min", "1h", 1) + `]}`, "", "stream", ""},
		{priceRule, "manual", "", "mode"},
		{dailyRule, "stream", "", "daily"},
		{fieldRule, "stream", "", "fields"},
		{newsRule, "stream", "", "news"},
		{intradayRule, "daily", "", "Intraday indicators"},
		{`{"any":[` + intradayRule + `,{"all":[` + priceRule + `,` + dailyRule + `]}]}`, "stream", "", "mix"},
		{`{"all":[` + fieldRule + `,` + intradayRule + `]}`, "", "", "mix"},
		{`{"all":[` + intradayRule + `,` + newsRule + `]}`, "", "", "mix"},
		{`{"all":[]}`, "", "", "group"},
	} {
		got, err := ResolveMode([]byte(tc.raw), tc.requested)
		if got != tc.want || (err == nil) != (tc.reason == "") || (err != nil && !strings.Contains(err.Error(), tc.reason)) {
			t.Errorf("ResolveMode(%s, %q) = %q, %v; want %q, reason containing %q", tc.raw, tc.requested, got, err, tc.want, tc.reason)
		}
	}
}

func TestDailyExcludesUnsupportedData(t *testing.T) {
	for _, raw := range []string{newsRule, intradayRule} {
		condition, err := CompileDaily([]byte(`{"any":[` + priceRule + `,` + raw + `]}`))
		if condition != nil || !errors.Is(err, ErrUnsupported) {
			t.Errorf("expected unsupported nested condition %s, got %v, %v", raw, condition, err)
		}
	}
}

func TestDailyIndicators(t *testing.T) {
	const raw = `{"all":[
		{"left":{"indicator":{"name":"TRIX","interval":"1day","time_period":12,"alpha":0.10000000000000001,"flag":true,"series_type":"a&b=c"}},
		 "op":"gt","right":{"indicator":{"name":"trix","interval":"1day","time_period":15}}},
		{"left":{"indicator":{"flag":true,"interval":"1day","name":"trix","series_type":"a&b=c","alpha":0.10000000000000001,"time_period":12}},
		 "op":"lte","right":{"indicator":{"name":"rsi","interval":"1day"}}}]}`
	c, err := CompileDaily([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"trix?alpha=0.10000000000000001&flag=true&series_type=a%26b%3Dc&time_period=12", "trix?time_period=15", "rsi"}
	got := c.Indicators()
	if len(got) != len(want) {
		t.Fatalf("expected %d distinct indicators, got %v", len(want), got)
	}
	for j, i := range got {
		if i.Key() != want[j] {
			t.Errorf("series %d key = %q, want %q", j, i.Key(), want[j])
		}
	}
	got[0].Params["flag"] = "false"
	if c.Indicators()[0].Key() != want[0] {
		t.Fatal("mutating returned parameters changed the condition")
	}
}

func TestIndicatorOutputKeys(t *testing.T) {
	const raw = `{"all":[
		{"left":{"indicator":{"name":"BBANDS","interval":"1day","time_period":14}},
		 "op":"gt","right":{"indicator":{"name":"bbands","interval":"1day","time_period":14,"output":"middle_band"}}},
		{"left":{"indicator":{"name":"bbands","interval":"1day","output":"upper_band","time_period":14}},
		 "op":"gt","right":{"indicator":{"name":"macd","interval":"1day"}}},
		{"left":{"indicator":{"name":"macd","interval":"1day","output":"macd"}},
		 "op":"gt","right":{"indicator":{"name":"stoch","interval":"1day","output":"slow_k"}}},
		{"left":{"indicator":{"name":"maxindex","interval":"1day"}},
		 "op":"gt","right":{"indicator":{"name":"maxindex","interval":"1day","output":"maxidx"}}}]}`
	rule, err := CompileDaily([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"bbands?output=upper_band&time_period=14", "bbands?output=middle_band&time_period=14", "macd?output=macd", "stoch?output=slow_k", "maxindex?output=maxidx"}
	got := rule.Indicators()
	if len(got) != len(want) {
		t.Fatalf("want %d distinct series, got %v", len(want), got)
	}
	for n, i := range got {
		if i.Key() != want[n] {
			t.Errorf("series %d key = %q, want %q", n, i.Key(), want[n])
		}
	}
}

func TestIndicatorOutputValidation(t *testing.T) {
	for _, name := range []string{"sma", "ema", "rsi", "roc", "macd", "bbands", "stoch", "stochf", "stochrsi", "maxindex", "atr"} {
		raw := func(output string) []byte {
			return []byte(`{"left":{"value":0},"op":"gt","right":{"indicator":{"name":"` + name + `","interval":"1day","output":` + output + `}}}`)
		}
		bad := []string{`""`, `" "`, `"datetime"`, `null`, `0`, `true`, `[]`, `{}`, `"unknown"`}
		for _, output := range bad {
			if _, err := ResolveMode(raw(output), ""); err == nil || !strings.Contains(err.Error(), "indicator.output") {
				t.Errorf("creating %s with output %s: %v", name, output, err)
			}
			if _, err := CompileDaily(raw(output)); err == nil {
				t.Errorf("compiled %s with output %s", name, output)
			}
		}
		for _, output := range IndicatorOutputs(name) {
			if _, err := ResolveMode(raw(`"`+output+`"`), ""); err != nil {
				t.Errorf("rejected %s output %q: %v", name, output, err)
			}
		}
	}
}

func TestDailyIndicatorParameters(t *testing.T) {
	for _, attr := range []string{
		`"name":"price","interval":"1day"`, `"name":"time_series","interval":"1day"`,
		`"name":"../sma","interval":"1day"`, `"name":"foo?symbol=BTC","interval":"1day"`, `"name":"sma"`, `"name":"sma","interval":"1week"`,
		`"name":"sma","interval":"1day","time_period":0`, `"name":"sma","interval":"1day","time_period":"20"`,
		`"name":"rsi","interval":"1day","foo&symbol":"X"`, `"name":"sma","interval":"1day","p":null`,
		`"name":"sma","interval":"1day","p":[]`, `"name":"sma","interval":"1day","p":{}`,
	} {
		raw := []byte(`{"left":{"indicator":{` + attr + `}},"op":"gt","right":{"value":0}}`)
		if _, err := CompileDaily(raw); err == nil {
			t.Errorf("invalid daily parameters accepted: %s", attr)
		}
		if _, err := ResolveMode(raw, ""); err == nil {
			t.Errorf("invalid parameters accepted at creation: %s", attr)
		}
	}
	for _, key := range []string{"symbol", "INTERVAL", "APIkey", "outputsize", "start_date", "end_date", "order", "format", "timezone", "exchange"} {
		raw := []byte(`{"left":{"indicator":{"name":"sma","interval":"1day","` + key + `":"external"}},"op":"gt","right":{"value":0}}`)
		if _, err := ResolveMode(raw, ""); err == nil || !strings.Contains(err.Error(), "reserved") || strings.Contains(err.Error(), "external") {
			t.Errorf("reserved parameter %q, got %v", key, err)
		}
	}
}

func TestDailyObservation(t *testing.T) {
	const crossing = `{"left":{"indicator":{"name":"sma","interval":"1day","time_period":10}},"op":"crosses_above","right":{"indicator":{"name":"sma","interval":"1day","time_period":20}}}`
	c, err := CompileDaily([]byte(`{"all":[` + priceRule + `,{"any":[` + crossing + `,` + dailyRule + `]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	above := Observation{Price: decimal.NewFromInt(101), Indicators: map[string]decimal.Decimal{
		"sma?time_period=10": decimal.RequireFromString("0.10000000000000001"),
		"sma?time_period=20": decimal.RequireFromString("0.1"),
	}}
	before := Observation{Price: decimal.NewFromInt(99), Indicators: map[string]decimal.Decimal{
		"sma?time_period=10": decimal.NewFromInt(10),
		"sma?time_period=20": decimal.NewFromInt(10),
	}}
	if c.MatchDaily(above, nil) || c.MatchDaily(above, &above) || !c.MatchDaily(above, &before) {
		t.Fatal("expected a single crossing from equality")
	}
	delete(before.Indicators, "sma?time_period=10")
	if c.MatchDaily(above, &before) {
		t.Fatal("missing previous value treated as zero")
	}
	before.Indicators["sma?time_period=10"] = decimal.NewFromInt(10)
	delete(above.Indicators, "sma?time_period=20")
	if c.MatchDaily(above, &before) {
		t.Fatal("missing current value treated as zero")
	}
	above.Indicators["sma?time_period=14"] = decimal.NewFromInt(102)
	if !c.MatchDaily(above, nil) {
		t.Fatal("missing data in one branch suppressed a true sibling")
	}
	above.Price = decimal.NewFromInt(100)
	if c.MatchDaily(above, nil) {
		t.Fatal("false outer price comparison ignored")
	}
}

func TestDailyFields(t *testing.T) {
	const path = "earnings.earnings.0.surprise_prc"
	const cross = `{"left":{"price":{}},"op":"crosses_above","right":{"field":"earnings.earnings.0.surprise_prc"}}`
	rule, err := CompileDaily([]byte(`{"any":[` + fieldRule + `,` + cross + `]}`))
	if err != nil || len(rule.Fields()) != 1 {
		t.Fatal("expected one field", err)
	}
	now := Observation{Price: decimal.NewFromInt(1)}
	if rule.MatchDaily(now, &Observation{}) {
		t.Fatal("missing field matched")
	}
	now.Fields = map[string]decimal.Decimal{path: decimal.Zero}
	if rule.MatchDaily(now, &Observation{}) || !rule.MatchDaily(now, &Observation{Fields: now.Fields}) {
		t.Fatal("missing and zero must be distinct")
	}
	for _, bad := range []string{"api_usage.current_usage", "../statistics.x", "statistics?key=x.value", "earnings..eps", "earnings"} {
		if _, err := CompileDaily([]byte(strings.Replace(fieldRule, path, bad, 1))); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
