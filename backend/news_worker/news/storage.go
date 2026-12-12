package news

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"alert-engine/backend/library/marketdata"
)

type subscription struct {
	Symbol              string
	Created             time.Time
	Checked, Reconciled *time.Time
}

func subscriptions(ctx context.Context, conn *pgx.Conn) ([]subscription, error) {
	var result []subscription
	err := marketdata.Query(ctx, "list_news_subscriptions", 0, func(ctx context.Context) (int64, error) {
		rows, err := conn.Query(ctx, `
 WITH active AS (
  SELECT unnest(symbols) AS symbol, create_dt FROM alert_engine.t_rule
  WHERE mode='news' AND deleted_dt IS NULL
 )
 SELECT a.symbol,min(a.create_dt),s.checked_dt,s.reconciled_dt
 FROM active a LEFT JOIN alert_engine.t_news_state s USING(symbol)
 GROUP BY a.symbol,s.checked_dt,s.reconciled_dt ORDER BY s.checked_dt NULLS FIRST,a.symbol`)
		if err != nil {
			return 0, err
		}
		result, err = pgx.CollectRows(rows, pgx.RowToStructByPos[subscription])
		return int64(len(result)), err
	})
	return result, err
}

func save(ctx context.Context, conn *pgx.Conn, symbol string, items []release) error {
	if len(items) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		exec := func(name, statement string, args ...any) error {
			return marketdata.Query(ctx, name, len(args), func(ctx context.Context) (int64, error) {
				tag, err := tx.Exec(ctx, statement, args...)
				return tag.RowsAffected(), err
			})
		}
		ids := make([]string, len(items))
		for i, r := range items {
			ids[i] = r.ID
		}
		err := exec("insert_press_releases", `
 INSERT INTO alert_engine.t_news(external_id,published_dt,title,source)
 SELECT id,datetime,title,source FROM jsonb_to_recordset($1::jsonb)
 AS item(id text,datetime timestamptz,title text,source text)
 ORDER BY id ON CONFLICT(external_id) DO NOTHING`, items)
		if err != nil {
			return err
		}
		err = exec("link_news_symbol", `
 INSERT INTO alert_engine.t_news_instrument(news_id,symbol)
 SELECT id,$1 FROM alert_engine.t_news WHERE external_id=ANY($2) ORDER BY id
 ON CONFLICT DO NOTHING`, symbol, ids)
		if err != nil {
			return err
		}
		// Lock matching rules against concurrent deletion before creating any alerts.
		return exec("insert_news_alerts", `
 WITH active AS (
   SELECT id, create_dt FROM alert_engine.t_rule WHERE mode='news' AND deleted_dt IS NULL
     AND $1=ANY(symbols) ORDER BY id FOR SHARE
 )
 INSERT INTO alert_engine.t_news_alert(rule_id,news_id,symbol)
 SELECT r.id,n.id,$1 FROM active r JOIN alert_engine.t_news n ON n.published_dt>r.create_dt
 WHERE n.external_id=ANY($2) ORDER BY r.id,n.id
 ON CONFLICT(rule_id,news_id) DO NOTHING`, symbol, ids)
	})
}

func checkpoint(ctx context.Context, conn *pgx.Conn, symbol string, end, reconciled time.Time) error {
	return marketdata.Query(ctx, "advance_news_checkpoint", 3, func(ctx context.Context) (int64, error) {
		tag, err := conn.Exec(ctx, `
 INSERT INTO alert_engine.t_news_state AS s(symbol,checked_dt,reconciled_dt) VALUES($1,$2,$3)
 ON CONFLICT(symbol) DO UPDATE SET checked_dt=excluded.checked_dt,
 reconciled_dt=greatest(s.reconciled_dt,excluded.reconciled_dt)
 WHERE s.checked_dt<excluded.checked_dt`, symbol, end, reconciled)
		return tag.RowsAffected(), err
	})
}
