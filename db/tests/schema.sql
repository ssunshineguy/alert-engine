\set ON_ERROR_STOP on
BEGIN;
SET LOCAL plpgsql.check_asserts = on;

CREATE FUNCTION pg_temp.expect_error(stmt text, expected text, row_id uuid DEFAULT NULL)
RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    BEGIN
        EXECUTE stmt USING row_id;
    EXCEPTION WHEN OTHERS THEN
        IF SQLSTATE <> expected THEN
            RAISE;
        END IF;
        RETURN;
    END;
    RAISE EXCEPTION 'expected SQLSTATE % for %', expected, stmt;
END
$$;

DO $$
DECLARE
    owner_id uuid;
    metric alert_engine.t_metric%ROWTYPE;
    saved alert_engine.t_rule%ROWTYPE;
    threshold jsonb;
BEGIN
    ASSERT (SELECT count(*) = 4 FROM pg_constraint
            WHERE contype = 'p' AND pg_get_constraintdef(oid) = 'PRIMARY KEY (id)'
              AND conrelid IN ('alert_engine.t_user'::regclass, 'alert_engine.t_rule'::regclass,
                               'alert_engine.t_instrument'::regclass, 'alert_engine.t_metric'::regclass));
    ASSERT EXISTS (SELECT FROM pg_constraint
                   WHERE conrelid = 'alert_engine.t_daily_candle'::regclass AND contype = 'p'
                     AND pg_get_constraintdef(oid) = 'PRIMARY KEY (symbol, date)');
    ASSERT EXISTS (SELECT FROM pg_index
                   WHERE indexrelid = 'alert_engine.ix_rule_user_id_create_dt_id'::regclass
                     AND indrelid = 'alert_engine.t_rule'::regclass AND indisvalid
                     AND pg_get_indexdef(indexrelid) LIKE
                         '% USING btree (user_id, create_dt DESC, id DESC) WHERE (deleted_dt IS NULL)');

    INSERT INTO alert_engine.t_user (login) VALUES ('schema-user') RETURNING id INTO STRICT owner_id;
    PERFORM pg_temp.expect_error($q$INSERT INTO alert_engine.t_user (login) VALUES ('schema-user')$q$, '23505');
    PERFORM pg_temp.expect_error($q$INSERT INTO alert_engine.t_user (login) VALUES (' ')$q$, '23514');

    INSERT INTO alert_engine.t_instrument (symbol, name, type) VALUES ('TEST:A', 'Test A', 'stock');
    PERFORM pg_temp.expect_error($q$INSERT INTO alert_engine.t_instrument (symbol, name, type)
                                     VALUES ('TEST:A', 'Duplicate', 'stock')$q$, '23505');
    PERFORM pg_temp.expect_error($q$UPDATE alert_engine.t_instrument SET symbol = '' WHERE symbol = 'TEST:A'$q$, '23514');

    INSERT INTO alert_engine.t_metric (code, name) VALUES ('test_rsi', 'RSI') RETURNING * INTO STRICT metric;
    ASSERT metric.is_active AND metric.parameters = '{}'::jsonb AND metric.create_dt IS NOT NULL;
    PERFORM pg_temp.expect_error($q$INSERT INTO alert_engine.t_metric (code, name) VALUES ('test_rsi', 'RSI')$q$, '23505');
    PERFORM pg_temp.expect_error($q$UPDATE alert_engine.t_metric SET parameters = '[]' WHERE id = $1$q$, '23514', metric.id);
    PERFORM pg_temp.expect_error($q$UPDATE alert_engine.t_metric SET code = '!' WHERE id = $1$q$, '23514', metric.id);

    INSERT INTO alert_engine.t_rule (user_id, name, mode, symbols, condition)
    VALUES (owner_id, 'Daily rule', 'daily', ARRAY['AAPL', 'EUR/USD'], '{"all":[
        {"left":{"price":{}},"op":"gt","right":{"value":0.10000000000000001}},
        {"any":[{"left":{"indicator":{"name":"rsi","interval":"1day","time_period":14}},
                 "op":"lt","right":{"value":30}}]}]}')
    RETURNING * INTO STRICT saved;
    ASSERT saved.mode = 'daily';
    PERFORM pg_temp.expect_error('UPDATE alert_engine.t_rule SET mode = NULL WHERE id = $1', '23502', saved.id);
    PERFORM pg_temp.expect_error($q$UPDATE alert_engine.t_rule SET mode = 'auto' WHERE id = $1$q$, '23514', saved.id);
    PERFORM pg_temp.expect_error($q$INSERT INTO alert_engine.t_rule (user_id, name, symbols, condition)
                                    SELECT user_id, name, symbols, condition FROM alert_engine.t_rule WHERE id = $1$q$, '23502', saved.id);
    ASSERT saved.symbols = ARRAY['AAPL', 'EUR/USD'] AND saved.deleted_dt IS NULL AND saved.create_dt IS NOT NULL;
    ASSERT saved.condition #>> '{all,1,any,0,left,indicator,name}' = 'rsi';
    threshold := saved.condition #> '{all,0,right,value}';
    ASSERT jsonb_typeof(threshold) = 'number' AND threshold::text = '0.10000000000000001';
    ASSERT threshold::numeric > 0.1;

    PERFORM pg_temp.expect_error('UPDATE alert_engine.t_rule SET user_id = gen_random_uuid() WHERE id = $1', '23503', saved.id);
    PERFORM pg_temp.expect_error('UPDATE alert_engine.t_rule SET symbols = NULL WHERE id = $1', '23502', saved.id);
    PERFORM pg_temp.expect_error($q$UPDATE alert_engine.t_rule SET symbols = '{}' WHERE id = $1$q$, '23514', saved.id);
    PERFORM pg_temp.expect_error($q$UPDATE alert_engine.t_rule SET symbols = '{A,NULL}' WHERE id = $1$q$, '23514', saved.id);
    PERFORM pg_temp.expect_error($q$UPDATE alert_engine.t_rule SET symbols = '{A,""}' WHERE id = $1$q$, '23514', saved.id);
    PERFORM pg_temp.expect_error($q$UPDATE alert_engine.t_rule SET symbols = '{{A,B}}' WHERE id = $1$q$, '23514', saved.id);
    PERFORM pg_temp.expect_error($q$UPDATE alert_engine.t_rule SET condition = '{}' WHERE id = $1$q$, '23514', saved.id);
    PERFORM pg_temp.expect_error($q$UPDATE alert_engine.t_rule SET condition = '[]' WHERE id = $1$q$, '23514', saved.id);
    PERFORM pg_temp.expect_error($q$UPDATE alert_engine.t_rule SET deleted_dt = '-infinity' WHERE id = $1$q$, '23514', saved.id);
    UPDATE alert_engine.t_rule SET deleted_dt = now() WHERE id = saved.id;
    ASSERT EXISTS (SELECT FROM alert_engine.t_rule WHERE id = saved.id AND deleted_dt IS NOT NULL);
    ASSERT NOT EXISTS (SELECT FROM alert_engine.t_rule WHERE user_id = owner_id AND deleted_dt IS NULL);
