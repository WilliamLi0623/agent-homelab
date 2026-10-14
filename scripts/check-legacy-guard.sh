#!/usr/bin/env bash
# Fails if any legacy bootstrap entry point that can mutate infrastructure
# lacks the retirement guard as its first executable line.
#
# Every script under deploy/bootstrap/ is treated as a legacy entry point
# EXCEPT the allowlist below. The guard is one shared line dot-sourcing
# Assert-LegacyRetired.ps1 (which throws unconditionally), so no switch,
# parameter default or retained state file can bypass it. A leading
# [CmdletBinding()] attribute and param() block are tolerated because
# PowerShell requires param() first; the guard must be the first statement
# after them and before anything else (including Common.ps1).
#
# Allowlisted (unguarded by design):
#   Common.ps1 ................ read-only function library; dot-sourcing it
#                               only defines functions and local paths.
#   Assert-LegacyRetired.ps1 .. the guard itself (must throw, not source).
#   v3/*.ps1 .................. V3 migration manifest; prints the phase plan
#                               with -ShowPlan and otherwise throws. It never
#                               touches guests, state or the network.
# Regression tests: scripts/test-check-scripts.sh.
set -u
root="${LEGACY_GUARD_ROOT:-$(git rev-parse --show-toplevel)}" || exit 2
cd "$root" || exit 2
guardfile="deploy/bootstrap/Assert-LegacyRetired.ps1"
fail=0
checked=0

# Print the first executable line of a .ps1 file: skip blank lines, full-line
# comments, a leading attribute-only line ([CmdletBinding()]) and a leading
# param(...) block, which PowerShell requires before any other statement.
first_code_line() {
  awk '
    { line=$0; sub(/\r$/, "", line) }
    line ~ /^[ \t]*($|#)/ { next }
    inparam {
      o=gsub(/\(/, "(", line); c=gsub(/\)/, ")", line); depth += o - c
      if (depth <= 0) inparam=0
      next
    }
    line ~ /^[ \t]*\[[A-Za-z0-9_.]+\([^)]*\)\][ \t]*$/ { next }
    line ~ /^[ \t]*param[ \t]*\(/ {
      o=gsub(/\(/, "(", line); c=gsub(/\)/, ")", line); depth=o-c
      if (depth > 0) inparam=1
      next
    }
    { print line; exit }
  ' "$1"
}

is_guarded() { # path: first executable line dot-sources the shared guard
  printf '%s\n' "$(first_code_line "$1")" | grep -qE '^[[:space:]]*\.[[:space:]]+.*Assert-LegacyRetired\.ps1'
}

while IFS= read -r f; do
  case "$f" in
    deploy/bootstrap/Common.ps1|deploy/bootstrap/Assert-LegacyRetired.ps1|deploy/bootstrap/v3/*) continue ;;
  esac
  checked=$((checked + 1))
  if ! is_guarded "$f"; then
    echo "FAIL: legacy bootstrap entry point without retirement guard: $f"
    fail=1
  fi
done < <(git -C "$root" ls-files 'deploy/bootstrap/' | grep '\.ps1$')
[ "$checked" -gt 0 ] || { echo "FAIL: no legacy bootstrap entry points found"; fail=1; }

# The shared guard itself must exist and throw unconditionally at column zero.
if [ ! -f "$guardfile" ]; then
  echo "FAIL: missing shared guard: $guardfile"; fail=1
elif ! grep -qE '^throw ' "$guardfile"; then
  echo "FAIL: shared guard does not throw unconditionally: $guardfile"; fail=1
fi

# Synthetic controls for the matcher: unguarded scripts must be reported,
# guarded scripts (plain and param-block shapes) must be accepted.
tmp=$(mktemp -d) || { echo "SETUP FAILED: mktemp"; exit 2; }
trap 'rm -rf "$tmp"' EXIT
printf '. "$PSScriptRoot\\..\\Common.ps1"\n' > "$tmp/unguarded.ps1"
printf '. "$PSScriptRoot\\..\\Assert-LegacyRetired.ps1"\n' > "$tmp/guarded.ps1"
printf '[CmdletBinding()]\nparam(\n  [int]$FromStage=0\n)\n. "$PSScriptRoot\\Assert-LegacyRetired.ps1"\n' > "$tmp/param-guarded.ps1"
printf '[CmdletBinding()]\nparam(\n  [int]$FromStage=0\n)\n$ErrorActionPreference="Stop"\n' > "$tmp/param-unguarded.ps1"
if is_guarded "$tmp/unguarded.ps1"; then
  echo "FAIL: guard matcher accepts an unguarded synthetic script"; fail=1
fi
if ! is_guarded "$tmp/guarded.ps1"; then
  echo "FAIL: guard matcher rejects a guarded synthetic script"; fail=1
fi
if ! is_guarded "$tmp/param-guarded.ps1"; then
  echo "FAIL: guard matcher rejects a guarded synthetic param-block script"; fail=1
fi
if is_guarded "$tmp/param-unguarded.ps1"; then
  echo "FAIL: guard matcher accepts an unguarded synthetic param-block script"; fail=1
fi

[ "$fail" -eq 0 ] && echo "legacy guard: OK ($checked entry points)"
exit "$fail"
