#!/usr/bin/env bash
# Require an identical inline throw before any legacy bootstrap code, including
# Common.ps1 and the retained compatibility helper. Never execute PowerShell.
# Only the audited, inert v3/Invoke-V3Migration.ps1 manifest is exempt.
set -u
export LC_ALL=C
root="${LEGACY_GUARD_ROOT:-$(git rev-parse --show-toplevel)}" || exit 2
cd "$root" || exit 2
guard='throw "Legacy V2 bootstrap is retired and frozen and refuses to run."'
guardfile="deploy/bootstrap/Assert-LegacyRetired.ps1"
fail=0
checked=0

is_guarded() {
  [ -f "$1" ] && [ ! -L "$1" ] || return 1
  # This is deliberately a narrow source format, not a PowerShell parser.
  # Accept one initial UTF-8 BOM, CRLF, blanks and full-line # comments only.
  # Reject block comments, strings, attributes and param blocks before the throw.
  # #requires can import modules before execution even below the throw: reject
  # such directive lines throughout the file rather than treating them as comments.
  awk -v guard="$guard" '
    {
      line=$0
      if (NR == 1) sub(/^\357\273\277/, "", line)
      sub(/\r$/, "", line)
      # A bare CR could end a PowerShell comment within this awk record.
      if (line ~ /\r/) bad=1
      if (tolower(line) ~ /^[ \t]*#[ \t]*requires([^a-z0-9_]|$)/) bad=1
      if (seen || line ~ /^[ \t]*($|#)/) next
      seen=1
      if (line != guard) bad=1
    }
    END { exit (!seen || bad) }
  ' "$1"
}

# Capture git failures and use NUL delimiters so unusual filenames cannot hide
# an entry point. Include new untracked scripts as well as missing tracked files.
files=$(mktemp) || { echo "SETUP FAILED: mktemp"; exit 2; }
trap 'rm -f "$files"' EXIT
if ! git ls-files -z --cached --others --exclude-standard -- deploy/bootstrap/ > "$files"; then
  echo "FAIL: cannot enumerate legacy bootstrap files"
  exit 2
fi
while IFS= read -r -d '' f; do
  case "$f" in
    *.[pP][sS]1) ;;
    *) continue ;;
  esac
  if [ "$f" = deploy/bootstrap/v3/Invoke-V3Migration.ps1 ] && [ -f "$f" ] && [ ! -L "$f" ]; then
    continue
  fi
  checked=$((checked + 1))
  if ! is_guarded "$f"; then
    echo "FAIL: legacy bootstrap entry point without exact first inline retirement guard: $f"
    fail=1
  fi
done < "$files"
[ "$checked" -gt 0 ] || { echo "FAIL: no legacy bootstrap entry points found"; fail=1; }

# Retain and validate the compatibility entry even if removed from the index.
if ! is_guarded "$guardfile"; then
  echo "FAIL: missing or ineffective retirement compatibility entry: $guardfile"
  fail=1
fi

[ "$fail" -eq 0 ] && echo "legacy guard: OK ($checked entry points)"
exit "$fail"
