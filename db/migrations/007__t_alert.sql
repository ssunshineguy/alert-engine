-- +goose Up
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SET LOCAL transaction_timeout = '15s';

CREATE TABLE IF NOT EXISTS alert_engine.t_alert (
    id                  uuid        NOT NULL DEFAULT uuidv7(),
    rule_id             uuid        NOT NULL,
    symbol              text        NOT NULL,
    triggered_dt        timestamptz NOT NULL,
    triggered_extra_ns  smallint    NOT NULL,
    detected_dt         timestamptz NOT NULL,
    price               numeric     NOT NULL,

    CONSTRAINT pk_alert_id PRIMARY KEY (id),
    CONSTRAINT fk_alert_rule_id FOREIGN KEY (rule_id) REFERENCES alert_engine.t_rule (id),
    CONSTRAINT ck_alert_symbol CHECK (symbol ~ '[^[:space:]]'),
    CONSTRAINT ck_alert_triggered_extra_ns CHECK (triggered_extra_ns BETWEEN 0 AND 999)
);

CREATE INDEX IF NOT EXISTS ix_alert_rule_id_detected_dt_id
    ON alert_engine.t_alert (rule_id, detected_dt, id);
