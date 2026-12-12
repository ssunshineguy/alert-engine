BEGIN;
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SET LOCAL transaction_timeout = '15s';

CREATE SCHEMA IF NOT EXISTS alert_engine AUTHORIZATION migrator;
ALTER ROLE migrator IN DATABASE alert_engine SET search_path TO alert_engine;
ALTER ROLE api IN DATABASE alert_engine SET search_path TO alert_engine;
ALTER ROLE rules_worker IN DATABASE alert_engine SET search_path TO alert_engine;

COMMIT;
