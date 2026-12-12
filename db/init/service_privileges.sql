BEGIN;
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SET LOCAL transaction_timeout = '15s';

GRANT USAGE ON SCHEMA alert_engine TO api, rules_worker;

GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA alert_engine TO api, rules_worker;
GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA alert_engine TO api, rules_worker;

REVOKE ALL ON TABLE alert_engine.goose_db_version FROM api, rules_worker;
REVOKE ALL ON SEQUENCE alert_engine.goose_db_version_id_seq FROM api, rules_worker;

ALTER DEFAULT PRIVILEGES FOR ROLE migrator IN SCHEMA alert_engine
    GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO api, rules_worker;
ALTER DEFAULT PRIVILEGES FOR ROLE migrator IN SCHEMA alert_engine
    GRANT USAGE, SELECT, UPDATE ON SEQUENCES TO api, rules_worker;

COMMIT;
