-- +goose Up
SET LOCAL lock_timeout = '1s';
SET LOCAL statement_timeout = '5s';
SET LOCAL transaction_timeout = '5s';

CREATE TABLE IF NOT EXISTS alert_engine.t_news_instrument (
    news_id uuid NOT NULL,
    symbol text NOT NULL,
    CONSTRAINT pk_news_instrument_news_id_symbol PRIMARY KEY (news_id, symbol),
    CONSTRAINT fk_news_instrument_news_id FOREIGN KEY (news_id) REFERENCES alert_engine.t_news(id)
);
