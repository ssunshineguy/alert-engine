-- +goose Up
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SET LOCAL transaction_timeout = '15s';

CREATE TABLE IF NOT EXISTS alert_engine.t_candle_stream_1h (
    symbol      text        NOT NULL,
    candle_dt   timestamptz NOT NULL,
    open        numeric     NOT NULL,
    high        numeric     NOT NULL,
    low         numeric     NOT NULL,
    close       numeric     NOT NULL,
    indicators  jsonb       NOT NULL DEFAULT '{}',

    CONSTRAINT pk_candle_stream_1h_symbol_candle_dt PRIMARY KEY (symbol, candle_dt),
    CONSTRAINT ck_candle_stream_1h_symbol CHECK (symbol ~ '[^[:space:]]'),
    CONSTRAINT ck_candle_stream_1h_candle_dt CHECK (isfinite(candle_dt) AND mod(extract(epoch FROM candle_dt), 3600) = 0),
    CONSTRAINT ck_candle_stream_1h_high_low CHECK (low <= LEAST(open, close) AND high >= GREATEST(open, close)),
    CONSTRAINT ck_candle_stream_1h_indicators CHECK (jsonb_typeof(indicators) = 'object')
);
