#!/usr/bin/env bash
# Fails if any commit in the range carries an author or committer address that is not
# a GitHub/bot noreply address, or a commit message containing a non-noreply email.
# Commit metadata becomes public on push, so run this before every push:
#   bash scripts/check-commit-identity.sh origin/main..HEAD
# It never prints an address: offending fields are shown masked. When an address
# is refused it prints how a contributor rewrites the commits of a pull request.
# CI passes the pull request's own commits only: <base branch tip>..<PR head>.
set -u
range=${1:-origin/main..HEAD}
cd "$(git rev-parse --show-toplevel)"

allowed='^([0-9]+\+)?[A-Za-z0-9._-]+@users\.noreply\.github\.com$|^noreply@github\.com$|^noreply@anthropic\.com$|^([0-9]+\+)?[A-Za-z0-9._-]+\[bot\]@users\.noreply\.github\.com$'
# Keep only the first character of the local part; anything without a local part
# becomes *** (an address is never printed in full, whatever its length).
mask() { sed -E 's/^([^@])[^@]*@.*$/\1***@***/; t; s/.*/***/'; }

status=0
refused=0
commits=$(git rev-list "$range") || { echo "FAIL: cannot resolve range $range"; exit 2; }
# Every read is checked on its own: a failed read fails the run instead of looking clean.
for c in $commits; do
  short=$(git log -1 --format=%h "$c") || { echo "FAIL: cannot read commit $c"; status=1; continue; }
  ae_val=; ce_val=
  for field in ae ce; do
    label=author; [ "$field" = ce ] && label=committer
    email=$(git log -1 --format="%$field" "$c") || { echo "FAIL: $short cannot read $label"; status=1; continue; }
    [ "$field" = ae ] && ae_val=$email || ce_val=$email
    if ! printf '%s\n' "$email" | grep -qE "$allowed"; then
      echo "FAIL: $short $label $(printf '%s' "$email" | mask)"
      status=1; refused=1
    fi
  done
  msg=$(git log -1 --format=%B "$c") || { echo "FAIL: $short cannot read message"; status=1; continue; }
  if printf '%s\n' "$ae_val" | grep -qE '^([0-9]+\+)?dependabot\[bot\]@users\.noreply\.github\.com$' \
     && [ "$ce_val" = "noreply@github.com" ]; then
    msg=$(printf '%s\n' "$msg" | grep -vE '^Signed-off-by: dependabot\[bot\] <support@github\.com>$' || true)
  fi
  # grep exits 1 for "nothing found"; anything above 1 is an error and fails the run.
  addrs=$(printf '%s\n' "$msg" | grep -oE '[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}'); rc=$?
  if [ "$rc" -gt 1 ]; then echo "FAIL: $short cannot scan message"; status=1; continue; fi
  bad=$(printf '%s\n' "$addrs" | grep -vE "$allowed" | grep -vE '@example\.(invalid|com|org)$'
        for s in "${PIPESTATUS[@]}"; do [ "$s" -gt 1 ] && exit 2; done; exit 0); rc=$?
  if [ "$rc" -gt 1 ]; then echo "FAIL: $short cannot filter message addresses"; status=1; continue; fi
  if [ -n "$bad" ]; then
    echo "FAIL: $short message contains $(printf '%s\n' "$bad" | mask | sort -u | tr '\n' ' ')"
    status=1; refused=1
  fi
done

if [ "$refused" -eq 1 ]; then
  cat <<'HELP'

This repository publishes commit metadata, so authors, committers and commit
messages may contain only GitHub noreply addresses (or a bot's noreply address).
To fix the commits listed above in your pull request:
  1. Find your noreply address on GitHub under Settings > Emails ("Keep my email
     addresses private"). It looks like 12345678+username@users.noreply.github.com.
  2. git config user.email "12345678+username@users.noreply.github.com"
  3. Rewrite the pull request's commits with that identity, for example:
       git rebase --exec 'git commit --amend --no-edit --reset-author' BASE
     where BASE is the commit your branch started from (git merge-base HEAD
     upstream/main). Remove any other address from the messages, or replace it
     with a noreply address, including Signed-off-by and Co-authored-by lines
     (git rebase -i BASE, then "reword").
  4. git push --force-with-lease to your pull request branch.
Only the commits of your pull request are checked, not the base branch.
HELP
fi
[ "$status" -eq 0 ] && echo "commit identity: OK ($(printf '%s\n' $commits | grep -c .) commits in $range)"
exit "$status"
