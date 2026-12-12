-- +goose Up
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SET LOCAL transaction_timeout = '15s';

CREATE TABLE IF NOT EXISTS alert_engine.t_instrument (
    id        uuid        NOT NULL DEFAULT gen_random_uuid(),
    symbol    text        NOT NULL,
    name      text        NOT NULL,
    type      text        NOT NULL,
    is_active boolean     NOT NULL DEFAULT true,
    create_dt timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT pk_instrument_id PRIMARY KEY (id),
    CONSTRAINT uq_instrument_symbol UNIQUE (symbol),
    CONSTRAINT ck_instrument_symbol CHECK (symbol ~ '[^[:space:]]'),
    CONSTRAINT ck_instrument_name CHECK (name ~ '[^[:space:]]'),
    CONSTRAINT ck_instrument_type CHECK (type ~ '[^[:space:]]')
);
