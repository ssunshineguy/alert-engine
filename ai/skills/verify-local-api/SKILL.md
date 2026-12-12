---
name: verify-local-api
description: Verify local Compose startup, PostgreSQL, migrations and HTTP behavior when the corresponding service exists.
---

# Verify the API on a local stack

Read the [check routing](../../../AGENTS.md#checks) and [test rules](../../rules/tests.mdc). Confirm available entry points in the checkout. Before an API exists, verify implemented workflows end to end and identify the missing HTTP boundary. At the AI-only stage, run `make ai-setup`, `make ai-check` and `python3 -B scripts/test_ai_check.py`. Report them as AI tooling verification.

Before applying changed migrations or bootstrap SQL, get the migration guard review and resolve its findings under [guard outcomes](../../../AGENTS.md#guard-outcomes). Run the project's database and API suites once implemented. Report their outcomes separately. Inspect targeted service logs if startup fails.

## Disposable stack

Use an isolated stack and an unused loopback host port for test writes, migration verification and failure injection. Work from a temporary copy of the scoped tree, including new files. Exclude local secrets and use test credentials. When using Compose, set a unique `COMPOSE_PROJECT_NAME` across commands and verify published addresses with `docker compose port`.

- **User API.** Exercise the implemented operations through HTTP. Verify that a fresh user can list rules, creation returns 201 with a rule ID, and other users cannot see the data. Check validation errors, deletion and the persisted result. Compare daily backtests against deterministic closed candles.
- **Stream.** Once supported, send `EVAL:` ticks without authentication for the rule `price > 100`. The sequence `99, 101, 102, 98, 103` must produce exactly two immediately readable alerts at the second and fifth ticks. Test a rejected batch, restart and live WebSocket recovery separately under the [test rules](../../rules/tests.mdc).
- **Readiness, once implemented.** Verify the declared dependency check through real requests. Stop the dependency in the disposable project. Check that liveness and readiness follow their documented contracts, independent services remain healthy, and readiness recovers when the dependency restarts. Confirm probe isolation and Docker health transitions when relevant.
- **Migrations.** Run the project migration command twice following `ai/rules/migrations.mdc` and compare the generated snapshots. Verify the resulting schema and upgrade from the base schema using representative rows when relevant. Start with a new volume for bootstrap changes. Run real PostgreSQL checks for changes affecting locking and runbooks.
- **Cleanup.** Remove only the disposable project's containers and volumes, after checking the project name and confirming no user data is involved. Stop an ordinary local stack only if you started it for verification. Report commands, outcomes and remaining gaps.
