#!/bin/bash -p
# Guest root only. Counter state is never derived from job-writable logs or time.
set -euo pipefail
HERE=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$HERE/common.sh"
require_root
STATE_DIR=/var/lib/homelab-runner-witness
trusted_path "$(dirname -- "$STATE_DIR")"
[[ ! -e $STATE_DIR && ! -L $STATE_DIR ]] || trusted_path "$STATE_DIR"
trusted_path /usr/local/lib/homelab-runner/worker_identity.py
exec python3 -I -S - "$STATE_DIR" "$@" <<'PYTHON'
import fcntl
import importlib.util
import json
import os
from pathlib import Path
import re
import signal
import socket
import stat
import subprocess
import sys
import tempfile
import time

state = Path(sys.argv[1])
args = sys.argv[2:]
proc = Path('/proc')
# Wait 0.2 seconds between scans; an interval exceeding one second is uncertainty,
# even if shorter than systemd's watchdog window. Only monotonic time is used.
MAX_SCAN_NS = 1_000_000_000
stopping = False


def fail(message):
    sys.exit('REFUSE: witness ' + message)


def protected(path, mode, directory=False):
    info = path.lstat()
    kind = stat.S_ISDIR if directory else stat.S_ISREG
    if not kind(info.st_mode) or (info.st_uid, info.st_gid) != (0, 0) or stat.S_IMODE(info.st_mode) != mode:
        fail('state ownership/type/mode invalid')


def read(name):
    path = state / name
    protected(path, 0o600)
    with path.open() as stream:
        value = stream.read(65536 if name == 'observation' else 256)
        if stream.read(1):
            fail('state too large')
    return value


def number(name):
    value = read(name)
    if not re.fullmatch(r'(0|[1-9][0-9]{0,19})\n', value):
        fail(name + ' invalid')
    return int(value)


def counter():
    return number('jobs-seen')


def sync_directory():
    directory = os.open(state, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(directory)
    finally:
        os.close(directory)


def remove(name):
    path = state / name
    if path.exists() or path.is_symlink():
        protected(path, 0o600)
        path.unlink()
        sync_directory()


def write(name, value):
    # Liveness is ephemeral: readers require a fresh timestamp and the current
    # durable generation. Avoid writeback stalls in the scan loop. Authority
    # still persists content before rename, then persists the directory entry.
    durable = name not in ('scan-progress', 'observation')
    fd, temporary = tempfile.mkstemp(prefix='.' + name + '-', dir=state)
    try:
        with os.fdopen(fd, 'w') as stream:
            os.fchmod(stream.fileno(), 0o600)
            stream.write(value)
            stream.flush()
            if durable:
                os.fsync(stream.fileno())
        os.replace(temporary, state / name)
        if durable:
            sync_directory()
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


# Read-only observations must never write __pycache__ into the installed tree.
sys.dont_write_bytecode = True
identity_spec = importlib.util.spec_from_file_location('worker_identity', '/usr/local/lib/homelab-runner/worker_identity.py')
identity_module = importlib.util.module_from_spec(identity_spec)
identity_spec.loader.exec_module(identity_module)


def workers():
    return identity_module.workers(proc=proc)


def scan_workers(scan_start):
    # Discard a failed observation entirely, including its partial PID set.
    # Each attempt revalidates config and enumerates proc afresh. Do not start
    # another attempt after the existing gap budget; I/O or scheduling within
    # an attempt can still overrun it, which last_scan accounts for below.
    attempt = 0
    while True:
        attempt += 1
        attempt_start = time.monotonic_ns()
        try:
            return workers()
        except identity_module.IdentityChanged:
            # An observed layout/config change is not a transient proc exit.
            raise
        except (OSError, ValueError) as error:
            duration_ms = (time.monotonic_ns() - attempt_start) / 1_000_000
            print(f'{type(error).__name__}: {error}'
                  f' attempt={attempt} duration_ms={duration_ms:.3f}', file=sys.stderr, flush=True)
            if attempt >= 3 or time.monotonic_ns() - scan_start >= MAX_SCAN_NS:
                raise


def service_state(service):
    return subprocess.check_output(['systemctl', 'show', '-p', 'ActiveState', '--value', '--', service],
                                   text=True, timeout=10).strip()


def notify(message):
    address = os.environ.get('NOTIFY_SOCKET', '')
    if not address or address[0] not in ('/', '@'):
        fail('NOTIFY_SOCKET required')
    if address.startswith('@'):
        address = '\0' + address[1:]
    with socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM) as connection:
        connection.connect(address)
        connection.sendall(message.encode('ascii'))


