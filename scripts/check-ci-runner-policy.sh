#!/bin/bash -p
# Require the reviewed GitHub Actions workflow contracts.
# Unsupported YAML or routing fails closed; see the parser for the accepted subset.
# Usage: ./scripts/check-ci-runner-policy.sh [--self-hosted] [workflow.yml]
# No argument checks .github/workflows/verify.yml against the hosted-only rules,
# the .github/workflows inventory, and the preserved self-hosted workflows in
# deploy/runner/workflows/ against the contracts they ran under. An explicit
# file is checked against the hosted contract, or with --self-hosted against
# the preserved contract its filename selects; a file inside a workflows
# directory also checks that directory's inventory.
# Native entry uses -p to ignore inherited SHELLOPTS/BASHOPTS and BASH_ENV
# before the body starts. The Python entry refuses those exported variables.
# An explicit caller must also use bash -p; an already compromised parent Bash
# can skip any script before it runs. -p does not grant operating-system rights.
set -eu
mode=()
if [ "${1:-}" = --self-hosted ]; then
  mode=(--self-hosted)
  shift
fi
if [ "$#" -gt 1 ]; then
  echo "usage: $0 [--self-hosted] [workflow.yml]" >&2
  exit 2
fi
workflow=${1:-"$(dirname "$0")/../.github/workflows/verify.yml"}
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
exec python3 -I -S "$(dirname "$0")/check-ci-runner-policy.py" "${mode[@]}" "$workflow"
