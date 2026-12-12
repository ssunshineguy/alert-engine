-- +goose Up
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SET LOCAL transaction_timeout = '15s';

CREATE TABLE IF NOT EXISTS alert_engine.t_daily_candle (
    symbol     text    NOT NULL,
    date       date    NOT NULL,
    open       numeric NOT NULL,
    high       numeric NOT NULL,
    low        numeric NOT NULL,
    close      numeric NOT NULL,
    volume     numeric,
    indicators jsonb   NOT NULL DEFAULT '{}',

    CONSTRAINT pk_daily_candle_symbol_date PRIMARY KEY (symbol, date),
    CONSTRAINT ck_daily_candle_symbol CHECK (symbol ~ '[^[:space:]]'),
    CONSTRAINT ck_daily_candle_date CHECK (isfinite(date)),
    CONSTRAINT ck_daily_candle_indicators CHECK (jsonb_typeof(indicators) = 'object')
);
