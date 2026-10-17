#!/bin/bash -p
# Guest root only. Counter state is never derived from job-writable logs or time.
set -euo pipefail
HERE=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$HERE/common.sh"
require_root
STATE_DIR=/var/lib/homelab-runner-witness
trusted_path "$(dirname -- "$STATE_DIR")"
[[ ! -e $STATE_DIR && ! -L $STATE_DIR ]] || trusted_path "$STATE_DIR"
exec python3 -I -S - "$STATE_DIR" "$@" <<'PYTHON'
import fcntl
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
import tempfile
import time

state = Path(sys.argv[1])
args = sys.argv[2:]
proc = Path('/proc')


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
        value = stream.read(256)
        if stream.read(1):
            fail('state too large')
    return value


def counter():
    value = read('jobs-seen')
    if not re.fullmatch(r'(0|[1-9][0-9]{0,19})\n', value):
        fail('counter invalid')
    return int(value)


def write(name, value):
    # Persist content before rename, then persist the directory entry.
    fd, temporary = tempfile.mkstemp(prefix='.' + name + '-', dir=state)
    try:
        with os.fdopen(fd, 'w') as stream:
            os.fchmod(stream.fileno(), 0o600)
            stream.write(value)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, state / name)
        directory = os.open(state, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(directory)
        finally:
            os.close(directory)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


def workers():
    found = set()
    for entry in proc.iterdir():
        if not entry.name.isdecimal():
            continue
        try:
            if (entry / 'comm').read_bytes() == b'Runner.Worker\n':
                found.add(entry.name)
        except (FileNotFoundError, ProcessLookupError):
            continue  # The process exited between enumeration and read.
    return found


def service_state(service):
    return subprocess.check_output(['systemctl', 'show', '-p', 'ActiveState', '--value', '--', service],
                                   text=True, timeout=10).strip()


try:
    baseline_mode = len(args) == 4 and args[0] == '--set-clean-baseline' and args[3] == '--confirm-runner-stopped'
    read_mode = len(args) == 2 and args[0] == '--read-counter'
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
        count = counter()
        baseline = read('clean-baseline')
        if baseline != args[1] + '\n0\n':
            print('baseline-mismatch')
        else:
            print(count)
    else:
        lockpath = state / 'lock'
        if lockpath.exists() or lockpath.is_symlink():
            protected(lockpath, 0o600)
        with os.fdopen(os.open(lockpath, os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600), 'w') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            if baseline_mode:
                # The marker is written last: partial preparation is not a valid baseline.
                write('jobs-seen', '0\n')
                write('clean-baseline', args[1] + '\n0\n')
                print('Clean baseline set; snapshot before admitting any job')
            else:
                count = counter()  # Never invent a clean counter on restart/corruption.
                baseline = read('clean-baseline')
                if not re.fullmatch(r'[a-zA-Z][a-zA-Z0-9_-]{0,39}\n0\n', baseline):
                    fail('baseline invalid')
                seen = set()
                while True:
                    for pid in sorted(workers() - seen):
                        if count >= 10**20 - 1:
                            fail('counter exhausted')
                        count += 1
                        write('jobs-seen', str(count) + '\n')
                        seen.add(pid)
                    time.sleep(1)  # Interval only; wall-clock timestamps are never consulted.
except (OSError, ValueError, subprocess.SubprocessError):
    fail('unavailable; preserve state and inspect service journal')
PYTHON
