#!/bin/bash -p
set -euo pipefail
PATH=/usr/sbin:/usr/bin:/sbin:/bin
export PATH
(( EUID != 0 )) || { printf 'FAIL: run verification as the non-root runner user\n' >&2; exit 1; }
HERE=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
[[ $# -le 1 && ( ${1:-} == '' || ${1:-} == --dry-run ) ]] || { printf 'usage: verify-egress.sh [--dry-run]\n' >&2; exit 2; }
exec timeout 60 python3 -I -S "$HERE/verify-egress.py" "$@"
