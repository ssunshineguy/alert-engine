---
name: publish-pr
description: Prepare or publish an Alert Engine pull request when the corresponding commit, push or publication has been authorized.
---

# Publish a pull request

1. Inspect the local branch, base, remote and full diff, including new files. When a remote exists and checking it is in scope, look for an existing PR. Keep unrelated work out of the proposed commit. While work is local only, prepare a private draft if requested and leave the remote unchanged.
2. Reuse verified results for the current diff or follow [review-changes](../review-changes/SKILL.md). Draft the title and body with [pr-description](../pr-description/SKILL.md). Include coverage and remaining explicitly accepted warnings. Confirmed blockers and unaccepted warnings prevent completion or publication. Prior acceptance of the same risk in this scope remains an accepted risk.
3. Before pushing, opening or updating a PR, show the user the exact proposed payload, destination and channel. For a push, include commits or the proposed diff, remote and target branch. For a PR include repository, base, head, audience (including requested reviewers), title, full body and draft status. Wait for explicit approval of that payload and action. Reuse existing approval only when all of those details match. A request to prepare a draft does not authorize publication.
4. Commit when authorized. Stage the scoped files, run `git diff --cached --check`, and use an English action title. Push only the approved commits to the confirmed remote and branch.
5. Use an existing PR for that branch when one is already open. For an approved new PR, default to a draft unless the user asks otherwise. For GitHub CLI, specify the approved repository, base, head and title, pass the exact body via `--body-file`, and use `--draft` when appropriate. Verify the resulting URL, head commit, base, draft state and published text.
