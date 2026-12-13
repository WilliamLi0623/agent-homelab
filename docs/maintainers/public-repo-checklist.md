# Making the repository public: checklist

Ordered steps for switching this repository from private to public, and for the first
hours after. It is derived from the 2026-12-11 pre-publication audits of the Git
content and of the GitHub-side settings. Every step that changes a setting, deletes
something or changes visibility is the owner's action; this list authorizes nothing by
itself. Commands use `gh` with `R=<owner>/<repo>` set in the shell; nothing here needs
a value that is not already visible on the repository page.

After each step, run its check and keep the output in private notes. Stop at the first
check that does not match.

**Making the repository public is effectively irreversible.** Anyone can clone or fork
it within minutes, and copies keep everything. Switching back to private does not
recall them. Old Git objects and pull request refs also stay fetchable **by SHA**
after the switch: the owner cannot delete pull request refs, and only GitHub Support
can purge unreferenced objects. For the record, a read-only check on 2026-12-12 found
that all 42 references to pre-cleanup commits in the tree, and the three old SHAs
named in `AGENTS.md`, still resolve on GitHub.

## Before the switch

1. **Take the self-hosted runner off the repository.** A pull request from a fork
   can rewrite the workflow file, so any `pull_request` workflow that can reach a
   self-hosted runner lets strangers run code on that host.
   - First merge the workflow change that moves every job to GitHub-hosted runners.
   - Stop the runner service on its guest, then remove the registration:
     Settings > Actions > Runners > the runner > Remove, or
     `gh api "repos/$R/actions/runners"` to read its `id` and
     `gh api -X DELETE "repos/$R/actions/runners/<id>"`.
   - Check: `gh api "repos/$R/actions/runners" --jq .total_count` prints `0`, and no
     workflow file on `main` contains `self-hosted`
     (`git grep -n self-hosted origin/main -- .github/workflows` prints nothing).
2. **Make sure no open pull request adds a `pull_request_target` workflow.** The
   draft that added `pr-review-gate.yml` was closed unmerged; if any such pull request
   is open again, close it or give it a fresh security review first.
   - `gh pr list --state open`; `gh pr close <number>` if needed.
   - Check: `gh pr list --state open` no longer lists it, and
     `git grep -n pull_request_target origin/main -- .github` prints nothing.
3. **Run the tree scanner on the exact tip to be published** and read every open
   finding:

   ```sh
   git archive origin/main | tar -x -C "$SCAN_DIR"
   python3 -B tools/publish/verify_tree.py --root "$SCAN_DIR" \
     --allowlist docs/maintainers/tree-scan-allowlist.toml \
     --repo . --published=--remotes=origin --report "$SCAN_DIR.json"
   ```

   Also run `bash scripts/check-public-hygiene.sh` and a gitleaks scan over all refs.
   - Check: every remaining finding is either fixed or knowingly accepted.
4. **Acknowledge what old history publishes.** The audit found that pull request
   refs 1 to 8 still reach pre-cleanup history, that one commit on `main` carries a
   personal author address, and that `main`'s history once named a tunnel
   identifier. Pull request refs cannot be deleted by the owner, and these objects
   become fetchable by anyone, by SHA, for as long as GitHub keeps them. Rotate or
   retire any identifier that history exposes (for example the tunnel) before the
   switch. If the old objects must not be served, ask GitHub Support to purge
   unreferenced objects before switching; nothing in the repository settings does it.
   - Check: the owner has recorded the decision on the board.
5. **Review installed GitHub Apps.** On a public repository, strangers' comments
   and pull requests can trigger app activity that spends the owner's quota.
   - Account settings > Applications > Installed GitHub Apps > Configure: limit each
     app to the repositories that need it, or remove this repository from it.
   - Check: each remaining app is intended for this repository.
6. **Decide the Actions log retention.** Run logs stay readable for the retention
   period (today 90 days) and become public with the repository.
   Settings > Actions > General > "Artifact and log retention".
   - Read: `gh api "repos/$R/actions/permissions/artifact-and-log-retention"`.
   - To shorten (applies to logs and artifacts):
     `gh api -X PUT "repos/$R/actions/permissions/artifact-and-log-retention" -F days=<n>`.
   - Check: the read-back shows the chosen `days`, and the decision is on the board.
