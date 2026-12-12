package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"alert-engine/backend/library/condition"
	"alert-engine/backend/library/daily"
)

type dailyRule struct {
	id      string
	created time.Time
	rule    *condition.Condition
	last    string
	matched bool
}

type dailyAlert struct {
	Triggered  time.Time              `json:"triggered"`
	Price      string                 `json:"price"`
	Indicators map[string]json.Number `json:"indicators"`
}

func (j *refresh) equityClose(day time.Time) time.Time {
	if day.Format(time.DateOnly) == j.schedule.date {
		return j.schedule.close
	}
	return localClose(day)
}

func (j *refresh) closeTime(date string, currency bool) (time.Time, error) {
	if currency {
		day, err := time.Parse(time.DateOnly, date)
		return day.AddDate(0, 0, 1), err
	}
	day, err := time.ParseInLocation(time.DateOnly, date, j.ny)
	if err != nil {
		return time.Time{}, err
	}
	closeTime := j.equityClose(day)
	if closeTime.IsZero() {
		return time.Time{}, errPayload
	}
	return closeTime.UTC(), nil
}

func (j *refresh) after(r dailyRule, currency bool) string {
	if r.last != "" {
		return r.last
	}
	if currency {
		return currencyDate(r.created)
	}
	created := r.created.In(j.ny)
	return closedDate(created, j.equityClose(created))
}

// Count actual trading dates in cache. For a longer outage, request the oldest
// missing window first so a provider size limit cannot skip the start of the gap.
func window(dates []string, previous, cutoff string) (string, int, error) {
	for len(dates) > 0 && dates[len(dates)-1] > cutoff {
		dates = dates[:len(dates)-1]
	}
	if len(dates) == 0 || dates[len(dates)-1] <= previous {
		return "", 0, nil
	}
	end := dates[len(dates)-1]
	if dates[0] <= previous {
		n, found := slices.BinarySearch(dates, previous)
		if found {
			n++
		}
		return end, len(dates) - n, nil
	}
	first, err := time.Parse(time.DateOnly, previous)
	if err != nil {
		return "", 0, err
	}
	last, err := time.Parse(time.DateOnly, end)
	if err != nil {
		return "", 0, err
	}
	days := min(4999, int(last.Sub(first)/(24*time.Hour)))
	return first.AddDate(0, 0, days).Format(time.DateOnly), days, nil
}

// Start with the latest available close at activation, including Friday
// when a currency pair has no weekend candles.
func initialBoundary(dates []string, closed string) (string, error) {
	if n, found := slices.BinarySearch(dates, closed); !found && n > 0 {
		closed = dates[n-1]
	}
	day, err := time.Parse(time.DateOnly, closed)
	if err != nil {
		return "", err
	}
	return day.AddDate(0, 0, -1).Format(time.DateOnly), nil
}

func (j *refresh) evaluate(ctx context.Context, db store, i instrument, r dailyRule, cutoff string) error {
	previous := j.after(r, i.currency())
	if r.last == "" {
		var err error
		previous, err = initialBoundary(i.dates, previous)
		if err != nil {
			return err
		}
	}
	end, days, err := window(i.dates, previous, cutoff)
	if err != nil || days == 0 {
		return err
	}
	size := days
	if r.last != "" || r.rule.NeedsPrevious() {
		size++
	}
	series, err := daily.Load(ctx, db.conn, i.symbol, end, size, r.rule, j.source.key)
	if err != nil {
		return err
	}
	start := 0
	for start < len(series) && series[start].Date <= previous {
		start++
	}
	if start == len(series) || (start == 0 && r.rule.NeedsPrevious()) {
		return daily.ErrUnavailable
	}
	if r.last != "" && (start == 0 || series[start-1].Date != r.last) {
		return daily.ErrUnavailable
	}
	firings, matched := daily.Evaluate(r.rule, series, start, r.matched)
	alerts := make([]dailyAlert, 0, len(firings))
	for _, f := range firings {
		at, err := j.closeTime(f.Date, i.currency())
		if err != nil {
			return err
		}
		price, ok := f.Values["price"]
		if !ok {
			return errPayload
		}
		indicators := make(map[string]json.Number)
		for k, value := range f.Values {
			if k != "price" {
				indicators[k] = json.Number(value.String())
			}
		}
		alerts = append(alerts, dailyAlert{Triggered: at, Price: price.String(), Indicators: indicators})
	}
	return db.commitDaily(ctx, i.symbol, r, series[len(series)-1].Date, matched, alerts)
}

