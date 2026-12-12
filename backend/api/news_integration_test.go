//go:build integration

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"alert-engine/backend/library/marketdata"
	"alert-engine/backend/news_worker/news"
)

type newsTransport func(*http.Request) (*http.Response, error)

func (f newsTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testNews(t *testing.T, a testAPI, sql func(string) string, dir, address string) {
	if got := a.request(t, "GET", "/metrics?mode=news", "", 200); got != `{"metrics":[]}` {
		t.Fatal(got)
	}
	const rules = "/users/releases/rules"
	const history = "/users/releases/alerts?since=2000-01-01T00:00:00Z"
	const raw = `{"name":"Publications","mode":"news","symbols":["AAPL","MSFT"],"condition":{"news":{}}}`
	for _, bad := range []string{strings.Replace(raw, "AAPL", "EVAL:A", 1), strings.Replace(raw, `"mode":"news"`, `"mode":"daily"`, 1), strings.Replace(raw, `"news":{}`, `"news":{"x":1}`, 1)} {
		a.request(t, "POST", rules, bad, 400)
	}
	var created struct {
		ID string `json:"rule_id"`
	}
	if json.Unmarshal([]byte(a.request(t, "POST", rules, raw, 201)), &created) != nil || created.ID == "" {
		t.Fatal("missing rule ID")
	}
	a.request(t, "POST", "/users/subscriber/rules", strings.Replace(raw, `"mode":"news",`, "", 1), 201)
	if !strings.Contains(a.request(t, "GET", "/users/subscriber/rules", "", 200), `"mode":"news"`) {
		t.Fatal("missing inferred news mode")
	}
	a.request(t, "GET", rules+"/"+created.ID+"/backtest?days=30", "", 400)
	host, port, err := net.SplitHostPort(address)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("expected isolated database")
	}
	cfg, err := pgx.ParseConfig("host=127.0.0.1 port=" + port + " dbname=alert_engine user=rules_worker sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	pass, err := os.ReadFile(filepath.Join(dir, "rules_worker"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Password = strings.TrimSpace(string(pass))
	now := time.Now().UTC().Truncate(time.Second).Add(time.Minute)
	calls := 0
	limited := true
	delayed := false
	client := &http.Client{Transport: newsTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		q := r.URL.Query()
		if r.URL.Path != "/press_releases" || q.Get("timezone") != "UTC" || q.Get("outputsize") != "10" || q.Get("start_date") == "" || q.Get("end_date") == "" {
			t.Fatal("unexpected news query")
		}
		page := q.Get("page")
		if page == "2" && limited {
			return &http.Response{StatusCode: 429, Body: http.NoBody}, nil
		}
		var docs []string
		start, count := 0, 10
		if page == "2" {
			start, count = 10, 2
			if delayed {
				count++
			}
		}
		for i := start; i < start+count; i++ {
			at := now.Add(-time.Second)
			if i == 0 {
				at = now.Add(-time.Hour)
			}
			docs = append(docs, fmt.Sprintf(`{"id":"item%d","datetime":%q,"title":"Test release","source":"Wire"}`, i, at.Format(time.RFC3339)))
		}
		data := fmt.Sprintf(`{"status":"ok","pagination":{"current_page":%s,"per_page":10},"press_releases":[%s]}`, page, strings.Join(docs, ","))
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})}
	poll := func(end time.Time) error {
		conn, err := pgx.ConnectConfig(a.ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := conn.Close(a.ctx); err != nil {
				t.Error(err)
			}
		}()
		return news.Poll(a.ctx, conn, client, "fixture", end, slog.Default())
	}
	if err := poll(now); !errors.Is(err, marketdata.ErrLimit) {
		t.Fatalf("expected 429: %v", err)
	}
	if sql("SELECT count(*) FROM alert_engine.t_news_state") != "0" || sql("SELECT used FROM alert_engine.t_market_budget") != "610" {
		t.Fatal("advanced partial page or missed shared limit")
	}
	sql("DELETE FROM alert_engine.t_market_budget")
	limited = false
	for _, offset := range []time.Duration{time.Minute, 2 * time.Minute, 11 * time.Minute} {
		if err := poll(now.Add(offset)); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 10 || sql("SELECT count(*) FROM alert_engine.t_news_instrument") != "24" {
		t.Fatalf("wrong page count or symbol mapping: %d calls", calls)
	}
	got := a.request(t, "GET", history, "", 200)
	if strings.Count(got, `"news_id"`) != 11 || strings.Contains(got, `"price"`) || !strings.Contains(got, `"source":"Wire"`) || !strings.Contains(got, `"title":"Test release"`) {
		t.Fatal("wrong news alerts", got)
	}
	var page struct {
		Alerts []struct {
			Detected time.Time `json:"detected_at"`
		} `json:"alerts"`
	}
	if err := json.Unmarshal([]byte(got), &page); err != nil || len(page.Alerts) != 11 {
		t.Fatal("missing detection times")
	}
	last := page.Alerts[10].Detected
	since := func(at time.Time) string {
		return a.request(t, "GET", "/users/releases/alerts?since="+at.UTC().Format(time.RFC3339Nano), "", 200)
	}
	if !strings.Contains(since(last), "news_id") || strings.Contains(since(last.Add(time.Nanosecond)), "news_id") {
		t.Fatal("wrong news cursor")
	}
	if strings.Contains(a.request(t, "GET", "/users/unrelated/alerts?since=2000-01-01T00:00:00Z", "", 200), "item") {
		t.Fatal("news leaked")
	}
	if sql("SELECT count(*) FROM alert_engine.t_news_alert") != "22" {
		t.Fatal("expected both subscribers")
	}
	a.request(t, "DELETE", rules+"/"+created.ID, "", 204)
	delayed = true
	if err := poll(now.Add(21 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	if sql("SELECT count(*) FROM alert_engine.t_news_alert") != "23" {
		t.Fatal("late publication must reach only active subscriber")
	}
	if a.request(t, "GET", history, "", 200) != got {
		t.Fatal("lost history")
	}
}
