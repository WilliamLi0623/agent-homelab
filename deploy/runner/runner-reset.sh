#!/bin/bash -p
# PVE host only. No credentials are read or copied into the guest.
set -euo pipefail
HERE=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$HERE/common.sh"
require_root
mode=${1:---dry-run}
[[ ( $# -le 1 && ( $mode == --dry-run || $mode == --status || $mode == --live || $mode == --reconcile-admission ) ) || ( $# == 2 && ( $mode == --clear-pending || $mode == --reset-conversions ) && $2 == --confirm-reconciled ) || ( $# == 3 && ( $mode == --record-baseline || $mode == --bootstrap-release ) && $2 == --confirm-baseline ) ]] || die 'usage: runner-reset.sh [--dry-run|--status|--live|--reconcile-admission] | --clear-pending|--reset-conversions --confirm-reconciled | --record-baseline|--bootstrap-release --confirm-baseline SNAPSHOT'
CONFIG=/etc/homelab-runner/reset.conf
trusted_path "$CONFIG"
[[ -f $CONFIG ]] || die 'config must be a regular file'
# This is data, not a sourced shell script. Reject duplicate/unknown keys.
declare -A settings=()
while IFS= read -r line || [[ -n $line ]]; do
    [[ -z $line || $line == \#* ]] && continue
    [[ $line == *=* ]] || die 'config must contain key=value lines'
    key=${line%%=*}; value=${line#*=}
    case "$key" in VMID|SNAPSHOT|GUEST_SERVICE|RUNNER_DIR|RUNNER_UID|IDLE_SECONDS|LOCKFILE|EXPECT_HOSTNAME|DIRTY_BUSY_TICKS) ;; *) die 'unknown config key' ;; esac
    [[ ! -v settings[$key] && -n $value ]] || die 'duplicate or empty config key'
    settings[$key]=$value
done < "$CONFIG"
VMID=${settings[VMID]:-}; SNAPSHOT=${settings[SNAPSHOT]:-}
GUEST_SERVICE=${settings[GUEST_SERVICE]:-}; RUNNER_DIR=${settings[RUNNER_DIR]:-}
RUNNER_UID=${settings[RUNNER_UID]:-}
IDLE_SECONDS=${settings[IDLE_SECONDS]:-}; LOCKFILE=${settings[LOCKFILE]:-}
EXPECT_HOSTNAME=${settings[EXPECT_HOSTNAME]:-}
DIRTY_BUSY_TICKS=${settings[DIRTY_BUSY_TICKS]:-60}
[[ $DIRTY_BUSY_TICKS =~ ^[1-9][0-9]{0,3}$ ]] || die 'invalid dirty busy tick limit'
[[ $VMID =~ ^[1-9][0-9]{2,8}$ ]] || die 'invalid VMID'
# Exclude protected guests before any PVE call, including latch reconciliation.
(( VMID != 101 && VMID != 210 && (VMID < 3900 || VMID > 4999) )) || die 'protected VMID: reset forbidden'
[[ $SNAPSHOT =~ ^[a-zA-Z][a-zA-Z0-9_-]{0,39}$ && $SNAPSHOT != current ]] || die 'invalid snapshot name'
service_name "$GUEST_SERVICE" || die 'invalid guest service'
[[ $RUNNER_DIR =~ ^/[a-zA-Z0-9_/-]+$ && $RUNNER_DIR != / && $RUNNER_DIR != */ ]] || die 'invalid runner install directory'
[[ $RUNNER_UID =~ ^[1-9][0-9]{0,9}$ ]] && (( RUNNER_UID < 4294967295 )) || die 'invalid runner UID'
[[ $IDLE_SECONDS =~ ^[1-9][0-9]{0,3}$ ]] && (( IDLE_SECONDS <= 3600 )) || die 'invalid idle interval'
[[ $LOCKFILE =~ ^/var/lib/homelab-runner-reset/[a-zA-Z0-9_-]+\.lock$ ]] || die 'lock must be in the root-owned reset state directory'
[[ $EXPECT_HOSTNAME =~ ^[a-zA-Z0-9][a-zA-Z0-9.-]*$ ]] || die 'invalid expected hostname'
# Do not use the commonly world-writable /run/lock directory.
trusted_path "$(dirname -- "$LOCKFILE")"
[[ ! -e $LOCKFILE && ! -L $LOCKFILE ]] || trusted_path "$LOCKFILE"
exec 9>>"$LOCKFILE"
flock -n 9 || die 'another reset is running'

# Survives host reboot. Operator reconciles this latch; there is no auto-retry.
STATE_DIR=/var/lib/homelab-runner-reset
trusted_path "$STATE_DIR"
PENDING=$STATE_DIR/pending
log() {
    local entry
    entry="$(date -u +%FT%TZ) runner-reset vmid=$VMID $1"
    printf '%s\n' "$entry" >&2
    logger -t homelab-runner-reset -- "$entry"
}
intent() {
    local record
    record=$(mktemp "$STATE_DIR/.pending.XXXXXX") || exit 1
    printf 'vmid=%s\nsnapshot=%s\nhostname=%s\nstep=%s\n' "$VMID" "$SNAPSHOT" "$EXPECT_HOSTNAME" "$1" > "$record" || exit 1
    sync -f "$record" || exit 1
    mv -T -- "$record" "$PENDING" || exit 1
    sync -f "$PENDING" || exit 1
    sync -f "$STATE_DIR" || exit 1
    log "intent=$1"
}
refuse() {
    if [[ $1 == 'Worker probe unknown' ]]; then
        log 'ALERT: Worker probe unknown; inspect witness and runner layout; reset remains refused'
    fi
    log "REFUSE: $1"
    exit 1
}
trap 'log "failure; inspect pending latch and platform state before retry"' ERR

pending_status() {
    log 'pending reset: UNKNOWN outcome; automatic work is stopped because a prior live step has no confirmed completion'
    if [[ -f $PENDING && ! -L $PENDING ]]; then
        trusted_path "$PENDING"
        # Never print arbitrary latch contents.
        local key value
        while IFS='=' read -r key value; do
            if [[ $key == step ]]; then
                case "$value" in
                    stuck-stop-runner|stop-runner|shutdown|rollback|start|bootstrap-release|release|start-runner) log "unconfirmed step=$value" ;;
                    *) log 'unconfirmed step=unrecognized; inspect the protected record locally' ;;
                esac
            fi
        done < "$PENDING"
    fi
    log 'RECOVERY: disable timer; read the PVE shutdown task log and confirm its terminal result; run pct status for the configured VMID; stop manually only after an operator decision; reconcile all other pending operations and preserve evidence'
    log 'RECOVERY: for stuck-stop-runner, reconcile the original service stop with guest systemd state/job records and Worker absence; never resubmit an uncertain stop; keep STUCK until owner recovery'
    log 'RECOVERY: after reconciliation run runner-reset.sh --clear-pending --confirm-reconciled; this revalidates VMID, snapshot and hostname and clears only the latch; then observe with --status/--dry-run'
}
# No PVE call, including status/config, is allowed on an automatic retry.
if [[ -e $PENDING || -L $PENDING ]]; then
    pending_status
    [[ $mode == --clear-pending || $mode == --reconcile-admission ]] || exit 1
fi

trusted_path "$HERE/host-admission.sh"
source "$HERE/host-admission.sh"
admission_bootstrap_fence "${3:-}"
admission_load

# Host-only ticks survive reboot; neither date nor guest state can age them out.
# Validate retained records even when the current observation would be clean.
BUSY=$STATE_DIR/dirty-busy
STUCK=$STATE_DIR/stuck
busy_ticks=0
busy_identity=$(printf 'vmid=%s\nsnapshot=%s\nhostname=%s' "$VMID" "$SNAPSHOT" "$EXPECT_HOSTNAME")
check_busy_record() {
    local file=$1 content ticks
    trusted_path "$file"
    if [[ ! -f $file || $(stat -c '%a' -- "$file") != 600 ]]; then
        refuse 'dirty-busy record must be root-only regular state'
    fi
    content=$(cat -- "$file")
    ticks=${content##*$'\n'}
    if [[ $content != "$busy_identity"$'\n'"$ticks" || ! $ticks =~ ^[1-9][0-9]{0,3}$ ]]; then
        refuse 'dirty-busy record invalid or identity changed; reconcile'
    fi
    busy_ticks=$ticks
}
write_busy_record() {
    local file=$1 record
    record=$(mktemp "$STATE_DIR/.busy.XXXXXX")
    printf '%s\n%s\n' "$busy_identity" "$busy_ticks" > "$record"
    sync -f "$record"
    mv -T -- "$record" "$file"
    sync -f "$STATE_DIR"
}
if [[ -e $BUSY || -L $BUSY ]]; then check_busy_record "$BUSY"; fi
if [[ -e $STUCK || -L $STUCK ]]; then
    check_busy_record "$STUCK"
    if [[ $mode != --clear-pending && $mode != --reconcile-admission && $mode != --reset-conversions ]]; then
        refuse 'STUCK: dirty/busy limit reached; owner reconciliation required; no automatic retry, reset or runner restart'
    fi
fi
busy_observation() {
    # Observers must not consume the transition that authorizes the one stop.
    if [[ $mode != --live ]]; then return 0; fi
    if [[ $dirty == dirty && $idle == no ]]; then
        # Saturate if a previously configured larger limit has since decreased.
        if (( busy_ticks < DIRTY_BUSY_TICKS )); then busy_ticks=$((busy_ticks + 1)); fi
        write_busy_record "$BUSY"
        log "WARNING: dirty/busy deferral ticks=$busy_ticks limit=$DIRTY_BUSY_TICKS"
        if (( busy_ticks >= DIRTY_BUSY_TICKS )); then
            write_busy_record "$STUCK"
            log 'STUCK: admission already closed; no guest reset or second stop'
            # Closure preceded idle sampling, including forged busy. Preserve
            # the latch; an unmanaged Worker is a cleanup veto, not permission
            # to resubmit the managed service stop.
            refuse 'STUCK: dirty/busy limit reached; owner reconciliation required; no automatic retry, reset or runner restart'
        fi
    elif [[ -e $BUSY ]]; then
        rm -- "$BUSY"
        sync -f "$STATE_DIR"
    fi
}

validate_config() {
    local text=$1 label=$2 line key value
    local -A fields=()
    while IFS= read -r line; do
        [[ -z $line || $line == \#* ]] && continue
        [[ $line =~ ^([a-zA-Z][a-zA-Z0-9_]*):[[:blank:]]*(.*)$ ]] || refuse "$label malformed config line"
        key=${BASH_REMATCH[1]}; value=${BASH_REMATCH[2]}
        [[ ! $key =~ ^mp[0-9]+$ ]] || refuse "$label added mount points forbidden"
        case "$key" in rootfs|unprivileged|hostname|template)
            [[ ! -v fields[$key] ]] || refuse "$label duplicate identity field"
            fields[$key]=$value ;;
        esac
    done <<< "$text"
    [[ -n ${fields[rootfs]:-} ]] || refuse "$label rootfs missing"
    [[ ${fields[unprivileged]:-} == 1 ]] || refuse "$label must be unprivileged"
    [[ ${fields[template]:-0} == 0 ]] || refuse "$label must not be a template"
    [[ ${fields[hostname]:-} == "$EXPECT_HOSTNAME" ]] || refuse "$label hostname mismatch"
    if [[ $label == current ]]; then current_rootfs=${fields[rootfs]}; else snapshot_rootfs=${fields[rootfs]}; fi
}
validate_target() {
    local config snapshot_config
    config=$(timeout 30 pct config "$VMID" 2>/dev/null) || refuse 'not a readable LXC container'
    validate_config "$config" current
    snapshot_config=$(timeout 30 pct config "$VMID" --snapshot "$SNAPSHOT" 2>/dev/null) || refuse 'snapshot does not exist'
    validate_config "$snapshot_config" snapshot
    admission_storage_check
    # Used only by the explicit baseline receipt; retain the complete observed
    # configuration, not just the minimum reset identity fields.
    current_config=$config
    baseline_config=$snapshot_config
}
guest_state() {
    local state
    state=$(timeout 30 pct status "$VMID" 2>/dev/null) || refuse 'container state unknown'
    case "$state" in 'status: running') printf running ;; 'status: stopped') printf stopped ;; *) refuse 'container state unknown' ;; esac
}
# One allowance for the entire invocation, including all idle samples.
worker_reobservations=0
worker_probe() {
    # Result is accepted only with successful transport and the exact protocol.
    worker_reply=$(timeout "$@" pct exec "$VMID" -- /bin/bash -p -c '
set -euo pipefail
PATH=/usr/sbin:/usr/bin:/sbin:/bin
if python3 -I -S /usr/local/lib/homelab-runner/worker_identity.py --probe "$1" "$2"; then
    printf busy
else
    rc=$?
    [[ $rc == 10 ]] || exit 2
    printf absent
fi' _ "$RUNNER_DIR" "$RUNNER_UID" 2>/dev/null)
}
worker_absent() {
    local worker_reply probe_transport=0 attempt result
    # Keep the first observation and every conclusive path unchanged.
    worker_probe 30 || probe_transport=$?
    if (( probe_transport != 0 )); then
        admission_close
        if [[ $probe_transport == 2 && $mode == --live && $admission_stop == CLOSED && $admission_closed_now == yes ]]; then
            # Two read-only re-observations, never another hold/stop submission.
            # --status proves terminal unit, empty job/PIDs and empty cgroup.
            # Each status read is bounded by admission_guest (100.5s); each
            # probe by 5s plus 0.5s supervised cleanup. Added wait <=212.2s.
            for attempt in 1 2; do
                (( worker_reobservations < 2 )) || break
                worker_reobservations=$((worker_reobservations + 1))
                result=$(admission_guest --status) || break
                [[ $result == "held:$admission_session" || $result == "held-unreconciled:$admission_session" ]] || break
                sleep 0.1
                probe_transport=0
                worker_reply=$(admission_guest --worker-probe) || probe_transport=$?
                if (( probe_transport == 0 )); then
                    case "$worker_reply" in
                        busy|absent)
                            # A clean-origin closure consumes this boot too.
                            # Only the ordinary full idle/reset proof can reopen it.
                            dirty=dirty
                            log "Worker probe re-observation conclusive attempt=$attempt result=$worker_reply"
                            break ;;
                    esac
                fi
                [[ $probe_transport == 2 ]] || break
            done
        fi
        if (( probe_transport != 0 )); then
            log "diagnostic read=worker-probe transport=$probe_transport" || true
            refuse 'Worker probe unknown'
        fi
    fi
    case "$worker_reply" in busy) return 1 ;; absent) return 0 ;; *) admission_close; log 'diagnostic read=worker-probe transport=0' || true; refuse 'Worker probe unknown' ;; esac
}
dirty_state() {
    local result
    # Root-only witness interface: no runner paths, logs or credentials are read.
    result=$(timeout 30 pct exec "$VMID" -- /usr/local/lib/homelab-runner/job-witness.sh --read-counter "$SNAPSHOT" 2>/dev/null) || result=unavailable
    case "$result" in
        0) printf clean ;;
        1)
            if admission_authorized; then printf authorized; else printf dirty; fi ;;
        baseline-mismatch) printf mismatch ;;
        observation-gap)
            log 'WARNING: witness unavailable (recorded observation gap); treating guest as DIRTY'
            printf dirty ;;
        *)
            if [[ ! $result =~ ^[1-9][0-9]*$ ]]; then
                log 'WARNING: witness unavailable (inactive/stalled service, missing marker, counter, generation, permissions or baseline); treating guest as DIRTY'
            fi
            printf dirty ;;
    esac
}
stop_runner() {
    local service_state
    # One bounded submission. Timeout/lost reply remains UNKNOWN, even if the
    # guest later finishes stopping; do not force-kill or retry it here.
    admission_hold
    service_state=$(timeout 30 pct exec "$VMID" -- systemctl show -p ActiveState --value -- "$GUEST_SERVICE" 2>/dev/null) || refuse 'service state unknown'
    [[ $service_state == inactive || $service_state == failed ]] || refuse 'runner did not become inactive'
}

