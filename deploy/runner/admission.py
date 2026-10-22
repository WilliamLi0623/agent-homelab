#!/usr/bin/python3
"""Root-only managed runner admission. No network listener or job-callable IPC.

A fresh /run session is issued by the boot unit; disk snapshots cannot release
it. The host alone supplies a one-use release after settling reset completion.
All mutations share a guest lock. An uncertain stop is only read back, never
submitted again, even after process death. Service state is bounded evidence,
not proof of absence of unmanaged Listeners or remote job assignment.
"""
import contextlib
import fcntl
import json
import os
from pathlib import Path
import re
import secrets
import stat
import subprocess
import sys
import tempfile
import time

STATE = Path('/var/lib/homelab-runner-admission')
RUNTIME = Path('/run/homelab-runner-admission')
CONFIG = Path('/etc/homelab-runner/admission.conf')
WITNESS = '/usr/local/lib/homelab-runner/job-witness.sh'
ROOT_UID = ROOT_GID = 0
MAX_AGE_NS = 2_000_000_000
TOKEN = re.compile(r'[0-9a-f]{64}')
GENERATION = re.compile(r'[1-9][0-9]{0,19}')


def protected(path, mode=None, *, boundary=None):
    # Exact 0700/0600 state denies named ACL effective access as well as Unix
    # group/other writes. Deployment must additionally audit trusted ancestry.
    for item in (path, *path.parents):
        info = item.lstat()
        if (stat.S_ISLNK(info.st_mode) or info.st_uid != ROOT_UID or
                info.st_gid != ROOT_GID or info.st_mode & 0o022):
            raise ValueError('untrusted admission path')
        if item == path and mode is not None:
            kind = stat.S_ISDIR if mode == 0o700 else stat.S_ISREG
            if not kind(info.st_mode) or stat.S_IMODE(info.st_mode) != mode:
                raise ValueError('invalid admission type/mode')
        elif not stat.S_ISDIR(info.st_mode):
            raise ValueError('invalid admission ancestry')
        if item == boundary:
            break


def sync_dir(path):
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def write(path, value):
    protected(path.parent, 0o700)
    if path.exists() or path.is_symlink():
        protected(path, 0o600)
    fd, temporary = tempfile.mkstemp(prefix='.' + path.name, dir=path.parent)
    try:
        with os.fdopen(fd, 'w') as stream:
            os.fchmod(stream.fileno(), 0o600)
            json.dump(value, stream, sort_keys=True)
            stream.write('\n')
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
        sync_dir(path.parent)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


def read(path):
    protected(path, 0o600)
    with path.open() as stream:
        raw = stream.read(4097)
    if len(raw) > 4096:
        raise ValueError('oversized admission record')
    def unique(pairs):
        result = {}
        for key, value in pairs:
            if key in result:
                raise ValueError('duplicate admission field')
            result[key] = value
        return result
    return json.loads(raw, object_pairs_hook=unique)


def config():
    protected(CONFIG, 0o600)
    raw = CONFIG.read_text()
    match = re.fullmatch(r'GUEST_SERVICE=([a-zA-Z0-9][a-zA-Z0-9_.@-]*\.service)\n'
                         r'SNAPSHOT=([a-zA-Z][a-zA-Z0-9_-]{0,39})\n', raw)
    if not match or match[2] == 'current' or match[1].startswith('homelab-runner-'):
        raise ValueError('invalid admission config')
    return match[1], match[2]


def systemctl(*args):
    return subprocess.check_output(['/usr/bin/systemctl', *args], text=True,
                                   timeout=90 if args[0] == 'stop' else 10,
                                   stderr=subprocess.DEVNULL)


def stopped(service):
    result = systemctl('show', '-p', 'ActiveState', '-p', 'Job', '--', service)
    return result in ('ActiveState=inactive\nJob=\n', 'Job=\nActiveState=inactive\n')


