#!/bin/bash -p
# PVE host only. No credentials are read or copied into the guest.
set -euo pipefail
HERE=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$HERE/common.sh"
require_root
mode=${1:---dry-run}
[[ $# -le 1 && ( $mode == --dry-run || $mode == --status || $mode == --live ) ]] || die 'usage: runner-reset.sh [--dry-run|--status|--live]'
CONFIG=/etc/homelab-runner/reset.conf
trusted_path "$CONFIG"
[[ -f $CONFIG ]] || die 'config must be a regular file'
# This is data, not a sourced shell script. Reject duplicate/unknown keys.
declare -A settings=()
while IFS= read -r line || [[ -n $line ]]; do
    [[ -z $line || $line == \#* ]] && continue
    [[ $line == *=* ]] || die 'config must contain key=value lines'
    key=${line%%=*}; value=${line#*=}
    case "$key" in VMID|SNAPSHOT|GUEST_SERVICE|RUNNER_DIR|IDLE_SECONDS|LOCKFILE|EXPECT_HOSTNAME) ;; *) die 'unknown config key' ;; esac
    [[ ! -v settings[$key] && -n $value ]] || die 'duplicate or empty config key'
    settings[$key]=$value
done < "$CONFIG"
VMID=${settings[VMID]:-}; SNAPSHOT=${settings[SNAPSHOT]:-}
GUEST_SERVICE=${settings[GUEST_SERVICE]:-}; RUNNER_DIR=${settings[RUNNER_DIR]:-}
IDLE_SECONDS=${settings[IDLE_SECONDS]:-}; LOCKFILE=${settings[LOCKFILE]:-}
EXPECT_HOSTNAME=${settings[EXPECT_HOSTNAME]:-}
[[ $VMID =~ ^[1-9][0-9]{2,8}$ ]] || die 'invalid VMID'
[[ $SNAPSHOT =~ ^[a-zA-Z][a-zA-Z0-9_-]{0,39}$ && $SNAPSHOT != current ]] || die 'invalid snapshot name'
service_name "$GUEST_SERVICE" || die 'invalid guest service'
[[ $RUNNER_DIR =~ ^/[a-zA-Z0-9_/-]+$ && $RUNNER_DIR != / && $RUNNER_DIR != */ ]] || die 'invalid runner install directory'
[[ $IDLE_SECONDS =~ ^[1-9][0-9]{0,3}$ ]] && (( IDLE_SECONDS <= 3600 )) || die 'invalid idle interval'
[[ $LOCKFILE =~ ^/var/lib/homelab-runner-reset/[a-zA-Z0-9_-]+\.lock$ ]] || die 'lock must be in the root-owned reset state directory'
[[ -z $EXPECT_HOSTNAME || $EXPECT_HOSTNAME =~ ^[a-zA-Z0-9][a-zA-Z0-9.-]*$ ]] || die 'invalid expected hostname'
# Do not use the commonly world-writable /run/lock directory.
trusted_path "$(dirname -- "$LOCKFILE")"
[[ ! -e $LOCKFILE && ! -L $LOCKFILE ]] || trusted_path "$LOCKFILE"
exec 9>>"$LOCKFILE"
flock -n 9 || die 'another reset is running'

# Survives host reboot. Operator reconciles this latch; there is no auto-retry.
STATE_DIR=/var/lib/homelab-runner-reset
trusted_path "$STATE_DIR"
PENDING=$STATE_DIR/pending
[[ ! -e $PENDING && ! -L $PENDING ]] || die 'pending reset: reconcile authoritative PVE state before another run'
log() {
    local entry
    entry="$(date -u +%FT%TZ) runner-reset vmid=$VMID $1"
    logger -t homelab-runner-reset -- "$entry"
    printf '%s\n' "$entry"
}
intent() {
    printf 'vmid=%s\nsnapshot=%s\nstep=%s\n' "$VMID" "$SNAPSHOT" "$1" > "$PENDING"
    sync -f "$PENDING"
    sync -f "$STATE_DIR"
    log "intent=$1"
}
refuse() { log "REFUSE: $1"; exit 1; }
trap 'log "failure; inspect pending latch and platform state before retry"' ERR

validate_target() {
    local config snapshot_config hostname snapshot_hostname
    config=$(timeout 30 pct config "$VMID" 2>/dev/null) || refuse 'not a readable LXC container'
    [[ $config == *'rootfs: '* && $config == *'unprivileged: 1'* ]] || refuse 'expected unprivileged LXC rootfs'
    hostname=$(awk '$1 == "hostname:" {print $2}' <<< "$config")
    [[ -n $hostname && ( -z $EXPECT_HOSTNAME || $hostname == "$EXPECT_HOSTNAME" ) ]] || refuse 'hostname mismatch'
    snapshot_config=$(timeout 30 pct config "$VMID" --snapshot "$SNAPSHOT" 2>/dev/null) || refuse 'snapshot does not exist'
    [[ $snapshot_config == *'rootfs: '* && $snapshot_config == *'unprivileged: 1'* ]] || refuse 'snapshot is not an unprivileged LXC'
    snapshot_hostname=$(awk '$1 == "hostname:" {print $2}' <<< "$snapshot_config")
    [[ $snapshot_hostname == "$hostname" ]] || refuse 'snapshot hostname mismatch'
}
guest_state() {
    local state
    state=$(timeout 30 pct status "$VMID" 2>/dev/null) || refuse 'container state unknown'
    case "$state" in 'status: running') printf running ;; 'status: stopped') printf stopped ;; *) refuse 'container state unknown' ;; esac
}
worker_absent() {
    local result
    # pct itself can fail with exit 1: never confuse that with pgrep's no-match.
    result=$(timeout 30 pct exec "$VMID" -- /bin/bash -p -c '
set -euo pipefail
PATH=/usr/sbin:/usr/bin:/sbin:/bin
if pgrep -x Runner.Worker >/dev/null; then
    printf busy
else
    rc=$?
    [[ $rc == 1 ]] || exit 2
    printf absent
fi' 2>/dev/null) || refuse 'Worker probe unknown'
    case "$result" in busy) return 1 ;; absent) return 0 ;; *) refuse 'Worker probe unknown' ;; esac
}
dirty_state() {
    local result
    # Only directory entries and a root-owned timestamp marker; no credentials.
    # Guest-side errors are not a clean observation. Never follow symlinks.
    result=$(timeout 30 pct exec "$VMID" -- /bin/bash -p -s -- "$RUNNER_DIR/_diag" <<'GUEST'
set -euo pipefail
PATH=/usr/sbin:/usr/bin:/sbin:/bin
diag=$1
marker=/var/lib/homelab-runner/snapshot-marker
[[ -d $diag && ! -L $diag && -f $marker && ! -L $marker ]]
[[ $(stat -c '%u:%a' -- "$marker") == 0:644 ]]
[[ ! -L /var/lib/homelab-runner && $(stat -c '%u:%a' /var/lib/homelab-runner) == 0:755 ]]
find "$diag" -maxdepth 1 -type f -name 'Worker_*.log' -newer "$marker" -printf 'dirty\n' -quit
GUEST
    ) || refuse 'dirty observation unknown'
    case "$result" in '') printf clean ;; dirty) printf dirty ;; *) refuse 'invalid dirty observation' ;; esac
}

