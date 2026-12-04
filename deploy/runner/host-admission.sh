#!/bin/bash -p
# Sourced only by runner-reset.sh AFTER protected config and exclusive host lock.
# No notification endpoint: the host polls fixed guest-root commands only.
ADMISSION=$STATE_DIR/admission-veto
admission_identity=$(printf 'vmid=%s\nsnapshot=%s\nhostname=%s\nservice=%s\nrunner_dir=%s\nrunner_uid=%s' "$VMID" "$SNAPSHOT" "$EXPECT_HOSTNAME" "$GUEST_SERVICE" "$RUNNER_DIR" "$RUNNER_UID")
admission_session=''
admission_stop=''
admission_unused=''
admission_generation=''
admission_closed_now=''
validated_rootfs=''
# Consecutive clean-tick conversions (held-and-clean guest -> full reset).
# Third consecutive conversion latches STUCK instead of a third rollback.
CONVERSIONS=$STATE_DIR/clean-conversions
CONVERSION_LIMIT=3
conversion_count=''
conversion_seen=''

admission_record() {
    local file=$1 value=$2 temporary
    temporary=$(mktemp "$STATE_DIR/.admission.XXXXXX") || exit 1
    printf '%s\n' "$value" > "$temporary" || exit 1
    sync -f "$temporary" || exit 1
    mv -T -- "$temporary" "$file" || exit 1
    sync -f "$file" || exit 1
    sync -f "$STATE_DIR" || exit 1
}
admission_load() {
    local content suffix
    [[ -e $ADMISSION || -L $ADMISSION ]] || return 0
    trusted_path "$ADMISSION"
    [[ -f $ADMISSION && $(stat -c '%a' -- "$ADMISSION") == 600 ]] || refuse 'admission record must be root-only regular state'
    content=$(cat -- "$ADMISSION")
    suffix=${content#"$admission_identity"$'\n'}
    [[ $content != "$suffix" && $suffix =~ ^session=([0-9a-f]{64})$'\n'stop=(UNKNOWN|CLOSED)($'\n'unused=([0-9a-f]{64})$'\n'generation=([1-9][0-9]{0,19}))?$ ]] || refuse 'admission identity or record changed; reconcile'
    admission_session=${BASH_REMATCH[1]}
    admission_stop=${BASH_REMATCH[2]}
    admission_unused=${BASH_REMATCH[4]}
    admission_generation=${BASH_REMATCH[5]}
    [[ -z $admission_unused || $admission_stop == CLOSED ]] || refuse 'unused release requires settled veto'
}
admission_save() {
    local value="$admission_identity"$'\n'"session=$admission_session"$'\n'"stop=$admission_stop"
    if [[ -n $admission_unused ]]; then
        value+=$'\n'"unused=$admission_unused"$'\n'"generation=$admission_generation"
    fi
    admission_record "$ADMISSION" "$value"
}
admission_guest() {
    case "${1:-}" in
        --status|--session|--bootstrap-status|--release-status|--worker-probe) ;;
        *)
            # Mutations, including hold's durable revocation request, remain
            # single submissions even if the transport returns exit 75.
            timeout 100 pct exec "$VMID" -- /usr/bin/python3 -I -S /usr/local/lib/homelab-runner/admission.py "$@" 2>/dev/null
            return $? ;;
    esac
    local budget_us=100000000
    if [[ $1 == --worker-probe ]]; then
        [[ $# == 1 ]] || return 2
        budget_us=5000000
    fi
    local start start_us deadline_us reply status=0
    # Sample the same uptime source the supervisor and watchdog will read.
    IFS=' ' read -r start _ </proc/uptime || return 1
    [[ $start =~ ^[0-9]{1,12}\.[0-9]{2}$ ]] || return 1
    # The supervisor enforces the reply deadline. Allow 500 ms for teardown.
    start_us=$((10#${start%.*} * 1000000 + 10#${start#*.} * 10000))
    deadline_us=$((start_us + budget_us + 500000))
    reply=$(admission_observe "$@") || status=$?
    # The status suffix preserves trailing newlines in the captured reply.
    # Match it against the exit status before forwarding any bytes.
    case "$status:$reply" in
        0:*S) printf '%s' "${reply%S}" || status=1 ;;
        75:*B) printf '%s' "${reply%B}" || status=1 ;;
        0:*) status=1 ;;
    esac
    return "$status"
}
admission_observe() {
    local reply_fd observation_pid
    local -a observation_command=(/usr/bin/python3 -I -S /usr/local/lib/homelab-runner/admission.py "$@")
    if [[ ${1:-} == --worker-probe ]]; then
        # Internal fixed read-only protocol; never forward this to admission.py.
        observation_command=(/bin/bash -p -c '
set -euo pipefail
PATH=/usr/sbin:/usr/bin:/sbin:/bin
if python3 -I -S /usr/local/lib/homelab-runner/worker_identity.py --probe "$1" "$2"; then
    printf busy
else
    rc=$?
    [[ $rc == 10 ]] || exit 2
    printf absent
fi' _ "$RUNNER_DIR" "$RUNNER_UID")
    fi
    exec 9>&-
    # Keep the reply capture separate from the coprocess completion pipe.
    exec {reply_fd}>&1 || return 1
    coproc {
        # Give the two pipeline stages a private process group and reap both
        # from outside that group. Use the last stage for the result so a
        # watchdog signal cannot overwrite the supervisor's exit status.
        set -m || exit 1
        set +o pipefail
        IFS= read -r coordinator_stat </proc/self/stat || exit 1
        IFS=' ' read -r _ _ coordinator_group _ <<< "${coordinator_stat##*) }"
        # Reopen the coprocess stdout pipe for reading in the watchdog.
        exec {completion_fd}</proc/self/fd/1 || exit 1
        observation_watchdog() {
            exec {reply_fd}>&-
            # EOF on the completion pipe ends the watchdog. A zero-time
            # read reports readiness including EOF. No stage writes data.
            while :; do
                read -r -t 0 -u "$completion_fd" _ && exit 0
                IFS=' ' read -r now _ </proc/uptime && [[ $now =~ ^[0-9]{1,12}\.[0-9]{2}$ ]] || break
                now_us=$((10#${now%.*} * 1000000 + 10#${now#*.} * 10000))
                remaining=$((deadline_us - now_us))
                (( remaining > 0 && now_us >= start_us - 20000 )) || break
                # Recheck uptime between waits: read -t counts awake time.
                (( remaining <= 100000 )) || remaining=100000
                printf -v delay '0.%06d' "$remaining"
                read -r -t "$delay" -u "$completion_fd" _ || (( $? > 128 )) || exit 0
            done
            # Signal our own group, whose identity stays live through delivery.
            IFS= read -r watchdog_stat </proc/self/stat || exit 1
            IFS=' ' read -r _ _ watchdog_group _ <<< "${watchdog_stat##*) }"
            [[ $watchdog_group =~ ^[1-9][0-9]*$ && $watchdog_group != "$coordinator_group" ]] || exit 1
            read -r -t 0 -u "$completion_fd" _ && exit 0
            kill -KILL 0
        }
        observation_watchdog | {
            # Hold the watchdog pipe open until supervisor exit, including
            # during exec. Keep the observation reply off the completion pipe.
            exec python3 -I -S -c '
import ctypes
import os
import select
import signal
import sys
import time

# Admission replies (including bound revocation proofs) fit within 256 bytes.
# Keep the existing 4096-byte defensive transport cap.
validator = """
import os
import sys

reply = bytearray()
while len(reply) < 4097:
    chunk = os.read(0, 4097 - len(reply))
    if not chunk:
        break
    reply.extend(chunk)
if len(reply) > 4096 or b"\\x00" in reply:
    sys.exit(1)
sys.stdout.buffer.write(reply)
"""
busy = b"lock-busy:no-submission"
UPTIME_RESOLUTION = 0.01
budget = int(sys.argv[2]) / 1_000_000
libc = ctypes.CDLL(None)
supervisor_pid = os.getpid()
interrupted = 0


def interrupt(signum, _frame):
    global interrupted
    interrupted = interrupted or signum


def child_changed(_signum, _frame):
    # The wakeup fd notifies the poller. waitid reads the actual status.
    pass


def child_setup(group):
    PR_SET_PDEATHSIG = 1
    if libc.prctl(PR_SET_PDEATHSIG, signal.SIGKILL, 0, 0, 0) != 0:
        raise OSError("parent-death signal setup failed")
    # The supervisor may have died between fork and prctl.
    if os.getppid() != supervisor_pid:
        os._exit(1)
    os.setpgid(0, group)


def pipe(flags=0):
    read_fd, write_fd = os.pipe2(os.O_CLOEXEC | flags)
    return os.fdopen(read_fd, "rb"), os.fdopen(write_fd, "wb")


def boottime():
    return time.clock_gettime(time.CLOCK_BOOTTIME)


def time_left(deadline):
    if interrupted:
        raise InterruptedError
    remaining = deadline - boottime()
    if remaining <= 0:
        raise TimeoutError
    return remaining


def read_pipe(fd, count, deadline, wake_fd):
    poller = select.poll()
    poller.register(fd, select.POLLIN)
    poller.register(wake_fd, select.POLLIN)
    while True:
        events = dict(poller.poll(time_left(deadline) * 1000))
        time_left(deadline)
        if fd in events:
            return os.read(fd, count)
        if wake_fd in events:
            # Drain notifications, including any written by a just-forked
            # child before it disabled the inherited wakeup fd.
            os.read(wake_fd, 4096)


def launch(args, children, stdin, stdout, deadline, wake_fd):
    group = children[0] if children else 0
    exec_result, exec_error = pipe()
    with exec_result, exec_error:
        time_left(deadline)
        pid = os.fork()
        if pid == 0:
            try:
                signal.set_wakeup_fd(-1)
                child_setup(group)
                signal.signal(signal.SIGPIPE, signal.SIG_DFL)
                signal.signal(signal.SIGXFSZ, signal.SIG_DFL)
                if stdin is None:
                    with open(os.devnull, "wb") as sink:
                        os.dup2(sink.fileno(), 2)
                else:
                    os.dup2(stdin, 0)
                os.dup2(stdout, 1)
                error_fd = exec_error.fileno()
                # As with close_fds, pass only stdio through exec. The
                # directory fd from listdir is already closed.
                for entry in os.listdir("/proc/self/fd"):
                    fd = int(entry)
                    if fd > 2 and fd != error_fd:
                        try:
                            os.close(fd)
                        except OSError:
                            pass
                os.execvp(args[0], args)
            except BaseException:
                try:
                    os.write(exec_error.fileno(), b"1")
                finally:
                    os._exit(1)
        # Track the PID before waiting for CLOEXEC (or an error byte).
        children.append(pid)
        exec_error.close()
        if read_pipe(exec_result.fileno(), 1, deadline, wake_fd):
            raise OSError("observation child launch failed")


def child_status(pid, deadline, wake_fd):
    # Reserve the PID until teardown, including the transport group leader.
    poller = select.poll()
    poller.register(wake_fd, select.POLLIN)
    while True:
        time_left(deadline)
        exited = os.waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT)
        if exited is not None:
            return exited.si_status if exited.si_code == os.CLD_EXITED else -exited.si_status
        if poller.poll(time_left(deadline) * 1000):
            os.read(wake_fd, 4096)


def reap_children(wake_fd):
    poller = select.poll()
    poller.register(wake_fd, select.POLLIN)
    cleanup_failed = False
    # The existing watchdog bounds teardown even if a child cannot exit.
    while True:
        try:
            for tid in os.listdir("/proc/self/task"):
                with open(f"/proc/self/task/{tid}/children", "rb") as entries:
                    pids = entries.read().split()
                for pid in pids:
                    # Nobody else waits in this supervisor. The child PID stays
                    # reserved through SIGKILL even if it exits after the scan.
                    try:
                        os.kill(int(pid), signal.SIGKILL)
                    except ProcessLookupError:
                        pass
        except OSError:
            cleanup_failed = True
        try:
            while os.waitpid(-1, os.WNOHANG)[0]:
                pass
        except ChildProcessError:
            if cleanup_failed:
                raise OSError("observation child cleanup failed")
            return
        # Rescan for children adopted while the previous set was exiting.
        if poller.poll(10):
            os.read(wake_fd, 4096)


def observe_attempt(deadline, wake_fd):
    children = []
    try:
        verdict, to_supervisor = pipe()
        with verdict, to_supervisor:
            from_transport, to_validator = pipe()
            with from_transport, to_validator:
                # The transport inherits the supervisor stdin (/dev/null).
                launch(["pct", "exec", *sys.argv[3:]], children, None,
                       to_validator.fileno(), deadline, wake_fd)
                to_validator.close()
                launch(["python3", "-I", "-S", "-c", validator], children,
                       from_transport.fileno(), to_supervisor.fileno(), deadline, wake_fd)
            to_supervisor.close()
            reply = bytearray()
            while True:
                chunk = read_pipe(verdict.fileno(), 4096, deadline, wake_fd)
                if not chunk:
                    break
                reply.extend(chunk)
        validation_status = child_status(children[1], deadline, wake_fd)
        transport_status = child_status(children[0], deadline, wake_fd)
        # Match pipefail: the rightmost failing command supplies the status.
        return validation_status or transport_status, reply
    finally:
        if children:
            # Read-only queries need no TERM grace.
            for pid in children:
                # A launch interrupted before setpgid needs a direct kill.
                try:
                    os.kill(pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
            try:
                os.killpg(children[0], signal.SIGKILL)
            except ProcessLookupError:
                pass
            for pid in children:
                os.waitpid(pid, 0)
            reap_children(wake_fd)


def uptime_ticks(sample):
    seconds, _, ticks = sample.partition(b".")
    if not (1 <= len(seconds) <= 12 and seconds.isdigit() and len(ticks) == 2 and ticks.isdigit()):
        raise ValueError("invalid uptime sample")
    return int(seconds) * 100 + int(ticks)


def observe():
    try:
        # Charge any interval between the samples to the observation budget.
        boot_before = boottime()
        with open("/proc/uptime", "rb") as uptime:
            line = uptime.readline()
        if not line.endswith(b"\n"):
            return 1, b""
        uptime_now = uptime_ticks(line[:-1].lstrip(b" ").split(b" ", 1)[0])
        start = uptime_ticks(sys.argv[1].encode("ascii"))
    except (OSError, ValueError):
        return 1, b""
    # lxcfs uptime can have a different origin from CLOCK_BOOTTIME.
    # Compare the uptime samples in centiseconds and allow two ticks.
    elapsed_ticks = uptime_now - start
    if elapsed_ticks < -2:
        return 1, b""
    # Truncation in /proc/uptime can undercount elapsed time by almost one tick.
    remaining = budget - elapsed_ticks / 100 - UPTIME_RESOLUTION
    if remaining <= 0:
        return 124, b""
    deadline = boot_before + remaining

    # Linux reparents orphaned descendants to this supervisor for reaping.
    PR_SET_CHILD_SUBREAPER = 36
    if libc.prctl(PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) != 0:
        return 1, b""

    for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(signum, interrupt)
    signal.signal(signal.SIGCHLD, child_changed)
    wake, notify = pipe(os.O_NONBLOCK)
    with wake, notify:
        signal.set_wakeup_fd(notify.fileno())
        try:
            return observe_until(deadline, wake.fileno())
        finally:
            signal.set_wakeup_fd(-1)


def observe_until(deadline, wake_fd):
    last = (124, b"")
    for attempt in range(4):
        if boottime() >= deadline:
            # A busy receipt accepted before backoff remains proof of
            # non-submission if the budget expires before the next attempt.
            return last
        try:
            status, reply = observe_attempt(deadline, wake_fd)
        except TimeoutError:
            return 124, b""
        except OSError:
            return 1, b""
        remaining = deadline - boottime()
        if remaining <= 0:
            return 124, b""
        if status == 0:
            return 0, reply
        if status != 75 or reply not in (busy, busy + b"\n"):
            return (128 - status if status < 0 else status), b""
        last = (75, reply)
        if attempt < 3:
            time.sleep(min(0.1, remaining))
    return last


status, reply = observe()
if interrupted:
    sys.exit(128 + interrupted)
if status == 0 or (status == 75 and reply):
    frame = reply + (b"S" if status == 0 else b"B")
    if os.write(1, frame) != len(frame):
        sys.exit(1)
sys.exit(status)
'               "$start" "$budget_us" "$VMID" -- "${observation_command[@]}" \
                3>&1 >&"$reply_fd" {reply_fd}>&- {completion_fd}<&- </dev/null
        } &
        exec >&- {completion_fd}<&-
        # Job control has placed the stages in their group. Disable it for
        # the wait so Bash waits for exit instead of tracking job stops.
        set +m
        wait "$!" 2>/dev/null
    }
    observation_pid=$!
    exec {reply_fd}>&-

    # Suppress Bash's job diagnostic, which would echo the entire inline program.
    wait "$observation_pid" 2>/dev/null
}
admission_read_session() {
    local session
    session=$(admission_guest --session "$GUEST_SERVICE" "$SNAPSHOT") || refuse 'admission session unavailable'
    [[ $session =~ ^[0-9a-f]{64}$ ]] || refuse 'admission session malformed'
    printf '%s' "$session"
}
admission_authorized() {
    # Read-only exception for a single released job, bound to BOTH host
    # receipts. A guest claim alone cannot defer closure. Uncertainty fails
    # this predicate and follows the ordinary close-before-idle path.
    local result session token generation receipt file status
    [[ -z $admission_stop ]] || return 1
    if result=$(admission_guest --status); then
        :
    else
        status=$?
        if [[ $status == 75 && $result == lock-busy:no-submission ]]; then
            log 'admission lock busy; no operation submitted; observation deferred'
            exit 75
        fi
        return 1
    fi
    admission_release_bound "$result"
}
admission_release_bound() {
    # A guest claim is accepted only when bound to BOTH host receipts.
    local result=$1 session token generation receipt file
    [[ $result =~ ^(released|running):([0-9a-f]{64}):([0-9a-f]{64}):([1-9][0-9]{0,19})$ ]] || return 1
    session=${BASH_REMATCH[2]} token=${BASH_REMATCH[3]} generation=${BASH_REMATCH[4]}
    receipt="$admission_identity"$'\n'"session=$session"$'\n'"generation=$generation"$'\n'"release=$token"
    for file in "$STATE_DIR/release-$token" "$STATE_DIR/completed-$token"; do
        [[ -f $file && ! -L $file ]] || return 1
        trusted_path "$file"
        [[ $(stat -c '%a' -- "$file") == 600 && $(cat -- "$file") == "$receipt" ]] || return 1
    done
}
admission_clean_check() {
    # A clean counter alone never proves the runner is available. Once this
    # host has closed or released the guest, a clean tick must read back a
    # bound released/running guest with an active runner, or take the full
    # reset (a fresh rollback replays nothing) under the bounded conversion
    # counter, or refuse loudly every tick. No hold, stop, release or start is
    # submitted here; only the host-local conversion record is written.
    local result status=0 receipts state
    receipts=("$STATE_DIR"/completed-*)
    if [[ -z $admission_stop && ! -e ${receipts[0]} && ! -L ${receipts[0]} ]]; then
        # Never released by this host: installation bootstrap stays an
        # explicit operator transition, so no automatic reset or release.
        return 0
    fi
    [[ $admission_stop != UNKNOWN ]] || {
        log 'ALERT: clean witness but host admission stop UNKNOWN; runner not available; reset refused'
        refuse 'admission stop UNKNOWN; reconcile original action without resubmission'
    }
    result=$(admission_guest --status) || status=$?
    if (( status == 0 )); then
        if [[ -z $admission_stop ]] && admission_release_bound "$result"; then
            # Released for this host's receipts. The Listener must still run.
            # systemctl is-active: exit 0 only for active, 3 for inactive/failed.
            state=$(timeout 30 pct exec "$VMID" -- systemctl is-active -- "$GUEST_SERVICE" 2>/dev/null) || status=$?
            case "$status:$state" in
                0:active)
                    conversion_released "$result"
                    return 0 ;;
                3:inactive|3:failed)
                    # Baseline 17 guest: only an inactive unit with Result
                    # success reads released; a failed one fails --status.
                    admission_convert "admission released but runner $state"
                    return 0 ;;
            esac
            log "ALERT: clean witness, admission released but runner state inconclusive (read status=$status); reset refused"
            refuse 'released runner state unknown on clean witness'
        fi
        if [[ -z $admission_stop && $result == stopped:* ]] && admission_release_bound "released:${result#stopped:}"; then
            # Baseline 18 guest proof: the Listener started under this release
            # and stopped (inactive or failed) with no job and no unit process.
            admission_convert 'admission released but runner stopped without a job'
            return 0
        fi
        if [[ $result =~ ^(held|held-unreconciled):([0-9a-f]{64})$ ]]; then
            state=${BASH_REMATCH[1]}
            if [[ -n $admission_stop && ${BASH_REMATCH[2]} != "$admission_session" ]]; then
                log 'ALERT: clean witness but guest held in a session other than the host-closed one; reset refused'
                refuse 'admission is not held for the stopped generation'
            fi
            # Conclusively not released and the runner unit is stopped.
            admission_convert "admission $state; runner not released"
            return 0
        fi
    fi
    log "ALERT: clean witness but admission state inconclusive (read status=$status); runner availability unproven; reset refused"
    refuse 'admission state unknown on clean witness'
}
conversion_invalid() {
    log 'ALERT: clean-tick conversion record missing or invalid; no conversion or reset; owner reconciliation required (runner-reset.sh --reset-conversions --confirm-reconciled)'
    refuse 'clean-tick conversion record missing or invalid'
}
conversion_load() {
    # Returns 1 only when the record is absent; anything else invalid refuses.
    local content rest
    [[ -e $CONVERSIONS || -L $CONVERSIONS ]] || return 1
    trusted_path "$CONVERSIONS"
    [[ -f $CONVERSIONS && ! -L $CONVERSIONS && $(stat -c '%a' -- "$CONVERSIONS") == 600 ]] || conversion_invalid
    content=$(cat -- "$CONVERSIONS")
    rest=${content#"$busy_identity"$'\n'}
    [[ $content != "$rest" && $rest =~ ^conversions=([0-9])$'\n'released=(-|[0-9a-f]{64})$ ]] || conversion_invalid
    conversion_count=${BASH_REMATCH[1]} conversion_seen=${BASH_REMATCH[2]}
    (( conversion_count < CONVERSION_LIMIT )) || conversion_invalid
}
conversion_save() {
    # Atomic, file- and directory-synced, survives host reboot.
    conversion_count=$1 conversion_seen=$2
    admission_record "$CONVERSIONS" "$busy_identity"$'\n'"conversions=$conversion_count"$'\n'"released=$conversion_seen"
}
conversion_init() {
    # Create a zero record only for a host with no release history (its first
    # closure or first release). Never recreate a deleted record otherwise.
    local receipts
    [[ $mode == --live || $mode == --bootstrap-release ]] || return 0
    [[ ! -e $CONVERSIONS && ! -L $CONVERSIONS ]] || return 0
    receipts=("$STATE_DIR"/completed-*)
    if (( $# == 1 )); then
        [[ ${#receipts[@]} == 1 && ${receipts[0]} == "$STATE_DIR/completed-$1" ]] || return 0
    else
        [[ ! -e ${receipts[0]} && ! -L ${receipts[0]} ]] || return 0
    fi
    conversion_save 0 -
}
conversion_released() {
    # Positive evidence: the same bound release read back released/running with
    # an active runner on two consecutive clean ticks (it stayed released
    # across a full tick interval). The first sighting only records the token.
    local token=${1#*:}
    token=${token#*:}
    token=${token%%:*}
    if [[ $mode != --live ]]; then return 0; fi  # Observers never write.
    if ! conversion_load; then
        conversion_save 0 -
        return 0
    fi
    if [[ $conversion_seen == "$token" ]]; then
        if [[ $conversion_count != 0 ]]; then
            log "admission stayed released across a tick; clean-tick conversion count cleared (was $conversion_count)"
            conversion_save 0 -
        fi
    elif [[ $conversion_count != 0 ]]; then
        conversion_save "$conversion_count" "$token"
    fi
}
conversion_job() {
    # Positive evidence: a job was admitted under a bound host release.
    if [[ $mode != --live ]]; then return 0; fi  # Observers never write.
    if ! conversion_load || [[ $conversion_count != 0 || $conversion_seen != - ]]; then
        log 'job admitted under a bound release; clean-tick conversion count cleared'
        conversion_save 0 -
    fi
}
admission_convert() {
    # One clean-tick conversion. The incremented count is durable BEFORE any
    # hold, shutdown or rollback it authorizes; observers never write it.
    local reason=$1 next
    conversion_load || conversion_invalid
    next=$((conversion_count + 1))
    if (( next >= CONVERSION_LIMIT )); then
        log "ALERT: clean-tick conversion $next reaches limit $CONVERSION_LIMIT (clean witness but $reason); no further rollback"
        if [[ $mode == --live ]]; then
            busy_ticks=$next
            write_busy_record "$STUCK"
        fi
        refuse 'STUCK: repeated held-and-clean guest after full resets; owner reconciliation required; no automatic retry, reset or runner restart'
    fi
    if [[ $mode == --live ]]; then conversion_save "$next" -; fi
    if (( next >= 2 )); then
        log "ALERT: consecutive clean-tick conversion $next of limit $CONVERSION_LIMIT: clean witness but $reason; treating guest as DIRTY"
    else
        log "WARNING: clean witness but $reason; treating guest as DIRTY"
    fi
    dirty=dirty
}
admission_hold() {
    local result
    result=$(admission_guest --hold) || refuse 'runner stop outcome unknown'
    [[ $result == closed ]] || refuse 'runner stop outcome unknown'
}
admission_confirm() {
    local result
    result=$(admission_guest --status) || refuse 'admission read-back unknown'
    [[ $result == "held:$admission_session" || $result == "held-unreconciled:$admission_session" ]] || refuse 'admission is not held for the stopped generation'
    admission_stop=CLOSED
    admission_save
}
admission_close() {
    [[ $mode == --live ]] || return 0
    if [[ $admission_stop == UNKNOWN ]]; then
        refuse 'admission stop UNKNOWN; reconcile original action without resubmission'
    fi
    if [[ $admission_stop == CLOSED ]]; then
        admission_confirm
        return
    fi
    # Revalidate target before even requesting a guest hold. Retain a durable
    # veto/UNKNOWN before submission; a crash here never authorizes another try.
    validate_target
    admission_session=$(admission_read_session) || exit 1
    conversion_init
    admission_stop=UNKNOWN
    admission_save
    intent stop-runner
    stop_runner
    admission_confirm
    admission_closed_now=yes
    log 'admission CLOSED: managed runner inactive; Worker absence not yet established'
    rm -- "$PENDING" || exit 1
    sync -f "$STATE_DIR" || exit 1
}
admission_storage_check() {
    # Refuse observed drift, without claiming authenticity of the configured
    # storage volume. The owner's storage-boundary disposition is still needed.
    [[ $current_rootfs == "$snapshot_rootfs" ]] || refuse 'current/snapshot storage drift'
    [[ -z $validated_rootfs || $validated_rootfs == "$current_rootfs" ]] || refuse 'storage changed during observation'
    validated_rootfs=$current_rootfs
}

admission_bootstrap_fence() {
    [[ $mode == --record-baseline || $mode == --bootstrap-release ]] || return 0
    [[ $1 == "$SNAPSHOT" ]] || refuse 'baseline confirmation does not match configured snapshot'
    local file
    # A bootstrap is an installation transition, never recovery from a reset,
    # veto, busy interval or previously attempted bootstrap. Refuse before PVE.
    for file in "$STATE_DIR/pending" "$STATE_DIR/stuck" "$STATE_DIR/dirty-busy" \
                "$ADMISSION" "$STATE_DIR/bootstrap-used" "$STATE_DIR"/completed-* "$STATE_DIR"/release-*; do
        [[ ! -e $file && ! -L $file ]] || refuse 'bootstrap blocked by retained host evidence'
    done
}

admission_immutable_record() {
    local file=$1 value=$2 temporary
    temporary=$(mktemp "$STATE_DIR/.baseline.XXXXXX") || exit 1
    printf '%s\n' "$value" > "$temporary" || exit 1
    sync -f "$temporary" || exit 1
    # Hard-link publication is atomic and cannot replace an existing receipt,
    # including a dangling symlink. A failed sync leaves evidence, not a retry.
    ln -T -- "$temporary" "$file" || refuse 'immutable host receipt already exists or cannot be published'
    sync -f "$STATE_DIR" || exit 1
    rm -- "$temporary" || exit 1
    sync -f "$STATE_DIR" || exit 1
}

admission_baseline_identity() {
    local config_hash current_hash snapshot_hash
    trusted_path "$CONFIG"
    config_hash=$(sha256sum < "$CONFIG") || exit 1
    current_hash=$(printf '%s\n' "$current_config" | sha256sum) || exit 1
    snapshot_hash=$(printf '%s\n' "$baseline_config" | sha256sum) || exit 1
    printf '%s\n' 'version=1' "$admission_identity" \
        "config=${config_hash%% *}" "current=${current_hash%% *}" "snapshot_config=${snapshot_hash%% *}"
}

admission_bootstrap() {
    local result session generation identity receipt checked
    validate_target
    [[ $(guest_state) == running ]] || refuse 'bootstrap guest must be running'
    identity=$(admission_baseline_identity) || exit 1
    result=$(admission_guest --bootstrap-status "$GUEST_SERVICE" "$SNAPSHOT") || refuse 'bootstrap guest proof unavailable'
    [[ $result =~ ^held:([0-9a-f]{64}):([1-9][0-9]{0,19})$ ]] || refuse 'bootstrap guest proof malformed'
    session=${BASH_REMATCH[1]} generation=${BASH_REMATCH[2]}
    worker_absent || refuse 'bootstrap Worker present'
    receipt="$identity"$'\n'"session=$session"$'\n'"generation=$generation"
    if [[ $mode == --record-baseline ]]; then
        admission_immutable_record "$STATE_DIR/baseline" "$receipt"
        log 'baseline receipt recorded; admission remains HELD; no release or start'
        return
    fi
    trusted_path "$STATE_DIR/baseline"
    [[ -f $STATE_DIR/baseline && $(stat -c '%a' -- "$STATE_DIR/baseline") == 600 ]] || refuse 'baseline receipt must be root-only regular state'
    [[ $(cat -- "$STATE_DIR/baseline") == "$receipt" ]] || refuse 'baseline receipt identity or held generation mismatch'
    # Revalidate at the transition boundary under the same host lock. Guest
    # release/check also revalidate, so late revocation never starts a runner.
    validate_target
    checked=$(admission_baseline_identity) || exit 1
    [[ $checked == "$identity" ]] || refuse 'bootstrap configuration changed'
    checked=$(admission_guest --bootstrap-status "$GUEST_SERVICE" "$SNAPSHOT") || refuse 'bootstrap guest revalidation unavailable'
    [[ $checked == "$result" ]] || refuse 'bootstrap generation changed'
    worker_absent || refuse 'bootstrap Worker appeared'
    # Consume before intent/submission. Even manual pending-clear or guest boot
    # cannot renew this installation authority; UNKNOWN is read-back-only.
    admission_immutable_record "$STATE_DIR/bootstrap-used" "$receipt"
    intent bootstrap-release
    admission_session=$session
    admission_stop=CLOSED
    admission_save
    admission_deliver "$session" "$generation"
}

admission_finish() {
    local session generation token result release_identity
    validate_target
    session=$(admission_read_session)
    [[ $session != "$admission_session" ]] || refuse 'restored guest did not establish a fresh held session'
    result=$(admission_guest --status) || refuse 'restored admission state unknown'
    [[ $result == "held:$session" ]] || refuse 'restored runner is not held'
    generation=$(timeout 30 pct exec "$VMID" -- /usr/local/lib/homelab-runner/job-witness.sh --read-admission "$SNAPSHOT" 2>/dev/null) || refuse 'restored admission witness unavailable'
    [[ $generation =~ ^[1-9][0-9]{0,19}$ ]] || refuse 'restored witness generation invalid'
    admission_deliver "$session" "$generation"
}

admission_deliver() {
    local session=$1 generation=$2 token result release_identity
    token=$(python3 -I -S -c 'import secrets; print(secrets.token_hex(32))')
    [[ $token =~ ^[0-9a-f]{64}$ ]] || refuse 'release generation unavailable'
    release_identity="$admission_identity"$'\n'"session=$session"$'\n'"generation=$generation"$'\n'"release=$token"
    # Completion, pending settlement, then authorization. Crashes at any earlier
    # boundary leave the guest held; neither timer nor witness manufactures a
    # replacement release. Immutable per-release receipts stay on the host.
    admission_record "$STATE_DIR/completed-$token" "$release_identity"
    conversion_init "$token"
    rm -- "$PENDING" || exit 1
    sync -f "$STATE_DIR" || exit 1
    admission_record "$STATE_DIR/release-$token" "$release_identity"
    intent release
    local delivery status
    # Keep the exact reply bytes (including trailing newlines) and the status.
    delivery=$(admission_guest --release "$session" "$token" "$generation" && printf '/0' || printf '/%s' "$?")
    status=${delivery##*/} delivery=${delivery%/*}
    if [[ $status == 75 && ( $delivery == lock-busy:no-submission || $delivery == lock-busy:no-submission$'\n' ) ]]; then
        admission_release_busy "$session" "$token"
    fi
    [[ $status == 0 ]] || refuse 'release delivery UNKNOWN; do not resend'
    result=$(admission_guest --status) || refuse 'release read-back UNKNOWN'
    if [[ $mode == --live && $result == "held:$session" ]]; then
        admission_settle_unused "$session" "$token" "$generation"
        return
    fi
    [[ $result == "released:$session:$token:$generation" ]] || refuse 'release binding mismatch'
    # Delivery alone never starts the service. Only confirmed matching release
    # permits this distinct, once-only start with its own durable intent.
    intent start-runner
    timeout 90 pct exec "$VMID" -- systemctl start -- "$GUEST_SERVICE" >/dev/null 2>&1 || refuse 'runner start UNKNOWN; do not resend'
    timeout 10 pct exec "$VMID" -- systemctl is-active --quiet "$GUEST_SERVICE" >/dev/null 2>&1 || refuse 'released runner start not confirmed'
    log 'validated admission released and managed runner active (GitHub online state not established)'
    rm -- "$PENDING" "$ADMISSION" || exit 1
    sync -f "$STATE_DIR" || exit 1
}

admission_release_busy() {
    local session=$1 token=$2
    # The guest's typed lock-busy reply (exit 75) proves --release acquired no
    # lock and changed nothing; any other failure remains UNKNOWN. Keep the
    # guest held: record its session as closed (it was read back held before
    # delivery), withdraw this undelivered authorization, then clear the
    # release intent. The next tick takes the ordinary full reset.
    trusted_path "$PENDING"
    [[ -f $PENDING && $(stat -c '%a' -- "$PENDING") == 600 && $(cat -- "$PENDING") == "$busy_identity"$'\n''step=release' ]] || refuse 'release pending identity changed'
    admission_session=$session admission_stop=CLOSED admission_unused='' admission_generation=''
    admission_save
    rm -- "$STATE_DIR/release-$token" || exit 1
    sync -f "$STATE_DIR" || exit 1
    rm -- "$PENDING" || exit 1
    sync -f "$STATE_DIR" || exit 1
    refuse 'release not submitted: guest admission lock busy (no-submission proof); guest held; next tick takes the full reset'
}

admission_settle_unused() {
    local session=$1 token=$2 generation=$3 result reason file release_receipt
    # Only this invocation's successful delivery, before ANY start intent, can
    # reach here. A lost delivery reply and pre-existing pending remain UNKNOWN.
    trusted_path "$PENDING"
    [[ -f $PENDING && $(stat -c '%a' -- "$PENDING") == 600 && $(cat -- "$PENDING") == "$busy_identity"$'\n''step=release' ]] || refuse 'release pending identity changed'
    release_receipt="$admission_identity"$'\n'"session=$session"$'\n'"generation=$generation"$'\n'"release=$token"
    for file in "$STATE_DIR/release-$token" "$STATE_DIR/completed-$token"; do
        trusted_path "$file"
        [[ -f $file && $(stat -c '%a' -- "$file") == 600 && $(cat -- "$file") == "$release_receipt" ]] || refuse 'release receipt changed'
    done
    result=$(admission_guest --release-status "$session" "$token" "$generation") || refuse 'release revocation unproven; pending retained'
    reason=${result#"revoked-clean:$session:$token:$generation:"}
    [[ $reason != "$result" ]] || refuse 'release revocation binding mismatch'
    case "$reason" in hold|marker-stale|monitor-invalid|revocation-pending|job-finished|precheck) ;;
        *) refuse 'release revocation reason invalid' ;;
    esac
    # Persist the NEW session's veto before clearing pending. Its consumed
    # release remains unusable; only the next ordinary full reset can progress.
    admission_session=$session admission_stop=CLOSED
    admission_unused=$token admission_generation=$generation
    admission_save
    rm -- "$PENDING" || exit 1
    sync -f "$STATE_DIR" || exit 1
    log "release not in effect; guest held; reason=$reason; next full reset required"
}

admission_reconcile() {
    [[ $admission_stop == UNKNOWN ]] || refuse 'no UNKNOWN admission stop to reconcile'
    if [[ -e $PENDING || -L $PENDING ]]; then
        trusted_path "$PENDING"
        [[ -f $PENDING && $(cat -- "$PENDING") == "$busy_identity"$'\n''step=stop-runner' ]] || refuse 'pending is not this admission stop; reconcile separately'
    fi
    validate_target
    [[ $(guest_state) == running ]] || refuse 'admission guest unavailable for read-back'
    admission_confirm
    if [[ -e $PENDING ]]; then
        rm -- "$PENDING" || exit 1
        sync -f "$STATE_DIR" || exit 1
    fi
    log 'admission stop reconciled from guest state; no stop submission or release'
}
