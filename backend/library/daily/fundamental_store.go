package daily

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"alert-engine/backend/library/marketdata"
)

// A short lease coordinates API and scheduler misses without holding a
// transaction during HTTP. Only the current owner can publish its result.
func claimSnapshot(ctx context.Context, db marketdata.Database, symbol, endpoint string) ([]byte, string, error) {
	var payload []byte
	var lease string
	err := marketdata.Query(ctx, "claim_fundamental_snapshot", 2, func(ctx context.Context) (int64, error) {
		err := db.QueryRow(ctx, `
 WITH fresh AS (
   SELECT payload FROM alert_engine.t_fundamental
   WHERE symbol=$1 AND endpoint=$2 AND fetched_dt>statement_timestamp()-interval '24 hours'
 ), claimed AS (
   INSERT INTO alert_engine.t_fundamental AS c(symbol,endpoint,lease_id,lease_until_dt)
   SELECT $1,$2,uuidv7(),clock_timestamp()+interval '20 seconds'
   WHERE NOT EXISTS(SELECT FROM fresh)
   ON CONFLICT(symbol,endpoint) DO UPDATE SET lease_id=excluded.lease_id,lease_until_dt=excluded.lease_until_dt
   WHERE (c.lease_until_dt IS NULL OR c.lease_until_dt<=clock_timestamp())
     AND (c.fetched_dt IS NULL OR c.fetched_dt<=statement_timestamp()-interval '24 hours')
   RETURNING lease_id
 )
 SELECT payload,'' FROM fresh
 UNION ALL SELECT NULL,lease_id::text FROM claimed`, symbol, endpoint).Scan(&payload, &lease)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil
		}
		return 1, err
	})
	return payload, lease, err
}

func finishSnapshot(ctx context.Context, db marketdata.Database, symbol, endpoint, lease string, data []byte) error {
	return marketdata.Query(ctx, "finish_fundamental_snapshot", 4, func(ctx context.Context) (int64, error) {
		tag, err := db.Exec(ctx, `
 UPDATE alert_engine.t_fundamental SET lease_id=NULL,lease_until_dt=NULL,
 payload=coalesce($4::jsonb,payload),
 fetched_dt=CASE WHEN $4::jsonb IS NULL THEN fetched_dt ELSE clock_timestamp() END
 WHERE symbol=$1 AND endpoint=$2 AND lease_id=$3::text::uuid`, symbol, endpoint, lease, data)
		if err == nil && tag.RowsAffected() != 1 {
			return 0, ErrUnavailable
		}
		return tag.RowsAffected(), err
	})
}
