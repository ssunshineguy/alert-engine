-- +goose Up
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SET LOCAL transaction_timeout = '15s';

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION alert_engine.f_rule_stream_change()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.mode = 'stream' OR NEW.mode = 'stream' THEN
        PERFORM pg_notify('stream_rule_changed', coalesce(NEW.id, OLD.id)::text);
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

LOCK TABLE alert_engine.t_rule IN ACCESS EXCLUSIVE MODE;
CREATE OR REPLACE TRIGGER rule_stream_change
    AFTER INSERT OR UPDATE OR DELETE ON alert_engine.t_rule
    FOR EACH ROW EXECUTE FUNCTION alert_engine.f_rule_stream_change();
