# PR Review Gate

This project turns three independent PR-Agent reviews into a formal GitHub review. It supports an OpenAI-compatible Chat Completions endpoint and four approval profiles. A trusted GitHub Actions workflow runs the reviewer; a dedicated GitHub App posts `APPROVE` or `REQUEST_CHANGES` and a commit check.

## Review flow

The `prepare` command resolves one open PR from a trusted `pull_request_target` event or an explicit manual PR number. It opens an `ai-review/gate` check for the reviewed revision. `review` starts the correctness, security, and quality roles in separate processes. `publish` verifies the PR revision again, submits one formal review, and concludes the check. A vendored installation uses the repository workflow `.github/workflows/pr-review-gate.yml`; the standalone distribution includes its template in `examples/target-pr-review-gate.yml`.

Reviewers use only a read-only GitHub token and the model key. The App private key is injected only into the prepare and publish jobs. All executable source, policy, and role instructions come from the trusted default branch. Pull request content is treated as data and never executed. Run these jobs on GitHub-hosted runners. Repository write collaborators are part of the credential trust boundary because they can change Actions workflows.

Each role must complete and cover the full changed-code input. Missing patches, filtered files, whole-file removals, unverified finish reasons, or partial model results lead to a non-approving outcome. The adapter depends on a pinned PR-Agent revision; update it only after its contract tests pass.

## Profiles

| Profile | Formal review behavior |
| --- | --- |
| `observe` | Reports the proposed strict verdict without a formal review; blockers fail the check and uncertainty requires human attention. |
| `strict` | Approves only when all roles report low risk and no findings. |
| `balanced` | Approves when all roles report no important concerns and at most medium risk. |
| `permissive` | Allows nonblocking correctness or quality advice at medium risk; security must be clear. |

Every active profile requests changes for a concrete blocking finding. Any failed, incomplete, stale, contradictory, or high-risk review requires human attention. The check cannot pass on such results.

## Setup

1. Install a dedicated GitHub App on the target repository with Contents read, Pull requests write, and Checks write permissions. Store its App ID as a repository Actions variable and its private key as a repository Actions secret.
2. Store the model credential as the repository Actions secret `REVIEW_API_KEY`. Set variables `PR_REVIEW_API_BASE`, `PR_REVIEW_MODEL`, and `PR_REVIEW_PROFILE` after verifying the provider's exact model ID and endpoint protocol. Use `observe` for the first live runs. On plans that support private-repository Environments, move these values into a branch-restricted Environment and add its name to each job.
3. For a new installation, copy the release package into `.github/pr-review-gate/` and copy the standalone template `examples/target-pr-review-gate.yml` to `.github/workflows/pr-review-gate.yml` on the default branch. An existing vendored installation already has that workflow. If an Environment is used, restrict it to the trusted default branch.
4. Review a normal PR, a blocking PR, and a fork PR. Confirm formal review state and check SHA before enabling required checks and `strict` profile.

The sample workflow uses `pull_request_target` for a private repository, so its executable code comes from the default branch. It never checks out or runs fork code. The adapter refuses direct use on a public repository. A protected branch or ruleset is needed if the check must prevent merges; formal reviews alone do not create a merge rule.

The endpoint and model must support the same Chat Completions request format used by PR-Agent. The configured model ID is passed through as a literal provider model name; no automatic alias or protocol fallback occurs during a review.

## Development

Use Python 3.12 or newer. Install with `pip install -e '.[test]'`, then run `python -m pytest -q`. Tests use fake GitHub API responses and fake model responses; live acceptance also checks the real GitHub App, provider, and fork behavior.
