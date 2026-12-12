-- +goose Up
SET LOCAL lock_timeout = '1s';
SET LOCAL statement_timeout = '5s';
SET LOCAL transaction_timeout = '5s';

CREATE TABLE IF NOT EXISTS alert_engine.t_news_state (
    symbol text NOT NULL,
    checked_dt timestamptz NOT NULL,
    reconciled_dt timestamptz NOT NULL,
    CONSTRAINT pk_news_state_symbol PRIMARY KEY (symbol)
);
