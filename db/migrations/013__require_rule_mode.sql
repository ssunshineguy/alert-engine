-- +goose Up
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SET LOCAL transaction_timeout = '15s';

LOCK TABLE alert_engine.t_rule IN ACCESS EXCLUSIVE MODE;
ALTER TABLE alert_engine.t_rule
    DROP CONSTRAINT IF EXISTS nn_rule_mode,
    DROP CONSTRAINT IF EXISTS ck_rule_mode;
ALTER TABLE alert_engine.t_rule
    ADD CONSTRAINT nn_rule_mode NOT NULL mode NOT VALID,
    ADD CONSTRAINT ck_rule_mode CHECK (mode IN ('daily', 'stream')) NOT VALID;
