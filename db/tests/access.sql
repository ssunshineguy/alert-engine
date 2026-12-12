\set ON_ERROR_STOP on
BEGIN;
SET LOCAL plpgsql.check_asserts = on;

SET LOCAL ROLE migrator;
CREATE TABLE alert_engine.t_access_test (id uuid);
CREATE SEQUENCE alert_engine.s_access_test_id;
RESET ROLE;

DO $$
DECLARE
    service text;
    app_table text;
    action text;
BEGIN
    ASSERT (SELECT nspowner = 'migrator'::regrole FROM pg_namespace WHERE nspname = 'alert_engine');
    FOREACH service IN ARRAY ARRAY['api', 'rules_worker'] LOOP
        ASSERT has_schema_privilege(service, 'alert_engine', 'USAGE');
        ASSERT NOT has_schema_privilege(service, 'alert_engine', 'CREATE');
        ASSERT NOT pg_has_role(service, 'migrator', 'MEMBER');
        ASSERT NOT has_any_column_privilege(service, 'alert_engine.goose_db_version', 'SELECT, INSERT, UPDATE');
        ASSERT NOT has_table_privilege(service, 'alert_engine.goose_db_version', 'DELETE, TRUNCATE');
        ASSERT NOT has_sequence_privilege(service, 'alert_engine.goose_db_version_id_seq', 'USAGE, SELECT, UPDATE');
        FOREACH app_table IN ARRAY ARRAY[
            'alert_engine.t_user', 'alert_engine.t_instrument', 'alert_engine.t_metric',
            'alert_engine.t_rule', 'alert_engine.t_daily_candle', 'alert_engine.t_access_test',
            'alert_engine.t_alert', 'alert_engine.t_daily_state', 'alert_engine.t_market_budget',
            'alert_engine.t_news', 'alert_engine.t_news_alert', 'alert_engine.t_news_instrument',
            'alert_engine.t_news_state', 'alert_engine.t_fundamental',
            'alert_engine.t_candle_stream_1m', 'alert_engine.t_candle_stream_5m', 'alert_engine.t_candle_stream_1h'
        ] LOOP
            FOREACH action IN ARRAY ARRAY['SELECT', 'INSERT', 'UPDATE', 'DELETE'] LOOP
                ASSERT has_table_privilege(service, app_table, action),
                    format('%s lacks %s on %s', service, action, app_table);
            END LOOP;
            ASSERT NOT has_table_privilege(service, app_table, 'TRUNCATE');
        END LOOP;
        FOREACH action IN ARRAY ARRAY['USAGE', 'SELECT', 'UPDATE'] LOOP
            ASSERT has_sequence_privilege(service, 'alert_engine.s_access_test_id', action);
        END LOOP;
    END LOOP;
END
$$;

SET LOCAL ROLE api;
DO $$
DECLARE
    owner_id uuid;
    other_id uuid;
    rule_id uuid;
BEGIN
    PERFORM symbol, name, type FROM alert_engine.t_instrument WHERE is_active LIMIT 1;
    PERFORM code, name, parameters FROM alert_engine.t_metric WHERE is_active LIMIT 1;
    ASSERT NOT EXISTS (SELECT FROM alert_engine.t_rule r JOIN alert_engine.t_user u ON u.id = r.user_id
                       WHERE u.login = 'access-owner' AND r.deleted_dt IS NULL);
    INSERT INTO alert_engine.t_user (login) VALUES ('access-owner') RETURNING id INTO STRICT owner_id;
    INSERT INTO alert_engine.t_user (login) VALUES ('access-other') RETURNING id INTO STRICT other_id;
    INSERT INTO alert_engine.t_rule (user_id, name, mode, symbols, condition)
    VALUES (owner_id, 'Access rule', 'stream', ARRAY['AAPL'], '{"left":{"price":{}},"op":"gt","right":{"value":0}}')
    RETURNING id INTO STRICT rule_id;
    ASSERT EXISTS (SELECT FROM alert_engine.t_rule WHERE id = rule_id AND user_id = owner_id AND deleted_dt IS NULL);
    UPDATE alert_engine.t_rule SET deleted_dt = now() WHERE id = rule_id AND user_id = other_id AND deleted_dt IS NULL;
    ASSERT NOT FOUND;
    UPDATE alert_engine.t_rule SET deleted_dt = now() WHERE id = rule_id AND user_id = owner_id AND deleted_dt IS NULL;
    ASSERT FOUND;
END
$$;

SET LOCAL ROLE rules_worker;
DO $$
BEGIN
    DELETE FROM alert_engine.t_rule r USING alert_engine.t_user u
    WHERE r.user_id = u.id AND u.login = 'access-owner' AND r.deleted_dt IS NOT NULL;
    ASSERT FOUND;
END
$$;

ROLLBACK;
\echo 'PostgreSQL service access checks passed'