validate_target
[[ $(guest_state) == running ]] || refuse 'container must already be running'
dirty=$(dirty_state)
idle=yes
for ((sample=0; sample<=IDLE_SECONDS; sample++)); do
    if ! worker_absent; then idle=no; break; fi
    (( sample == IDLE_SECONDS )) || sleep 1
done
log "mode=$mode dirty=$dirty idle=$idle interval=$IDLE_SECONDS"
[[ $dirty == dirty && $idle == yes ]] || exit 0
[[ $mode == --live ]] || { log 'would stop runner, recheck Worker, shutdown, rollback, start, verify'; exit 0; }

# Revalidate immediately before the first mutation, while still holding flock.
validate_target
intent stop-runner
timeout 90 pct exec "$VMID" -- systemctl stop -- "$GUEST_SERVICE" >/dev/null 2>&1 || refuse 'runner stop outcome unknown'
service_state=$(timeout 30 pct exec "$VMID" -- systemctl show -p ActiveState --value -- "$GUEST_SERVICE" 2>/dev/null) || refuse 'service state unknown'
[[ $service_state == inactive ]] || refuse 'runner did not become inactive'
worker_absent || refuse 'Worker appeared after stopping runner; operator must reconcile'
intent shutdown
started=$SECONDS
shutdown_rc=0
timeout 75 pct shutdown "$VMID" --timeout 60 >/dev/null 2>&1 || shutdown_rc=$?
elapsed=$((SECONDS - started))
state=$(guest_state)
if [[ $state == running ]]; then
    # An early error is not a shutdown timeout. Never stop on that error.
    (( shutdown_rc != 0 && elapsed >= 60 )) || refuse 'shutdown did not reach a known timeout'
    intent stop-after-timeout
    timeout 60 pct stop "$VMID" >/dev/null 2>&1 || refuse 'stop outcome unknown'
    [[ $(guest_state) == stopped ]] || refuse 'stop not confirmed'
fi
[[ $(guest_state) == stopped ]] || refuse 'shutdown not confirmed'
intent rollback
timeout 180 pct rollback "$VMID" "$SNAPSHOT" >/dev/null 2>&1 || refuse 'rollback outcome unknown'
[[ $(guest_state) == stopped ]] || refuse 'post-rollback state unexpected'
intent start
timeout 90 pct start "$VMID" >/dev/null 2>&1 || refuse 'start outcome unknown'
[[ $(guest_state) == running ]] || refuse 'start not confirmed'
ready=no
for ((attempt=0; attempt<60; attempt++)); do
    if timeout 10 pct exec "$VMID" -- systemctl is-active --quiet "$GUEST_SERVICE" >/dev/null 2>&1; then ready=yes; break; fi
    sleep 2
done
[[ $ready == yes ]] || refuse 'runner service not active after start'
log 'reset complete; runner service active (GitHub online state not established)'
rm -- "$PENDING"
sync -f "$STATE_DIR"