7. **Optional clean-ups, each an explicit owner decision:**
   - *Setting:* Settings > General > "Automatically delete head branches", so future
     merged branches are removed. This changes nothing that exists today.
   - *Destructive:* delete old workflow runs and their logs: `gh run list -R "$R"
     --limit 1000` to list them and `gh run delete <run-id> -R "$R"` per run. Deleted
     runs cannot be restored.
   - *Destructive:* the 11 remote branches that are not merged into `main`
     (`git branch -r --no-merged origin/main`). Delete each one
     (`git push origin --delete <branch>`) only after the owner confirms that branch;
     every branch that is kept becomes public.
   - Purge Actions caches (`gh cache delete --all -R "$R"`), and confirm that Projects
     contain nothing private (or turn Projects off under Settings > General > Features).

## The switch

8. Settings > General > Danger Zone > Change visibility > Public, or
   `gh repo edit "$R" --visibility public --accept-visibility-change-consequences`.
   - Check: `gh api "repos/$R" --jq .visibility` prints `public`.

## Right after the switch

Some of these settings can only be read or changed once the repository is public.

9. **Enable private vulnerability reporting first**, so the channel that `SECURITY.md`
    names exists (its fallback covers the minutes in between).
    Settings > Code security > Private vulnerability reporting > Enable.
    - `gh api -X PUT "repos/$R/private-vulnerability-reporting"`
    - Check: `gh api "repos/$R/private-vulnerability-reporting" --jq .enabled` prints
      `true`, and the Security tab shows "Report a vulnerability" in a signed-out
      browser. Also confirm that Issues are enabled, because `SECURITY.md` uses a
      detail-free issue as the fallback contact request.
10. **Require approval for all external contributors' workflow runs.**
    Settings > Actions > General > "Approval for running fork pull request workflows
    from contributors" > "Require approval for all external contributors".
    - `gh api -X PUT "repos/$R/actions/permissions/fork-pr-contributor-approval" -f approval_policy=all_external_contributors`
    - Check: `gh api "repos/$R/actions/permissions/fork-pr-contributor-approval" --jq .approval_policy` prints
      `all_external_contributors`.
11. **Allow only GitHub-owned actions** (all workflows use `actions/*` pinned by SHA).
    Settings > Actions > General > Actions permissions > "Allow <owner>, and select
    non-<owner>, actions and reusable workflows" with only "Allow actions created by
    GitHub" ticked.
    - `gh api -X PUT "repos/$R/actions/permissions" -F enabled=true -f allowed_actions=selected -F sha_pinning_required=true`
    - `gh api -X PUT "repos/$R/actions/permissions/selected-actions" -F github_owned_allowed=true -F verified_allowed=false`
    - Check: `gh api "repos/$R/actions/permissions"` shows `"allowed_actions":"selected"`
      and `"sha_pinning_required":true`.
12. **Keep the default `GITHUB_TOKEN` read-only** and do not let Actions approve
    pull requests. Settings > Actions > General > Workflow permissions.
    - `gh api -X PUT "repos/$R/actions/permissions/workflow" -f default_workflow_permissions=read -F can_approve_pull_request_reviews=false`
    - Check: `gh api "repos/$R/actions/permissions/workflow"`.
13. **Enable secret scanning with push protection, and Dependabot alerts.**
    Settings > Code security.
    - `gh api -X PATCH "repos/$R" --input - <<<'{"security_and_analysis":{"secret_scanning":{"status":"enabled"},"secret_scanning_push_protection":{"status":"enabled"}}}'`
    - `gh api -X PUT "repos/$R/vulnerability-alerts"`
    - `gh api -X PUT "repos/$R/automated-security-fixes"` (Dependabot security
      updates; optional, the owner's choice)
    - Check: `gh api "repos/$R" --jq .security_and_analysis`, and
      `gh api "repos/$R/vulnerability-alerts"` succeeds (HTTP 204). Then read any
      secret-scanning alerts raised on existing history.
14. **Protect `main`.** The existing ruleset must stay active with no bypass actors,
    block deletion and non-fast-forward updates, and require the aggregate check
    `CI required result` from GitHub Actions.
    - `gh api "repos/$R/rulesets"` and `gh api "repos/$R/rulesets/<id>"`.
    - Check: `enforcement` is `active`, `bypass_actors` is empty, and the rules include
      `deletion`, `non_fast_forward` and `required_status_checks` naming the check.
      If the hosted-runner change renamed the aggregate job, update the required check
      to the new name before the next merge.
15. **Look at the repository as a stranger** in a signed-out browser: the README,
    the Security policy page, the Actions tab, and Settings-dependent pages such as
    runners (none should be listed).
16. **Watch the first outside pull requests.** Approve a fork workflow run only after
    reading the whole diff; never approve a run that changes `.github/`, `scripts/`,
    tests or build inputs without a review.
