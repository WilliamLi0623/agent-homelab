#!/bin/bash -p
# Source-only companion. No installation, timer or default live mode.
set -euo pipefail
HERE=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$HERE/common.sh"
require_root
trusted_path "$HERE"
trusted_path "$HERE/runner_jit.py"
ulimit -c 0
exec python3 -I -S "$HERE/runner_jit.py" "$@"