END
$$;

DO $$
DECLARE
    candle alert_engine.t_daily_candle%ROWTYPE;
BEGIN
    INSERT INTO alert_engine.t_daily_candle (symbol, date, open, high, low, close)
    VALUES ('EUR/USD', '2026-12-11', 0.1, 0.2, 0.09, 0.10000000000000001)
    RETURNING * INTO STRICT candle;
    ASSERT candle.volume IS NULL AND candle.indicators = '{}'::jsonb;
    ASSERT candle.close > 0.1 AND candle.close = 0.10000000000000001;

    INSERT INTO alert_engine.t_daily_candle (symbol, date, open, high, low, close, volume)
    VALUES ('AAPL', '2026-12-11', 9, 10, 9, 10, 100),
           ('AAPL', '2026-12-10', 9, 10, 9, 9, 200);
    UPDATE alert_engine.t_daily_candle SET indicators = indicators || '{"sma:20":9.5}'
    WHERE symbol = 'AAPL' AND date = '2026-12-11';
    UPDATE alert_engine.t_daily_candle SET indicators = indicators || '{"rsi:14":42}'
    WHERE symbol = 'AAPL' AND date = '2026-12-11' RETURNING * INTO STRICT candle;
    ASSERT candle.close > candle.open AND candle.volume = 100;
    ASSERT candle.indicators = '{"sma:20":9.5,"rsi:14":42}'::jsonb;

    PERFORM pg_temp.expect_error($q$INSERT INTO alert_engine.t_daily_candle
        SELECT * FROM alert_engine.t_daily_candle LIMIT 1$q$, '23505');
    PERFORM pg_temp.expect_error($q$UPDATE alert_engine.t_daily_candle SET symbol = ' '$q$, '23514');
    PERFORM pg_temp.expect_error($q$UPDATE alert_engine.t_daily_candle SET date = 'infinity'$q$, '23514');
    PERFORM pg_temp.expect_error($q$UPDATE alert_engine.t_daily_candle SET indicators = '[]'$q$, '23514');
    PERFORM pg_temp.expect_error($q$UPDATE alert_engine.t_daily_candle SET indicators = NULL$q$, '23502');
END
$$;

DO $$
DECLARE
    granularity text;
    tbl text;
    payload text;
BEGIN
    FOREACH granularity IN ARRAY ARRAY['1m','5m','1h'] LOOP
        tbl := 'alert_engine.t_candle_stream_' || granularity;
        ASSERT EXISTS (SELECT FROM pg_constraint WHERE conrelid = tbl::regclass
            AND contype = 'p' AND pg_get_constraintdef(oid) = 'PRIMARY KEY (symbol, candle_dt)');
        payload := 'INSERT INTO ' || tbl || ' (symbol,candle_dt,open,high,low,close)
            VALUES (''EVAL:A'',''2026-01-01 09:00:00Z'',0,1,0,0.10000000000000001)';
        EXECUTE payload;
        PERFORM pg_temp.expect_error(payload, '23505');
        PERFORM pg_temp.expect_error(replace(payload,'09:00:00','09:00:01'), '23514');
        PERFORM pg_temp.expect_error('UPDATE ' || tbl || ' SET high = 0.1', '23514');
        PERFORM pg_temp.expect_error('UPDATE ' || tbl || ' SET indicators = ''[]''', '23514');
    END LOOP;
END
$$;

ROLLBACK;
\echo 'PostgreSQL schema checks passed'
