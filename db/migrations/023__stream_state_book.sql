-- +goose Up
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SET LOCAL transaction_timeout = '15s';

LOCK TABLE alert_engine.t_stream_state IN ACCESS EXCLUSIVE MODE;
ALTER TABLE alert_engine.t_stream_state ADD COLUMN IF NOT EXISTS book jsonb;
