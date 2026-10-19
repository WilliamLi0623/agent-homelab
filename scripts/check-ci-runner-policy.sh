#!/bin/bash -p
# Require the reviewed CI and manual reset-acceptance workflow contracts.
# Unsupported YAML or routing fails closed; see the parser for the accepted subset.
# Usage: ./scripts/check-ci-runner-policy.sh [workflow.yml]
# No argument checks both workflows and their directory inventory. An explicit
# runner-reset-acceptance.yml selects the manual contract; other fixture names
# select the unchanged CI contract. Either entry in workflows/ checks both.
# Native entry uses -p to ignore inherited SHELLOPTS/BASHOPTS and BASH_ENV
# before the body starts. The Python entry refuses those exported variables.
# An explicit caller must also use bash -p; an already compromised parent Bash
# can skip any script before it runs. -p does not grant operating-system rights.
set -eu
if [ "$#" -gt 1 ]; then
  echo "usage: $0 [workflow.yml]" >&2
  exit 2
fi
workflow=${1:-"$(dirname "$0")/../.github/workflows/ci.yml"}
if [ ! -f "$workflow" ] || [ -L "$workflow" ] || [ ! -r "$workflow" ]; then
  echo "FAIL: cannot read a regular CI policy workflow" >&2
  exit 2
fi

# Use the strict stdlib parser consistently, regardless of optional PyYAML
# installations. A missing interpreter is a failure, never a policy success.
if ! command -v python3 >/dev/null 2>&1; then
  echo "FAIL: CI runner policy requires python3" >&2
  exit 2
fi
exec python3 -I -S "$(dirname "$0")/check-ci-runner-policy.py" "$workflow"
