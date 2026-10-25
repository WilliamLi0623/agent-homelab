#!/bin/bash -p
set -euo pipefail
HERE=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$HERE/common.sh"
require_root
mode=${1:---dry-run}
[[ $# -le 1 && ( $mode == --dry-run || $mode == --print || $mode == --apply ) ]] || die 'usage: install-egress.sh [--dry-run|--print|--apply]'
service_name "${RUNNER_SERVICE:-}" || die 'set RUNNER_SERVICE to the runner systemd unit'
vars=/etc/homelab-runner/egress-vars.nft
trusted_path "$vars"
[[ -f $vars ]] || die 'vars must be a regular file'
trusted_path "$HERE"
for file in common.sh egress.nft render-egress.py verify-egress.sh verify-egress.py homelab-runner-egress.service worker_identity.py; do
    trusted_path "$HERE/$file"
done
# Bind the protected UID to the root-managed unit, not installation ownership.
runner_user=$(systemctl show -p User --value -- "$RUNNER_SERVICE")
[[ -n $runner_user ]] || die 'runner service must name a non-root account'
runner_uid=$(id -u -- "$runner_user")
python3 -I -S "$HERE/worker_identity.py" --report "$runner_uid"
candidate=$(mktemp)
trap 'rm -f -- "$candidate"' EXIT
python3 -I -S "$HERE/render-egress.py" "$HERE/egress.nft" "$vars" > "$candidate"
if [[ $mode == --print ]]; then
    cat -- "$candidate"
    exit 0
fi
nft -c -f "$candidate"
if [[ $mode == --dry-run ]]; then
    printf 'CHECKED: would install rules, require egress before runner, and enable egress unit\n'
    exit 0
fi
# The supplied bundle must be staged by root in a trusted directory first.
# Refuse active jobs during installation; operator stops the runner beforehand.
state=$(systemctl show -p ActiveState --value -- "$RUNNER_SERVICE")
[[ $state == inactive ]] || die 'runner service must be inactive before install'
systemctl is-active --quiet homelab-runner-witness.service || die 'install and start witness before egress/runner'
for dir in /etc/homelab-runner /usr/local/lib/homelab-runner /etc/systemd/system /etc/systemd/system/"$RUNNER_SERVICE".d; do
    [[ ! -e $dir && ! -L $dir ]] || trusted_path "$dir"
    trusted_path "$(dirname -- "$dir")"
    install -d -o root -g root -m 0755 -- "$dir"
done
# Refuse existing symlink destinations before install(1) follows them.
destinations=(/etc/homelab-runner/egress-applied.nft
    /etc/systemd/system/homelab-runner-egress.service
    /etc/systemd/system/"$RUNNER_SERVICE".d/20-egress.conf)
for file in verify-egress.sh verify-egress.py render-egress.py; do
    destinations+=("/usr/local/lib/homelab-runner/$file")
done
for file in "${destinations[@]}"; do
    [[ ! -e $file && ! -L $file ]] || trusted_path "$file"
done
install -o root -g root -m 0644 -- "$candidate" /etc/homelab-runner/egress-applied.nft
chmod 0644 -- "$vars"
chown root:root -- "$vars"
install -o root -g root -m 0644 -- "$HERE/homelab-runner-egress.service" /etc/systemd/system/homelab-runner-egress.service
for file in verify-egress.sh verify-egress.py render-egress.py; do
    install -o root -g root -m 0755 -- "$HERE/$file" "/usr/local/lib/homelab-runner/$file"
done
printf '[Unit]\nBindsTo=homelab-runner-egress.service homelab-runner-witness.service\nAfter=homelab-runner-egress.service homelab-runner-witness.service\n' > /etc/systemd/system/"$RUNNER_SERVICE".d/20-egress.conf
chmod 0644 /etc/systemd/system/"$RUNNER_SERVICE".d/20-egress.conf
systemctl daemon-reload
systemctl enable homelab-runner-egress.service
systemctl restart homelab-runner-egress.service
systemctl is-active --quiet homelab-runner-egress.service
nft list table inet homelab_runner_egress >/dev/null
printf 'INSTALLED: rules active; verify as runner before admitting jobs\n'
