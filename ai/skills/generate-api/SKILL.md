---
name: generate-api
description: Regenerate and verify API bundles and generated server or client code after a contract or generator change.
---

# Generate the API

Read [OpenAPI conventions](../../rules/openapi.mdc). Confirm the configured source paths, output locations, Redocly and ogen versions before running the build. Verify recursive conditions and exact JSON numbers survive a client/server round trip.

1. Identify the source specifications, generated bundles, generated server/client packages, pinned tool versions and generation command from the project. If this change introduces generation, document these inputs, outputs and the reproducible command in the same change.
2. Run the declared lint, bundle and generation steps with the project's pinned versions. Build the resulting Go module. If a command or dependency is unavailable, state what could not be verified.
3. Inspect the complete generated diff, including new and removed files. Trace changed paths, schemas, handlers, responses and clients back to the source contract or generator. Fix generator errors at the source. When Git is available, check both diff and status for all output paths.
4. To check for drift, run generation in a temporary copy of the exact reviewed tree and compare all expected output to the submitted files. Pass the differences or verification results to `api-contract-guard`.
