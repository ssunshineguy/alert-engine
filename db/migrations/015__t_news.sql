-- +goose Up
SET LOCAL lock_timeout = '1s';
SET LOCAL statement_timeout = '5s';
SET LOCAL transaction_timeout = '5s';

CREATE TABLE IF NOT EXISTS alert_engine.t_news (
    id uuid NOT NULL DEFAULT uuidv7(),
    external_id text NOT NULL,
    published_dt timestamptz NOT NULL,
    detected_dt timestamptz NOT NULL DEFAULT clock_timestamp(),
    title text NOT NULL,
    source text NOT NULL,
    CONSTRAINT pk_news_id PRIMARY KEY (id),
    CONSTRAINT uq_news_external_id UNIQUE (external_id)
);
