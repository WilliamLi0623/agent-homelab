#!/usr/bin/env bash
# Fails if any commit in the range carries an author or committer address that is not
# a GitHub/bot noreply address, or a commit message containing a non-noreply email.
# Commit metadata becomes public on push, so run this before every push:
#   bash scripts/check-commit-identity.sh origin/main..HEAD
# It never prints an address: offending fields are shown masked.
set -u
range=${1:-origin/main..HEAD}
cd "$(git rev-parse --show-toplevel)"

allowed='^([0-9]+\+)?[A-Za-z0-9._-]+@users\.noreply\.github\.com$|^noreply@github\.com$|^noreply@anthropic\.com$|^[A-Za-z0-9._-]+\[bot\]@users\.noreply\.github\.com$'
# Keep only the first character of the local part; anything without a local part
# becomes *** (an address is never printed in full, whatever its length).
mask() { sed -E 's/^([^@])[^@]*@.*$/\1***@***/; t; s/.*/***/'; }

status=0
commits=$(git rev-list "$range") || { echo "FAIL: cannot resolve range $range"; exit 2; }
for c in $commits; do
  for field in ae ce; do
    email=$(git log -1 --format="%$field" "$c")
    if ! printf '%s\n' "$email" | grep -qE "$allowed"; then
      label=author; [ "$field" = ce ] && label=committer
      echo "FAIL: $(git log -1 --format=%h "$c") $label $(printf '%s' "$email" | mask)"
      status=1
    fi
  done
  bad=$(git log -1 --format=%B "$c" | grep -oE '[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}' | grep -vE "$allowed" | grep -vE '@example\.(invalid|com|org)$' || true)
  if [ -n "$bad" ]; then
    echo "FAIL: $(git log -1 --format=%h "$c") message contains $(printf '%s\n' "$bad" | mask | sort -u | tr '\n' ' ')"
    status=1
  fi
done

[ "$status" -eq 0 ] && echo "commit identity: OK ($(printf '%s\n' $commits | grep -c .) commits in $range)"
exit "$status"