def witness(snapshot):
    value = subprocess.check_output([WITNESS, '--read-admission', snapshot],
                                    text=True, timeout=10, stderr=subprocess.DEVNULL)
    if not GENERATION.fullmatch(value.removesuffix('\n')) or not value.endswith('\n'):
        raise ValueError('witness admission unavailable')
    return value[:-1]


def record(*, require_session=True):
    data = read(STATE / 'admission.json')
    fields = {'session', 'phase', 'token', 'generation', 'stop'}
    if (not isinstance(data, dict) or set(data) not in (fields, fields | {'stop_session'}) or
            not isinstance(data['session'], str) or not TOKEN.fullmatch(data['session']) or
            data['phase'] not in ('HELD', 'RELEASED', 'VETO') or
            data['stop'] not in ('NONE', 'UNKNOWN', 'CLOSED')):
        raise ValueError('invalid admission record')
    # Upgrade the original schema without discarding an outstanding intent.
    # Its session identified the stop before admission sessions could rotate.
    data.setdefault('stop_session', data['session'] if data['stop'] != 'NONE' else '')
    if (not isinstance(data['stop_session'], str) or
            (data['stop'] == 'NONE' and data['stop_session'] != '') or
            (data['stop'] != 'NONE' and not TOKEN.fullmatch(data['stop_session']))):
        raise ValueError('invalid stop identity')
    if require_session and read(RUNTIME / 'session') != data['session']:
        raise ValueError('boot session mismatch')
    return data


def remove_marker():
    # Unlink the leaf itself, never follow it. A directory/corrupt ancestry
    # fails loudly, while the durable veto already forbids use of any marker.
    protected(RUNTIME, 0o700)
    marker = RUNTIME / 'admissible'
    if marker.exists() or marker.is_symlink():
        marker.unlink()
        sync_dir(RUNTIME)


def boot():
    config()
    for directory in (STATE, RUNTIME):
        if not directory.exists():
            protected(directory.parent)
            directory.mkdir(mode=0o700)
            sync_dir(directory.parent)
        protected(directory, 0o700)
    # RuntimeDirectory can disappear on unit restart as well as kernel boot.
    # Neither event proves the original stop settled. Load disk state without
    # trusting /run, including after an interrupted session rollover. Preserve
    # the intent even across a real reboot; only read-back or a checked host
    # release may settle it. Corrupt retained records fail closed.
    path = STATE / 'admission.json'
    previous = record(require_session=False) if path.exists() or path.is_symlink() else {
        'stop': 'NONE', 'stop_session': ''}
    # No successful intermediate write grants authority. The release session
    # rotates, but the stop identity does not.
    session = secrets.token_hex(32)
    write(RUNTIME / 'session', session)
    write(STATE / 'admission.json', dict(session=session, phase='HELD',
                                      token='', generation='', stop=previous['stop'],
                                      stop_session=previous['stop_session']))
    remove_marker()


def check():
    _, snapshot = config()
    data = record()
    if data['phase'] != 'RELEASED':
        raise ValueError('admission HELD')
    marker = read(RUNTIME / 'admissible')
    if (not isinstance(marker, dict) or set(marker) != {'session', 'token', 'generation', 'issued'} or
            any(marker[key] != data[key] for key in ('session', 'token', 'generation')) or
            not isinstance(marker['token'], str) or not TOKEN.fullmatch(marker['token']) or
            type(marker['issued']) is not int):
        raise ValueError('admission marker mismatch')
    age = time.monotonic_ns() - marker['issued']
    if age < 0 or age > MAX_AGE_NS:
        raise ValueError('admission marker stale')
    if witness(snapshot) != data['generation']:
        raise ValueError('witness generation changed')
    return marker


def close(boot_hold=False):
    service, _ = config()
    data = record()
    data['phase'] = 'HELD' if boot_hold and data['phase'] == 'HELD' else 'VETO'
    submit = data['stop'] == 'NONE'
    if submit:
        data['stop_session'] = data['session']
    data['stop'] = 'UNKNOWN'
    write(STATE / 'admission.json', data)  # Veto + intent durable BEFORE stop.
    remove_marker()
    if submit:
        try:
            systemctl('stop', '--', service)
        except (OSError, subprocess.SubprocessError, TimeoutError):
            # The unit/job read-back, never the submission return code, settles
            # this action. A later monitor can settle it without resubmission.
            pass
    if not stopped(service):
        raise ValueError('ALERT: admission stop UNKNOWN; reconcile original job')
    data['stop'] = 'CLOSED'
    write(STATE / 'admission.json', data)


