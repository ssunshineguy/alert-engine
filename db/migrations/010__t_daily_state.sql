-- +goose Up
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SET LOCAL transaction_timeout = '15s';

CREATE TABLE IF NOT EXISTS alert_engine.t_daily_state (
    rule_id uuid NOT NULL,
    symbol  text NOT NULL,
    date    date NOT NULL,
    matched boolean NOT NULL,

    CONSTRAINT pk_daily_state_rule_id_symbol PRIMARY KEY (rule_id, symbol),
    CONSTRAINT fk_daily_state_rule_id FOREIGN KEY (rule_id) REFERENCES alert_engine.t_rule (id),
    CONSTRAINT ck_daily_state_date CHECK (isfinite(date))
);
