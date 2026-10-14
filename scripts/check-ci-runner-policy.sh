#!/usr/bin/env bash
# Require a job-level fork guard for every self-hosted runner in ci.yml.
# This checks the workflow block mapping style (two-space job indentation),
# not arbitrary YAML. Keep the accepted expressions explicit: merely finding
# the guard as a substring would also accept an unsafe "guard || true".
# Usage: bash scripts/check-ci-runner-policy.sh [workflow.yml]
set -eu
if [ "$#" -gt 1 ]; then
  echo "usage: $0 [workflow.yml]" >&2
  exit 2
fi
workflow=${1:-"$(dirname "$0")/../.github/workflows/ci.yml"}
if [ ! -r "$workflow" ]; then
  echo "FAIL: cannot read CI workflow" >&2
  exit 2
fi

awk '
function trim(value) {
  sub(/^[[:space:]]+/, "", value)
  sub(/[[:space:]]+$/, "", value)
  return value
}
function guarded(value) {
  value = trim(value)
  if (value ~ /^\$\{\{/ && value ~ /\}\}$/) {
    sub(/^\$\{\{[[:space:]]*/, "", value)
    sub(/[[:space:]]*\}\}$/, "", value)
  }
  # Preserve the owner-deferred race jobs without allowing an OR bypass.
  sub(/^false[[:space:]]*&&[[:space:]]*/, "", value)
  if (value ~ /^\(/ && value ~ /\)$/) {
    sub(/^\([[:space:]]*/, "", value)
    sub(/[[:space:]]*\)$/, "", value)
  }
  return value ~ /^github[.]event_name[[:space:]]*!=[[:space:]]*\047pull_request\047[[:space:]]*[|][|][[:space:]]*github[.]event[.]pull_request[.]head[.]repo[.]full_name[[:space:]]*==[[:space:]]*github[.]repository$/
}
function finish() {
  if (job && runner ~ /self-hosted/ && (conditions != 1 || !guarded(condition))) {
    printf "FAIL: self-hosted job needs the explicit fork guard at %s:%d\n", FILENAME, job
    failed = 1
  }
  job = 0; runner = ""; condition = ""; conditions = 0; field = ""
}
{
  sub(/\r$/, "")
  if ($0 ~ /^[[:space:]]*(#|$)/) next
  sub(/[[:space:]]+#.*$/, "")
  if ($0 ~ /^jobs:[[:space:]]*$/) { in_jobs = 1; next }
  if ($0 ~ /^[^[:space:]]/) { finish(); in_jobs = 0 }
  if (!in_jobs) next
  if ($0 ~ /^  [A-Za-z_][A-Za-z0-9_-]*:[[:space:]]*$/) {
    finish(); job = NR; jobs++; next
  }
  if ($0 !~ /^    /) {
    printf "FAIL: unsupported job mapping at %s:%d\n", FILENAME, NR
    failed = 1
    next
  }
  if ($0 ~ /^    [^[:space:]]/) {
    field = ""
    if ($0 ~ /^    runs-on:/) {
      field = "runner"; runner = substr($0, index($0, ":") + 1)
    } else if ($0 ~ /^    if:/) {
      field = "condition"; conditions++
      condition = trim(substr($0, index($0, ":") + 1))
      if (condition ~ /^[>|][-+]?[[:space:]]*$/) condition = ""
    }
  } else if (field == "runner") {
    runner = runner " " trim($0)
  } else if (field == "condition") {
    condition = condition " " trim($0)
  }
}
END {
  finish()
  if (!jobs) { print "FAIL: no CI jobs found"; failed = 1 }
  if (!failed) print "CI runner policy: OK"
  exit failed
}
' "$workflow"
