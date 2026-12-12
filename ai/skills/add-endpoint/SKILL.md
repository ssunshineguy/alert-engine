---
name: add-endpoint
description: Add or change an Alert Engine HTTP endpoint or condition type across its contract, domain behavior, persistence, and tests.
---

# Add or change an API endpoint

Read `AGENTS.md`, `ai/rules/openapi.mdc`, and `ai/rules/http-api.mdc`. Inspect the closest existing operation. For the first endpoint, identify the contract and implementation locations in the same change.

1. **Define the contract.** Register the URL and method in the owning specification. In a split specification, place all operations for a URL in its path file and reuse common parameters, headers, errors and components. Specify inputs, examples, statuses and responses, including applicable authentication, admission and timeout outcomes. Read an existing contract before implementing it.
2. **Generate the server when applicable.** Follow [generate-api](../generate-api/SKILL.md) if the contract has a generator. Inspect its operation signature and request and response variants. Use existing generated types for an unchanged operation.
3. **Implement domain and persistence behavior.** Keep rule evaluation independent of I/O. Put SQL and row mapping in the storage layer and change migrations only when the schema changes. Pass request context to I/O. Scope user-owned queries by the requested `user_id`. Translate storage outcomes into domain errors or values.
4. **Connect the handler.** Map transport inputs to domain values and produce the contracted response. Use the path user ID for user-scoped operations and accept public evaluation ticks for both market and synthetic symbols. Update affected interfaces, test doubles and dependency wiring. Verify the router reaches the implementation instead of a fallback.
5. **Verify observable behavior.** Exercise statuses, body and relevant headers through the real HTTP router with `httptest`. Cover SQL behavior with isolated PostgreSQL integration tests under [the test rules](../../rules/tests.mdc). Exercise isolation across users. Follow [verify-local-api](../verify-local-api/SKILL.md) and [review-changes](../review-changes/SKILL.md).

## New condition types

Report a changed path or a substantive **N/A with a reason** for each layer below, even when an existing layer already handles the variant generically. Keep any supported combination operators generic and preserve compatibility with stored rules.

| Layer | Required review |
| --- | --- |
| Contract | Add the variant, operators, validation and examples in the required wire format. Check affected responses and source contracts. |
| Generation | Regenerate every affected API bundle, server or source client once generation exists. Never edit generated output by hand. |
| Domain | Implement parsing, validation, evaluation and mapping to the contract. |
| Storage | Check serialization, decoding and existing persisted conditions. Change schema or migrations only when needed. |
| Worker/provider | Connect evaluation, required input data and provider I/O. Preserve error and short-circuit semantics. |
| Test inputs | Supply deterministic provider responses or evaluation ticks, or show where existing fixtures cover the condition. |
| Tests | Cover changed behavior and failures at relevant layers. Add or update an API e2e scenario and run the complete suite. |
| Documentation | Update contract examples and affected AI rules. Review README impact and record the scoped edit or reason no change is needed. README edits require the author's scoped approval. |

For an incremental task, finish the requested step, explain why it is structured that way, and give a concrete verification command or scenario for it.
