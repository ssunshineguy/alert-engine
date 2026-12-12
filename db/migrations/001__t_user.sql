-- +goose Up
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SET LOCAL transaction_timeout = '15s';

CREATE TABLE IF NOT EXISTS alert_engine.t_user (
    id        uuid        NOT NULL DEFAULT gen_random_uuid(),
    login     text        NOT NULL,
    create_dt timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT pk_user_id PRIMARY KEY (id),
    CONSTRAINT uq_user_login UNIQUE (login),
    CONSTRAINT ck_user_login CHECK (login ~ '[^[:space:]]')
);
