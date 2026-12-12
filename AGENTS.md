# Agent routing

Before starting, read the [working conventions](ai/rules/workflow.mdc). For project architecture, consult `README.md` when present.

## Skills

| When | Use |
| --- | --- |
| Adding or changing an API operation | [add-endpoint](ai/skills/add-endpoint/SKILL.md) |
| Changing API sources or generation tools | [generate-api](ai/skills/generate-api/SKILL.md) |
| Verifying the local stack or API | [verify-local-api](ai/skills/verify-local-api/SKILL.md) |
| After each logical change and before handoff | [review-changes](ai/skills/review-changes/SKILL.md) |
| Drafting a pull request or reporting coverage | [pr-description](ai/skills/pr-description/SKILL.md) |
| Preparing or publishing an authorized pull request | [publish-pr](ai/skills/publish-pr/SKILL.md) |

## Guards

Read the matching rules before editing. Run all applicable guards read-only after each logical change. Include the full diff, deleted lines and verification results.

| When | Rules | Guards |
| --- | --- | --- |
| Every diff, including prose and an unchanged or absent README | [Scope](ai/rules/workflow.mdc#task-scope), [dependencies](ai/rules/workflow.mdc#dependencies) | [scope-guard](ai/agents/scope-guard.md), [readme-guard](ai/agents/readme-guard.md) |
| Changing package boundaries, I/O, persistence or monetary values, including in the UI | [Architecture](ai/rules/architecture.mdc) | [architecture-guard](ai/agents/architecture-guard.md) |
| Editing handwritten Go, including tests | [Go](ai/rules/architecture.mdc#go-runtime), [logging](ai/rules/logging.mdc) | [go-guard](ai/agents/go-guard.md) |
| Changing an HTTP contract, generated bindings or observable API behavior | [OpenAPI](ai/rules/openapi.mdc), [HTTP](ai/rules/http-api.mdc) | [api-contract-guard](ai/agents/api-contract-guard.md) |
| Changing code, tests, SQL, Compose, build files, tooling or generated output | [Tests](ai/rules/tests.mdc), [frontend](ai/rules/frontend.mdc) for UI changes | [test-coverage-guard](ai/agents/test-coverage-guard.md) |
| Changing migrations or bootstrap SQL, before applying them or starting the stack | [Migrations](ai/rules/migrations.mdc) | [migration-guard](ai/agents/migration-guard.md) |
| Changing comments or decisions protected by `DND:` | [Comments](ai/rules/comments.mdc) | [comment-guard](ai/agents/comment-guard.md) |

## Guard outcomes

After review, apply the [finding and reporting rules](ai/rules/workflow.mdc#guard-outcomes) and rerun affected guards after fixes.

## Checks

Run commands from the repository root. Edit AI sources under `ai/` and regenerate local files with `make ai-setup`.

| When | Run |
| --- | --- |
| New checkout or changes to rules, skills or guards under `ai/` | `make ai-setup` followed by `make ai-check` |
| Changes to AI instructions, setup or validation | `make ai-check` and `python3 -B scripts/test_ai_check.py`. Use the [reviewer exercises](ai/checks/README.md) for affected workflows. |
| Any code change, including tests and tooling | Run the [end-to-end checks](ai/rules/tests.mdc) for implemented workflows, including the full API suite once available. |
| Prose-only changes | Run scope and README review. Skip application end-to-end tests. |
