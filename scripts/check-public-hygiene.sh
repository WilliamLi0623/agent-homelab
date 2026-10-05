#!/usr/bin/env bash
# Fails if tracked files contain material SECURITY.md forbids in a public repo.
# Generic patterns only: never put real hostnames, subnets or names in this file.
# Test fixtures (*_test.go) may use private-range examples because production
# code validates them; everything else must use documentation values
# (RFC 5737 192.0.2.0/24, example.invalid, <user>).
# Output names file:line only, never the matched text, so a CI log cannot leak the
# value it found. A search error (git grep exit > 1) fails the run.
# Regression tests: scripts/test-check-scripts.sh.
set -u
cd "$(git rev-parse --show-toplevel)" || exit 2
scope=()
case "${1:-}" in
  --cached) scope=(--cached) ;; # scan the staged snapshot (pre-commit use)
  "") ;;
  *) echo "usage: $0 [--cached]"; exit 2 ;;
esac
excludes=(':!ui/package-lock.json' ':!go.sum' ':!scripts/check-public-hygiene.sh')
status=0

report() { # description, git-grep -n output
  echo "FAIL: $1"
  printf '%s\n' "$2" | cut -d: -f1,2 | sed 's/^/  /'
  status=1
}

check() { # description, regex, extra pathspecs...
  local desc=$1 re=$2; shift 2
  local out rc
  out=$(git grep "${scope[@]}" -nIE -e "$re" -- . "${excludes[@]}" "$@"); rc=$?
  if [ "$rc" -gt 1 ]; then echo "FAIL: search error (git grep exit $rc): $desc"; status=1; return; fi
  [ -n "$out" ] && report "$desc" "$out"
  return 0
}

check "private IPv4 address outside test fixtures" \
  '\b(10\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}|192\.168\.[0-9]{1,3}\.[0-9]{1,3}|172\.(1[6-9]|2[0-9]|3[01])\.[0-9]{1,3}\.[0-9]{1,3})\b' ':!*_test.go'
check "tailnet/CGNAT (100.64.0.0/10) address outside test fixtures" \
  '\b100\.(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7])\.[0-9]{1,3}\.[0-9]{1,3}\b' ':!*_test.go'
check "IPv6 unique local (fc00::/7) address outside test fixtures" \
  '\b[fF][cCdD][0-9a-fA-F]{2}:[0-9a-fA-F]{0,4}:[0-9a-fA-F:]*[0-9a-fA-F]' ':!*_test.go'
check "host path to a key or token file (use an environment variable name)" \
  '/root/[A-Za-z0-9._-]*(key|token|secret)([^A-Za-z0-9._$-]|$)' ':!*_test.go'
check "tunnel identifier (UUID next to the word tunnel)" \
  '[Tt]unnel[^|]{0,80}[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}' ':!*_test.go'
check "Windows user profile path with a real user name" \
  'C:\\{1,2}Users\\{1,2}[^\\<"`'"'"' ]+' ':!*_test.go'
check "private key block" '-----BEGIN [A-Z ]*PRIVATE KEY-----'
check "credential-shaped token" \
  '(\bghp_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}|\bsk-[A-Za-z0-9_-]{20,}|\bAKIA[0-9A-Z]{16}\b|\bxox[abp]-[A-Za-z0-9-]{10,})'

# Windows paths in tests must not carry real user names either.
out=$(git grep "${scope[@]}" -nIE 'C:\\{1,2}Users\\{1,2}[^\\<"`'"'"' ]+' -- '*_test.go' "${excludes[@]}"); rc=$?
if [ "$rc" -gt 1 ]; then echo "FAIL: search error (git grep exit $rc): test fixture paths"; status=1; fi
out=$(printf '%s\n' "$out" | grep -viE 'Users\\{1,2}(test|user|public|default)\\' | grep -v '^$')
[ -n "$out" ] && report "real user name in test fixture path" "$out"

[ "$status" -eq 0 ] && echo "public hygiene: OK"
exit "$status"
