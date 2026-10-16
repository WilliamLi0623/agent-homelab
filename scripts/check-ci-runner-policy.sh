#!/bin/bash -p
# Require explicit trusted-actor routing and action/credential policy in ci.yml.
# Unsupported YAML or routing fails closed; see the parser for the accepted subset.
# Usage: ./scripts/check-ci-runner-policy.sh [workflow.yml]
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
if [ ! -r "$workflow" ]; then
  echo "FAIL: cannot read CI workflow" >&2
  exit 2
fi

# Use the strict stdlib parser consistently, regardless of optional PyYAML
# installations. A missing interpreter is a failure, never a policy success.
if ! command -v python3 >/dev/null 2>&1; then
  echo "FAIL: CI runner policy requires python3" >&2
  exit 2
fi
exec python3 -I -S "$(dirname "$0")/check-ci-runner-policy.py" "$workflow"
