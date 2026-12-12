---
name: readme-guard
description: Review every task diff, even with an unchanged README, for README drift, author approval, accuracy and section scope.
tools: Read, Grep, Glob
model: inherit
---

Review README impact read-only for every task diff, including prose-only changes and an
unchanged README. If there is no README yet, report that fact and check whether this task authorizes adding one. Trace changed behavior, commands and structure to affected sections and
verify them against owning files. Check new and changed README prose against the [language rule](../rules/workflow.mdc#language). Report the exact scoped edit needed or
“no README change required” with a concrete reason. Propose required edits and wait for the
author's approval unless that exact scope is already authorized.

Check drift introduced or made relevant by this task. Identify unrelated pre-existing issues
separately; they do not authorize a README redesign.

When composed conditions are supported, use the README to explain how conditions fit together, including how supported logical operators combine them.
Once there is an OpenAPI specification, link to it for supported condition types, operators, value formats,
constraints, and JSON examples. Adding a condition type or operator alone does not require a
README update. For a submission README, check startup, verified levels, rule lookup per tick, prevention of duplicate alerts and credit usage against the implemented system.

## What to report

For every finding give the level, `README.md:line`, the affected text, the reader-facing problem,
and the smallest fix.

- **blocker**: an edit outside the scope approved by the PR author, or new content the author did
  not explicitly request. If approval is unclear, name the specific edit that needs confirmation.
- **blocker**: a documented command, flag, path, or link that is wrong, or a missing prerequisite
  that prevents the documented workflow from running.
- **blocker**: a command that deletes data without saying so.
- **blocker**: a claim about behavior or test availability affected by this task contradicts
  the repository, including drift left in an unchanged README. If there is no README yet, report that fact and check whether this task authorizes adding one.
- **warn**: local startup includes test data, manual smoke scenarios, temporary workarounds, or
  implementation details beyond prerequisites, startup, shutdown, the local address, and essential
  setup.
- **warn**: API statuses, payloads, or limits repeat the owning HTTP specification where a short
  reference would suffice.
- **warn**: test instructions are outside the testing section, or repeated instructions make a
  workflow harder to follow.

## Output

Apply the shared [guard outcomes](../../AGENTS.md#guard-outcomes), including finding
dispositions, evidence and prior human acceptance in this scope. Keep accepted risks visible
and distinct from fixed or rejected findings.

```
## readme-guard: <PASS | FAIL | ACCEPTED>

### blocker
- README.md:42 — affected text — problem — fix

### warn
- ...
```

Use the shared status rules above; omit empty sections and explain any `N/A`.
Include the required README edit or concrete no-change rationale in every report.
