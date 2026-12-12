-- +goose Up
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SET LOCAL transaction_timeout = '15s';

CREATE TABLE IF NOT EXISTS alert_engine.t_daily_series (
    symbol     text NOT NULL,
    series_key text NOT NULL,
    cutoff     date NOT NULL,
    requested  integer NOT NULL,
    observations jsonb NOT NULL,
    fetched_dt timestamptz NOT NULL DEFAULT clock_timestamp(),

    CONSTRAINT pk_daily_series_symbol_series_key PRIMARY KEY (symbol, series_key),
    CONSTRAINT ck_daily_series_requested CHECK (requested BETWEEN 1 AND 5000),
    CONSTRAINT ck_daily_series_observations CHECK (jsonb_typeof(observations) = 'object')
);