if [[ $mode == --reconcile-admission ]]; then
    admission_reconcile
    exit 0
fi

if [[ $mode == --reset-conversions ]]; then
    # Owner-confirmed, host-local only: no PVE call. Pending was refused above.
    if [[ -e $CONVERSIONS || -L $CONVERSIONS ]]; then trusted_path "$CONVERSIONS"; fi
    log 'operator confirmed reconciliation; clean-tick conversion count set to 0; STUCK, if present, is cleared separately'
    conversion_save 0 -
    exit 0
fi

if [[ $mode == --clear-pending ]]; then
    [[ -f $PENDING && ! -L $PENDING ]] || refuse 'no regular pending record to clear'
    trusted_path "$PENDING"
    expected=$(printf 'vmid=%s\nsnapshot=%s\nhostname=%s' "$VMID" "$SNAPSHOT" "$EXPECT_HOSTNAME")
    [[ $(head -n 3 -- "$PENDING") == "$expected" ]] || refuse 'pending identity does not match config'
    validate_target
    state=$(guest_state)
    log "operator confirmed reconciliation; clearing latch only; guest=$state"
    rm -- "$PENDING"
    sync -f "$STATE_DIR"
    exit 0
fi

if [[ $mode == --record-baseline || $mode == --bootstrap-release ]]; then
    admission_bootstrap
    exit 0