def next_number(value):
    if value >= 10**20 - 1:
        fail('counter or generation exhausted')
    return value + 1


def record_gap(count, generation):
    # Gap FIRST: a crash between these writes can never leave a false zero.
    write('gap', str(generation) + '\n')
    count = next_number(count)
    write('jobs-seen', str(count) + '\n')
    print('WARNING: witness observation gap; DIRTY until clean-baseline preparation', file=sys.stderr, flush=True)
    return count


def gap_present():
    path = state / 'gap'
    if path.exists() or path.is_symlink():
        if number('gap') == 0:
            fail('gap generation invalid')
        return True
    return False


def stop_requested(signum, frame):
    # Do not interrupt a durable update or clear the marker inside a scan.
    # An error/blocked scan still leaves the marker for restart reconciliation.
    global stopping
    stopping = True


try:
    baseline_mode = len(args) == 4 and args[0] == '--set-clean-baseline' and args[3] == '--confirm-runner-stopped'
    read_mode = len(args) == 2 and args[0] in ('--read-counter', '--read-admission', '--read-observation')
    if args and not baseline_mode and not read_mode:
        fail('usage: [--read-counter SNAPSHOT | --set-clean-baseline SNAPSHOT RUNNER_SERVICE --confirm-runner-stopped]')
    if args and (not re.fullmatch(r'[a-zA-Z][a-zA-Z0-9_-]{0,39}', args[1]) or args[1] == 'current'):
        fail('invalid snapshot name')
    if baseline_mode:
        if not re.fullmatch(r'[a-zA-Z0-9][a-zA-Z0-9_.@-]*\.service', args[2]):
            fail('invalid runner service')
        if service_state(args[2]) != 'inactive' or service_state('homelab-runner-witness.service') != 'inactive' or workers():
            fail('stop runner and witness and confirm no Worker before baseline reset')
        if not state.exists():
            state.mkdir(mode=0o700)
    protected(state, 0o700, directory=True)
    if read_mode:
        if service_state('homelab-runner-witness.service') != 'active':
            fail('service not active')
        if args[0] == '--read-observation':
            # One atomic scan record, published AFTER counting every Worker.
            # Never pair a new process probe with the preceding scan's zero.
            deadline = time.monotonic() + .1
            while True:
                raw = read('observation')
                sample = json.loads(raw)
                if (not isinstance(sample, dict) or
                        set(sample) != {'generation', 'count', 'workers', 'scanned'} or
                        not isinstance(sample['generation'], str) or
                        not re.fullmatch(r'[1-9][0-9]{0,19}', sample['generation']) or
                        type(sample['count']) is not int or not 0 <= sample['count'] < 10**20 or
                        type(sample['scanned']) is not int or
                        not isinstance(sample['workers'], list) or
                        any(not isinstance(pid, str) or not re.fullmatch(r'[1-9][0-9]*', pid)
                            for pid in sample['workers']) or
                        len(set(sample['workers'])) != len(sample['workers']) or
                        len(sample['workers']) > sample['count']):
                    fail('invalid scan observation')
                age = time.monotonic_ns() - sample['scanned']
                if age < 0 or age > MAX_SCAN_NS:
                    fail('scan stalled; treating guest as DIRTY')
                if (gap_present() or
                        str(number('generation')) != sample['generation'] or
                        str(number('observer-active')) != sample['generation'] or
                        read('clean-baseline') != args[1] + '\n0\n'):
                    fail('observation changed; treating guest as DIRTY')
                if counter() != sample['count'] or read('observation') != raw:
                    if time.monotonic() >= deadline:
                        fail('observation publication stalled')
                    time.sleep(.005)
                    continue
                if gap_present():
                    fail('observation gap')
                del sample['scanned']
                print(json.dumps(sample, sort_keys=True))
                sys.exit(0)
        count = counter()
        baseline = read('clean-baseline')
        if not re.fullmatch(r'[a-zA-Z][a-zA-Z0-9_-]{0,39}\n0\n', baseline):
            fail('baseline invalid')
        if baseline != args[1] + '\n0\n':
            if args[0] == '--read-admission':
                fail('baseline mismatch')
            print('baseline-mismatch')
        else:
            generation = number('generation')
            if gap_present():
                if args[0] == '--read-admission':
                    fail('observation gap')
                print('observation-gap')
            elif generation == 0 or number('observer-active') != generation:
                fail('active marker missing or generation invalid')
            else:
                progress = read('scan-progress').splitlines()
                if len(progress) != 2 or progress[0] != str(generation) or not re.fullmatch(r'[1-9][0-9]{0,19}', progress[1]):
                    fail('scan progress invalid')
                age = time.monotonic_ns() - int(progress[1])
                if age < 0 or age > MAX_SCAN_NS:
                    fail('scan stalled; treating guest as DIRTY')
                # The daemon commits gap FIRST, then counter, then progress.
                # Fresh progress cannot validate cached clean state unless the
                # surrounding observation still agrees. Refuse a changed read;
                # do not retry or contend with the daemon's lifetime lock.
                if (gap_present() or counter() != count or
                        number('generation') != generation or
                        number('observer-active') != generation or
                        read('clean-baseline') != baseline):
                    fail('observation changed; treating guest as DIRTY')
                if args[0] == '--read-admission':
                    if count != 0:
                        fail('DIRTY cannot authorize admission')
                    print(generation)
                else:
                    print(count)
    else:
        lockpath = state / 'lock'
        if lockpath.exists() or lockpath.is_symlink():
            protected(lockpath, 0o600)
        with os.fdopen(os.open(lockpath, os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600), 'w') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            if baseline_mode:
                # Invalidate the old baseline first. A crash during preparation
                # must not leave a valid baseline with partially cleared state.
                remove('clean-baseline')
                remove('gap')
                remove('observer-active')
                remove('scan-progress')
                remove('observation')
                write('generation', '0\n')
                write('jobs-seen', '0\n')
                write('clean-baseline', args[1] + '\n0\n')
                print('Clean baseline set; snapshot before admitting any job')
            else:
                count = counter()  # Never invent a clean counter on restart/corruption.
                baseline = read('clean-baseline')
                if not re.fullmatch(r'[a-zA-Z][a-zA-Z0-9_-]{0,39}\n0\n', baseline):
                    fail('baseline invalid')
                generation = next_number(number('generation'))
                gap_present()  # Validate retained uncertainty; never clear it.
                marker = state / 'observer-active'
                if marker.exists() or marker.is_symlink():
                    # Presence means unclean even if its contents were damaged.
                    protected(marker, 0o600)
                    count = record_gap(count, generation)
                write('generation', str(generation) + '\n')
                write('observer-active', str(generation) + '\n')
                signal.signal(signal.SIGTERM, stop_requested)
                signal.signal(signal.SIGINT, stop_requested)
                seen = set()
                last_scan = time.monotonic_ns()
                ready = False
                while not stopping:
                    # The start of the previous scan bounds coverage: a slow
                    # scan must not advertise recent progress just by finishing.
                    scan_start = time.monotonic_ns()
                    try:
                        found = scan_workers(scan_start)
                    except identity_module.IdentityChanged:
                        count = record_gap(count, generation)
                        raise
                    if time.monotonic_ns() - last_scan > MAX_SCAN_NS:
                        count = record_gap(count, generation)
                    if number('observer-active') != generation:
                        fail('active marker changed')
                    # A PID returning after observed absence is a new Worker,
                    # not permission to reuse the first job's allowance.
                    seen.intersection_update(found)
                    for pid in sorted(found - seen):
                        count = next_number(count)
                        write('jobs-seen', str(count) + '\n')
                        seen.add(pid)
                    write('scan-progress', str(generation) + '\n' + str(scan_start) + '\n')
                    write('observation', json.dumps(dict(generation=str(generation), count=count,
                                                        workers=sorted(found), scanned=scan_start)) + '\n')
                    last_scan = scan_start
                    if not ready:
                        # Replace both prior-boot liveness files under the new
                        # durable generation before the service becomes active.
                        notify('READY=1')
                        ready = True
                    notify('WATCHDOG=1')  # After durable authority and atomic liveness publication.
                    time.sleep(.2)
                # Reached ONLY on graceful SIGTERM/SIGINT, never on error/exit.
                if time.monotonic_ns() - last_scan > MAX_SCAN_NS:
                    count = record_gap(count, generation)
                remove('observer-active')
except (OSError, ValueError, IndexError, subprocess.SubprocessError) as error:
    print(f'{type(error).__name__}: {error}', file=sys.stderr, flush=True)
    fail('unavailable; preserve state and inspect service journal')
PYTHON
