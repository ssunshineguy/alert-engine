-- +goose Up
SET LOCAL lock_timeout = '1s';
SET LOCAL statement_timeout = '5s';
SET LOCAL transaction_timeout = '5s';

LOCK TABLE alert_engine.t_rule IN ACCESS EXCLUSIVE MODE;
ALTER TABLE alert_engine.t_rule DROP CONSTRAINT IF EXISTS ck_rule_mode;
ALTER TABLE alert_engine.t_rule ADD CONSTRAINT ck_rule_mode
    CHECK (mode IN ('daily', 'stream', 'news')) NOT VALID;