def monitor():
    data = record()
    try:
        marker = check()
    except (ValueError, OSError, subprocess.SubprocessError):
        close(boot_hold=data['phase'] == 'HELD')
        return
    marker['issued'] = time.monotonic_ns()
    write(RUNTIME / 'admissible', marker)


def release(session, token, generation):
    service, snapshot = config()
    if not TOKEN.fullmatch(session) or not TOKEN.fullmatch(token) or not GENERATION.fullmatch(generation):
        raise ValueError('invalid release')
    data = record()
    if data['phase'] != 'HELD' or data['session'] != session or data['token']:
        raise ValueError('release stale, duplicate or vetoed')
    if not stopped(service) or witness(snapshot) != generation:
        raise ValueError('release requires stopped runner and matching clean witness')
    # Consume FIRST. A crash loses availability, never renews a release. This
    # command never starts the runner; the host must read it back before the
    # separately journaled start. Lost delivery therefore leaves it inactive.
    data.update(phase='RELEASED', token=token, generation=generation, stop='NONE', stop_session='')
    write(STATE / 'admission.json', data)
    write(RUNTIME / 'admissible', dict(session=session, token=token,
                                     generation=generation, issued=time.monotonic_ns()))


@contextlib.contextmanager
def locked(*, wait=False):
    protected(STATE, 0o700)
    path = STATE / 'lock'
    if path.exists() or path.is_symlink():
        protected(path, 0o600)
    fd = os.open(path, os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | (0 if wait else fcntl.LOCK_NB))
        yield
    finally:
        os.close(fd)


def main(args):
    if os.geteuid() != 0:
        raise ValueError('root required')
    # Parse before any state/command mutation. There is deliberately no dirty
    # notification, supplied target, command, path or host execution endpoint.
    if args == ['--boot']:
        # StateDirectory creates this before ExecStart, with protected ancestry.
        with locked():
            boot()
        return
    if args not in (['--check'], ['--monitor'], ['--hold'], ['--status']) and not (len(args) == 3 and args[0] == '--session') and not (
            len(args) == 4 and args[0] == '--release'):
        raise ValueError('invalid admission operation')
    # A failure-triggered hold must not disappear on a collision with release.
    # Queue behind the existing transaction, then re-read its durable intent.
    # The caller's service/transport timeout bounds waiting; timeout is UNKNOWN.
    with locked(wait=args == ['--hold']):
        if args == ['--check']:
            try:
                check()
            except (ValueError, OSError, subprocess.SubprocessError):
                # Precheck must only veto; invoking stop synchronously from a
                # starting unit would deadlock its systemd start transaction.
                data = record()
                if data['phase'] == 'RELEASED':
                    data['phase'] = 'VETO'
                    write(STATE / 'admission.json', data)
                    remove_marker()
                raise
        elif args == ['--monitor']:
            monitor()
        elif args == ['--hold']:
            close()
            print('closed')
        elif args[0] == '--session':
            if tuple(args[1:]) != config():
                raise ValueError('host/guest admission binding mismatch')
            print(record()['session'])
        elif args == ['--status']:
            data = record()
            if data['phase'] == 'RELEASED':
                check()
                print('released:' + data['session'] + ':' + data['token'] + ':' + data['generation'])
            elif stopped(config()[0]):
                print('held:' + data['session'])
            else:
                print('unknown:' + data['session'])
        else:
            release(*args[1:])


if __name__ == '__main__':
    os.umask(0o077)
    try:
        main(sys.argv[1:])
    except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError):
        # No record, environment or transport contents in diagnostics.
        sys.exit('ALERT: admission HELD/UNKNOWN; inspect protected state and original systemd job')
