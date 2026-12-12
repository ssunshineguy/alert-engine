-- +goose Up
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SET LOCAL transaction_timeout = '15s';

CREATE TABLE IF NOT EXISTS alert_engine.t_rule (
    id         uuid        NOT NULL DEFAULT gen_random_uuid(),
    user_id    uuid        NOT NULL,
    name       text        NOT NULL,
    symbols    text[]      NOT NULL,
    condition  jsonb       NOT NULL,
    create_dt  timestamptz NOT NULL DEFAULT now(),
    deleted_dt timestamptz,

    CONSTRAINT pk_rule_id PRIMARY KEY (id),
    CONSTRAINT fk_rule_user_id FOREIGN KEY (user_id) REFERENCES alert_engine.t_user (id),
    CONSTRAINT ck_rule_name CHECK (name ~ '[^[:space:]]'),
    CONSTRAINT ck_rule_symbols CHECK (
        cardinality(symbols) > 0 AND array_ndims(symbols) = 1
        AND array_position(symbols, NULL) IS NULL AND array_position(symbols, '') IS NULL
    ),
    CONSTRAINT ck_rule_condition CHECK (jsonb_typeof(condition) = 'object' AND condition <> '{}'::jsonb),
    CONSTRAINT ck_rule_deleted_dt CHECK (deleted_dt >= create_dt)
);

CREATE INDEX IF NOT EXISTS ix_rule_user_id_create_dt_id
    ON alert_engine.t_rule (user_id, create_dt DESC, id DESC)
    WHERE deleted_dt IS NULL;
