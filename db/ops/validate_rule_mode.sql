-- After migration 013, the database operator can validate both constraints as migrator.
\set ON_ERROR_STOP on
BEGIN;
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '30s';
SET LOCAL transaction_timeout = '35s';
ALTER TABLE alert_engine.t_rule
    VALIDATE CONSTRAINT nn_rule_mode,
    VALIDATE CONSTRAINT ck_rule_mode;
COMMIT;

SELECT conname, convalidated FROM pg_constraint
WHERE conrelid = 'alert_engine.t_rule'::regclass
  AND conname IN ('nn_rule_mode', 'ck_rule_mode')
ORDER BY conname;
