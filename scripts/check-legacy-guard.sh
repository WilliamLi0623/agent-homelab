#!/usr/bin/env bash
# Require an identical inline throw and comment-only archival source, including
# Common.ps1, the retained compatibility helper and the old worker installer.
# Never execute PowerShell.
# Only the audited, inert v3/Invoke-V3Migration.ps1 manifest is exempt.
set -u
export LC_ALL=C
root="${LEGACY_GUARD_ROOT:-$(git rev-parse --show-toplevel)}" || exit 2
cd "$root" || exit 2
guard='throw "Legacy V2 bootstrap is retired and frozen and refuses to run."'
guardfile="deploy/bootstrap/Assert-LegacyRetired.ps1"
installer="deploy/worker/Prepare-AgentRuntime.ps1"
fail=0
checked=0

is_guarded() {
  [ -f "$1" ] && [ ! -L "$1" ] || return 1
  # This is deliberately a narrow source format, not a PowerShell parser:
  # one initial UTF-8 BOM, ASCII text, CRLF, blanks and full-line # comments;
  # the exact throw; then comments only. Archive delimiters must be standalone
  # <# / #> lines, with no nesting. Reject ALL later executable syntax, including
  # traps (which affect the whole scope), functions, preferences and invocations.
  # Archive even uninvoked script blocks as comments so proving inertness does not
  # depend on parsing braces inside PowerShell strings, expansions or here-strings.
  # #requires can import modules before execution even below the throw: reject
  # such directive lines throughout the file rather than treating them as comments.
  awk -v guard="$guard" '
    {
      line=$0
      if (NR == 1) sub(/^\357\273\277/, "", line)
      sub(/\r$/, "", line)
      # Reject bare CR, NUL, misplaced BOMs and alternate line/quote encodings.
      if (line ~ /[^\t -~]/) bad=1
      if (tolower(line) ~ /^[ \t]*#[ \t]*requires([^a-z0-9_]|$)/) bad=1
      if (archive) {
        if (line == "#>") archive=0
        else if (index(line, "<#") || index(line, "#>")) bad=1
        next
      }
      if (line ~ /^[ \t]*($|#)/) next
      if (!seen) {
        seen=1
        if (line != guard) bad=1
      } else if (line == "<#") {
        archive=1
      } else {
        bad=1
      }
    }
    END { exit (!seen || archive || bad) }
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
    echo "FAIL: legacy bootstrap entry point needs exact first inline retirement guard and comment-only archive: $f"
    fail=1
  fi
done < "$files"
[ "$checked" -gt 0 ] || { echo "FAIL: no legacy bootstrap entry points found"; fail=1; }

# Retain and validate the compatibility entry even if removed from the index.
if ! is_guarded "$guardfile"; then
  echo "FAIL: missing or ineffective retirement compatibility entry: $guardfile"
  fail=1
fi

# This separate legacy entry lives outside bootstrap. Require it even if removed
# from the index, so deletion or an untracked/symlink replacement cannot evade it.
checked=$((checked + 1))
if ! is_guarded "$installer"; then
  echo "FAIL: legacy worker installer needs exact first inline retirement guard and comment-only archive: $installer"
  fail=1
fi

[ "$fail" -eq 0 ] && echo "legacy guard: OK ($checked entry points)"
exit "$fail"
