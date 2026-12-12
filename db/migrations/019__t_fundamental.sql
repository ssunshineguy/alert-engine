-- +goose Up
SET LOCAL lock_timeout = '1s';
SET LOCAL statement_timeout = '5s';
SET LOCAL transaction_timeout = '5s';

CREATE TABLE IF NOT EXISTS alert_engine.t_fundamental (
    symbol text NOT NULL,
    endpoint text NOT NULL,
    payload jsonb,
    fetched_dt timestamptz,
    lease_id uuid,
    lease_until_dt timestamptz,
    CONSTRAINT pk_fundamental_symbol_endpoint PRIMARY KEY (symbol, endpoint),
    CONSTRAINT ck_fundamental_payload CHECK ((payload IS NULL) = (fetched_dt IS NULL)),
    CONSTRAINT ck_fundamental_lease_id CHECK ((lease_id IS NULL) = (lease_until_dt IS NULL))
);
