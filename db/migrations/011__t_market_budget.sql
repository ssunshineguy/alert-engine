-- +goose Up
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SET LOCAL transaction_timeout = '15s';

CREATE TABLE IF NOT EXISTS alert_engine.t_market_budget (
    id         smallint NOT NULL,
    minute_dt  timestamptz NOT NULL,
    used       integer NOT NULL,

    CONSTRAINT pk_market_budget_id PRIMARY KEY (id),
    CONSTRAINT ck_market_budget_id CHECK (id = 1),
    CONSTRAINT ck_market_budget_used CHECK (used BETWEEN 1 AND 610)
);