fi

validate_target
[[ $(guest_state) == running ]] || refuse 'container must already be running'
dirty=$(dirty_state)
# A proven unused revocation consumes this boot even when the counter is zero.
# Historical CLOSED records have no unused binding and keep their old behavior.
if [[ $dirty == clean && -n $admission_unused ]]; then
    if [[ $mode == --live ]]; then admission_confirm; fi
    admission_convert 'unused release revoked; guest held'
fi
# A job admitted under a bound host release is positive evidence.
if [[ $dirty == authorized ]]; then conversion_job; fi
# A clean counter with a closed, held or stopped guest is not availability.
# Read back admission (read-only); conclusive "not released" takes the full
# reset below, inconclusive refuses with an ALERT on every tick.
if [[ $dirty == clean ]]; then admission_clean_check; fi
if [[ $dirty != clean && $dirty != authorized ]]; then admission_close; fi
[[ $dirty != mismatch ]] || refuse 'witness baseline mismatch: prepare the configured snapshot with --set-clean-baseline'
idle=yes
for ((sample=0; sample<=IDLE_SECONDS; sample++)); do
    if ! worker_absent; then
        # A fresh released zero may race the first witness scan. The matching
        # host receipt permits that first job, too; monitor counts it shortly.
        if [[ $dirty == clean || $dirty == authorized ]] && admission_authorized; then
            log 'authorized job in flight; waiting for Worker exit before reset'
            exit 0
        fi
        idle=no; admission_close; break
    fi
    if [[ $dirty == authorized ]]; then
        dirty=dirty
        admission_close
    fi
    (( sample == IDLE_SECONDS )) || sleep 1
