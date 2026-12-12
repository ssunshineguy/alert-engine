-- +goose Up
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SET LOCAL transaction_timeout = '15s';

CREATE TABLE IF NOT EXISTS alert_engine.t_stream_state (
    symbol         text        NOT NULL,
    tick_dt        timestamptz NOT NULL,
    tick_extra_ns  smallint    NOT NULL,
    price          numeric     NOT NULL,
    matches        jsonb       NOT NULL DEFAULT '{}',

    CONSTRAINT pk_stream_state_symbol PRIMARY KEY (symbol),
    CONSTRAINT ck_stream_state_symbol CHECK (symbol ~ '[^[:space:]]'),
    CONSTRAINT ck_stream_state_tick_extra_ns CHECK (tick_extra_ns BETWEEN 0 AND 999),
    CONSTRAINT ck_stream_state_matches CHECK (jsonb_typeof(matches) = 'object')
);
