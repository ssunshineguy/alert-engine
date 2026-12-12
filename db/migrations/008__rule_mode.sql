-- +goose Up
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SET LOCAL transaction_timeout = '15s';

LOCK TABLE alert_engine.t_rule IN ACCESS EXCLUSIVE MODE;
ALTER TABLE alert_engine.t_rule ADD COLUMN IF NOT EXISTS mode text;