done
log "mode=$mode dirty=$dirty idle=$idle interval=$IDLE_SECONDS"
busy_observation
[[ $dirty == dirty && $idle == yes ]] || exit 0
[[ $mode == --live ]] || { log 'would stop runner, recheck Worker, shutdown, rollback, start, verify'; exit 0; }

# Revalidate before guest shutdown, while still holding the host lock.
validate_target
worker_absent || refuse 'Worker appeared after stopping runner; operator must reconcile'
intent shutdown
timeout 75 pct shutdown "$VMID" --timeout 60 --forceStop 0 >/dev/null 2>&1 || refuse 'shutdown failed or outcome unknown; pending shutdown retained; inspect the PVE task log, never retry automatically'
[[ $(guest_state) == stopped ]] || refuse 'shutdown returned success but guest is not stopped; pending shutdown retained'
intent rollback
timeout 180 pct rollback "$VMID" "$SNAPSHOT" >/dev/null 2>&1 || refuse 'rollback outcome unknown'
[[ $(guest_state) == stopped ]] || refuse 'post-rollback state unexpected'
intent start
timeout 90 pct start "$VMID" >/dev/null 2>&1 || refuse 'start outcome unknown'
[[ $(guest_state) == running ]] || refuse 'start not confirmed'
ready=no
for ((attempt=0; attempt<60; attempt++)); do
    if timeout 10 pct exec "$VMID" -- systemctl is-active --quiet homelab-runner-witness.service >/dev/null 2>&1; then ready=yes; break; fi
    sleep 2
done
[[ $ready == yes ]] || refuse 'witness service not active after start'
[[ $(dirty_state) == clean ]] || refuse 'restored witness is not zero/available: baseline mismatch or early job; reconcile before clearing pending'
admission_finish
