-- +goose Up
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SET LOCAL transaction_timeout = '15s';

CREATE TABLE IF NOT EXISTS alert_engine.t_metric (
    id         uuid        NOT NULL DEFAULT gen_random_uuid(),
    code       text        NOT NULL,
    name       text        NOT NULL,
    parameters jsonb       NOT NULL DEFAULT '{}'::jsonb,
    is_active  boolean     NOT NULL DEFAULT true,
    create_dt  timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT pk_metric_id PRIMARY KEY (id),
    CONSTRAINT uq_metric_code UNIQUE (code),
    CONSTRAINT ck_metric_code CHECK (code ~ '^[a-z][a-z0-9_]*$'),
    CONSTRAINT ck_metric_name CHECK (name ~ '[^[:space:]]'),
    CONSTRAINT ck_metric_parameters CHECK (jsonb_typeof(parameters) = 'object')
);