func (s store) dailyRules(ctx context.Context, initialOnly bool) (map[string][]dailyRule, error) {
	result := make(map[string][]dailyRule)
	err := s.query(ctx, "load_daily_rules", 1, func(ctx context.Context) (int64, error) {
		rows, err := s.conn.Query(ctx, `
 SELECT r.id::text, r.create_dt, r.condition, x.symbol,
        coalesce(to_char(s.date, 'YYYY-MM-DD'),''), coalesce(s.matched,false)
 FROM alert_engine.t_rule r
 CROSS JOIN LATERAL (SELECT DISTINCT unnest(r.symbols) AS symbol) x
 LEFT JOIN alert_engine.t_daily_state s ON s.rule_id=r.id AND s.symbol=x.symbol
 WHERE r.deleted_dt IS NULL AND r.mode='daily' AND x.symbol NOT LIKE 'EVAL:%' AND (NOT $1::boolean OR s.rule_id IS NULL)`, initialOnly)
		if err != nil {
			return 0, err
		}
		defer rows.Close()
		// Only the compiled condition is shared. Each symbol keeps its own cursor and match.
		compiled := make(map[string]*condition.Condition)
		var count int64
		for rows.Next() {
			var r dailyRule
			var raw []byte
			var symbol string
			if err := rows.Scan(&r.id, &r.created, &raw, &symbol, &r.last, &r.matched); err != nil {
				return count, err
			}
			count++
			rule, seen := compiled[r.id]
			if !seen {
				rule, err = condition.CompileDaily(raw)
				if err != nil {
					if !errors.Is(err, condition.ErrUnsupported) {
						s.log.Warn("invalid stored daily rule")
					}
					rule = nil
				}
				compiled[r.id] = rule
			}
			if rule == nil {
				continue
			}
			r.rule = rule
			result[symbol] = append(result[symbol], r)
		}
		return count, rows.Err()
	})
	return result, err
}

// Lock the rule against deletion and insert alerts only for a successful cursor
// advance. A retry of the same snapshot cannot emit its firings a second time.
func (s store) commitDaily(ctx context.Context, symbol string, r dailyRule, date string, matched bool, alerts []dailyAlert) error {
	return s.query(ctx, "commit_daily_alerts", 6, func(ctx context.Context) (int64, error) {
		tag, err := s.conn.Exec(ctx, `
 WITH active AS (
  SELECT id FROM alert_engine.t_rule
  WHERE id=$1::text::uuid AND deleted_dt IS NULL AND $2=ANY(symbols)
   AND mode='daily' FOR NO KEY UPDATE
 ), advanced AS (
  INSERT INTO alert_engine.t_daily_state AS s (rule_id,symbol,date,matched)
  SELECT id,$2,$3::text::date,$4::boolean FROM active
  ON CONFLICT (rule_id,symbol) DO UPDATE SET date=excluded.date,matched=excluded.matched
   WHERE s.date=nullif($5::text,'')::date AND s.date < excluded.date
  RETURNING rule_id,symbol
 )
 INSERT INTO alert_engine.t_alert(rule_id,symbol,triggered_dt,triggered_extra_ns,detected_dt,price,indicators)
 SELECT a.rule_id,a.symbol,f.triggered,0,clock_timestamp(),f.price,f.indicators
 FROM advanced a CROSS JOIN jsonb_to_recordset($6::jsonb) AS f(triggered timestamptz,price numeric,indicators jsonb)
 ORDER BY f.triggered`, r.id, symbol, date, matched, r.last, alerts)
		return tag.RowsAffected(), err
	})
}
