-- +goose Up
SET LOCAL lock_timeout = '1s';
SET LOCAL statement_timeout = '5s';
SET LOCAL transaction_timeout = '5s';

CREATE TABLE IF NOT EXISTS alert_engine.t_news_alert (
    id uuid NOT NULL DEFAULT uuidv7(),
    rule_id uuid NOT NULL,
    news_id uuid NOT NULL,
    symbol text NOT NULL,
    detected_dt timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT pk_news_alert_id PRIMARY KEY (id),
    CONSTRAINT fk_news_alert_rule_id FOREIGN KEY (rule_id) REFERENCES alert_engine.t_rule(id),
    CONSTRAINT fk_news_alert_news_id_symbol FOREIGN KEY (news_id, symbol)
        REFERENCES alert_engine.t_news_instrument(news_id, symbol),
    CONSTRAINT uq_news_alert_rule_id_news_id UNIQUE (rule_id, news_id)
);
