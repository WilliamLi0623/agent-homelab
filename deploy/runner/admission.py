#!/usr/bin/python3
"""Root-only managed runner admission. No network listener or job-callable IPC.

A fresh /run session is issued by the boot unit; disk snapshots cannot release
it. The host alone supplies a one-use release after settling reset completion.
Admission mutations share a guest lock; a safety request is published before
waiting for it. An uncertain stop is only read back, never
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
LOCK_WAIT_SECONDS = 0.25  # Less than the monitor's 500 ms completion-relative period.
HOLD_LOCK_WAIT_SECONDS = 2.0  # Safety holds outwait ordinary contention, but are bounded.
CHECK_LOCK_WAIT_SECONDS = 5.0  # Outwait 0.5-1 s monitor runs within the 60 s unit start timeout.
# A host release outwaits ordinary monitor runs too (host transport budget 100 s);
# contention beyond it is still a typed no-submission reply, never UNKNOWN.
RELEASE_LOCK_WAIT_SECONDS = 5.0
CGROUP_ROOT = Path('/sys/fs/cgroup')
TOKEN = re.compile(r'[0-9a-f]{64}')
GENERATION = re.compile(r'[1-9][0-9]{0,19}')
REASONS = {'hold', 'marker-stale', 'monitor-invalid', 'revocation-pending',
           'job-finished', 'precheck'}


class StaleMarker(ValueError):
    """Freshness expired (possibly while waiting); never authority to renew."""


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


def unit_state(service):
    properties = ('ActiveState', 'Job', 'MainPID', 'ControlPID', 'ControlGroup', 'UnitFileState', 'Result')
    result = systemctl('show', *(arg for name in properties for arg in ('-p', name)), '--', service)
    fields = {}
    for line in result.splitlines():
        key, separator, value = line.partition('=')
        if not separator or key not in properties or key in fields:
            raise ValueError('ambiguous unit read-back')
        fields[key] = value
    if set(fields) != set(properties):
        raise ValueError('incomplete unit read-back')
    return fields


def stopped_state(fields):
    if (fields['ActiveState'] not in ('inactive', 'failed') or fields['Job'] != '' or
            fields['MainPID'] != '0' or fields['ControlPID'] != '0'):
        return False
    group = fields['ControlGroup']
    if not group:
        # systemd reports no allocated cgroup and no main/control process.
        return True
    if (not group.startswith('/') or group == '/' or
            any(part in ('', '.', '..') for part in group[1:].split('/'))):
        raise ValueError('invalid unit cgroup')
    path = CGROUP_ROOT / group[1:]
    if path.resolve(strict=True) != path:
        raise ValueError('aliased unit cgroup')
    # cgroup v2 populated includes ALL descendant groups, unlike cgroup.procs.
    events = (path / 'cgroup.events').read_text().splitlines()
    return sum(line.startswith('populated ') for line in events) == 1 and 'populated 0' in events


def stopped(service):
    return stopped_state(unit_state(service))


def releasable(fields):
    # reset-failed is an explicit, intent-logged operator recovery step.
    return (fields['UnitFileState'] == 'disabled' and fields['ActiveState'] == 'inactive' and
            fields['Result'] == 'success' and stopped_state(fields))


def witness(snapshot):
    value = subprocess.check_output([WITNESS, '--read-admission', snapshot],
                                    text=True, timeout=10, stderr=subprocess.DEVNULL)
    if not GENERATION.fullmatch(value.removesuffix('\n')) or not value.endswith('\n'):
        raise ValueError('witness admission unavailable')
    return value[:-1]


def observation(snapshot):
    value = subprocess.check_output([WITNESS, '--read-observation', snapshot],
                                    text=True, timeout=10, stderr=subprocess.DEVNULL)
    sample = json.loads(value)
    if (not isinstance(sample, dict) or set(sample) != {'generation', 'count', 'workers'} or
            not isinstance(sample['generation'], str) or not GENERATION.fullmatch(sample['generation']) or
            type(sample['count']) is not int or not 0 <= sample['count'] < 10**20 or
            not isinstance(sample['workers'], list) or
            any(not isinstance(pid, str) or not re.fullmatch(r'[1-9][0-9]*', pid) for pid in sample['workers']) or
            len(set(sample['workers'])) != len(sample['workers']) or len(sample['workers']) > sample['count']):
        raise ValueError('invalid witness observation')
    return sample


def record(*, require_session=True):
    data = read(STATE / 'admission.json')
    fields = {'session', 'phase', 'token', 'generation', 'stop'}
    if (not isinstance(data, dict) or not fields <= set(data) or set(data) - fields - {'stop_session', 'job', 'revoke', 'reason', 'start_attempted'} or
            not isinstance(data['session'], str) or not TOKEN.fullmatch(data['session']) or
            data['phase'] not in ('HELD', 'RELEASING', 'RELEASED', 'VETO') or
            data['stop'] not in ('NONE', 'UNKNOWN', 'CLOSED')):
        raise ValueError('invalid admission record')
    # Upgrade the original schema without discarding an outstanding intent.
    # Its session identified the stop before admission sessions could rotate.
    data.setdefault('stop_session', data['session'] if data['stop'] != 'NONE' else '')
    data.setdefault('job', 0)
    data.setdefault('revoke', '')
    data.setdefault('reason', '')
    # Old records cannot prove that no start was authorized in this session.
    data.setdefault('start_attempted', True)
    if (type(data['start_attempted']) is not bool or
            not isinstance(data['reason'], str) or data['reason'] not in REASONS | {''}):
        raise ValueError('invalid admission history')
    if not isinstance(data['revoke'], str) or (data['revoke'] and not TOKEN.fullmatch(data['revoke'])):
        raise ValueError('invalid revocation fence')
    if type(data['job']) is not int or data['job'] not in (0, 1):
        raise ValueError('invalid authorized job record')
    if (not isinstance(data['stop_session'], str) or
            (data['stop'] == 'NONE' and data['stop_session'] != '') or
            (data['stop'] != 'NONE' and not TOKEN.fullmatch(data['stop_session']))):
        raise ValueError('invalid stop identity')
    if require_session and read(RUNTIME / 'session') != data['session']:
        raise ValueError('boot session mismatch')
    return data


def revoke_request():
    protected(STATE, 0o700)
    path = STATE / 'revoke-request'
    if not path.exists() and not path.is_symlink():
        return ''
    value = read(path)
    if not isinstance(value, str) or not TOKEN.fullmatch(value):
        raise ValueError('invalid revocation request')
    return value


def revocation_pending(data):
    return revoke_request() != data['revoke']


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
        'stop': 'NONE', 'stop_session': '', 'revoke': ''}
    # Only a NEW session after confirmed stop can nominate the current request
    # for acknowledgement by host release. Restart before settlement preserves
    # the pending fence, just like the original stop identity. Never unlink the
    # request: a lock-free publisher could replace it while release is running.
    revoke = revoke_request() if previous['stop'] == 'CLOSED' else previous['revoke']
    # No successful intermediate write grants authority. The release session
    # rotates, but the stop identity does not.
    session = secrets.token_hex(32)
    write(RUNTIME / 'session', session)
    write(STATE / 'admission.json', dict(session=session, phase='HELD',
                                      token='', generation='', stop=previous['stop'],
                                      stop_session=previous['stop_session'], job=0, revoke=revoke,
                                      reason='', start_attempted=False))
    remove_marker()


def checked_observation():
    data = record()
    if revocation_pending(data):
        raise ValueError('admission revocation pending')
    _, snapshot = config()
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
        raise StaleMarker('admission marker stale')
    sample = observation(snapshot)
    if sample['generation'] != data['generation']:
        raise ValueError('witness generation changed')
    if sample['count'] >= 2 or (data['job'] == 1 and sample['count'] != 1):
        raise ValueError('second Worker or counter regression')
    if sample['count'] == 0 and sample['workers']:
        raise ValueError('unrecorded Worker')
    return data, marker, sample


def check():
    data, marker, sample = checked_observation()
    # A consumed release can drain an existing Listener, never start another.
    service, snapshot = config()
    fields = unit_state(service)
    if (data['job'] or sample['count'] != 0 or witness(snapshot) != data['generation'] or
            fields['UnitFileState'] != 'disabled' or fields['Result'] != 'success'):
        raise ValueError('release cannot authorize another start')
    return marker


def close(boot_hold=False, reason='hold'):
    service, _ = config()
    data = record()
    phase = 'HELD' if boot_hold and data['phase'] == 'HELD' else 'VETO'
    if (data['stop'] == 'CLOSED' and data['phase'] == phase and
            (phase == 'HELD' or data['reason'])):
        # Already durably closed and nothing to change: no write and no stop
        # submission, only the marker removal and the read-back. A unit that is
        # no longer stopped takes the original durable UNKNOWN path below.
        remove_marker()
        if stopped(service):
            return
    data['phase'] = phase
    if data['phase'] == 'VETO' and not data['reason']:
        data['reason'] = reason  # Keep the first cause through reconciliation.
    submit = data['stop'] == 'NONE'
    if submit:
        data['stop_session'] = data['session']
    data['stop'] = 'UNKNOWN'
    write(STATE / 'admission.json', data)  # Veto + intent durable BEFORE stop.
    remove_marker()
    if submit:
        try:
            fields = unit_state(service)
            # Do not erase an ExecStartPre failure through an unnecessary stop.
            if not (fields['ActiveState'] == 'failed' and stopped_state(fields)):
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
    pending = True
    try:
        pending = revocation_pending(data)
        data, marker, sample = checked_observation()
    except (ValueError, OSError, subprocess.SubprocessError) as error:
        reason = ('revocation-pending' if pending else
                  'marker-stale' if isinstance(error, StaleMarker) else 'monitor-invalid')
        close(boot_hold=data['phase'] == 'HELD' and not pending, reason=reason)
        return
    if sample['count'] == 1:
        if data['job'] == 0:
            data['job'] = 1
            write(STATE / 'admission.json', data)
        if not sample['workers']:
            close(reason='job-finished')  # Stop any Listener still polling, once.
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
    if revocation_pending(data):
        close()
        raise ValueError('release cannot discard pending revocation')
    if not releasable(unit_state(service)) or witness(snapshot) != generation:
        raise ValueError('release requires stopped runner and matching clean witness')
    # Consume FIRST. A crash loses availability, never renews a release. This
    # command never starts the runner; the host must read it back before the
    # separately journaled start. Lost delivery therefore leaves it inactive.
    # A contended monitor reads without the lock. Publish consumption separately
    # from authority so it cannot mistake the not-yet-written marker for a broken
    # RELEASED pair and trigger OnFailure. RELEASING never permits a start; after
    # a crash the next locked monitor vetoes it, and release cannot be replayed.
    data.update(phase='RELEASING', token=token, generation=generation, stop='NONE', stop_session='', job=0)
    write(STATE / 'admission.json', data)
    write(RUNTIME / 'admissible', dict(session=session, token=token,
                                     generation=generation, issued=time.monotonic_ns()))
    data['phase'] = 'RELEASED'
    write(STATE / 'admission.json', data)


def release_status(session, token, generation):
    """Read-only settlement proof, never a replacement release or start permit."""
    if not TOKEN.fullmatch(session) or not TOKEN.fullmatch(token) or not GENERATION.fullmatch(generation):
        raise ValueError('invalid release binding')
    data = record()
    if (any(data[key] != value for key, value in
            (('session', session), ('token', token), ('generation', generation))) or
            data['phase'] != 'VETO' or data['stop'] != 'CLOSED' or
            data['stop_session'] != session or data['start_attempted'] or
            data['job'] != 0 or not data['reason']):
        raise ValueError('unused release revocation unproven')
    marker = RUNTIME / 'admissible'
    if marker.exists() or marker.is_symlink():
        raise ValueError('revoked marker remains')
    service, snapshot = config()
    if not releasable(unit_state(service)):
        raise ValueError('revoked runner not settled')
    # Current inactivity alone does not establish that this unit never ran.
    # The durable precheck bit also survives systemd forgetting unit history.
    if systemctl('show', '-p', 'ExecMainStartTimestampMonotonic', '--', service) != 'ExecMainStartTimestampMonotonic=0\n':
        raise ValueError('runner has started or history unavailable')
    if (witness(snapshot) != generation or
            observation(snapshot) != dict(generation=generation, count=0, workers=[]) or
            witness(snapshot) != generation):
        raise ValueError('revoked witness not clean in release generation')
    print('revoked-clean:' + session + ':' + token + ':' + generation + ':' + data['reason'])


def bootstrap_status(service, snapshot):
    """Read-only proof for operator bootstrap; ordinary status also covers VETO."""
    if (service, snapshot) != config():
        raise ValueError('host/guest bootstrap binding mismatch')
    data = record()
    if (data['phase'] != 'HELD' or data['token'] or data['job'] or
            data['stop'] == 'UNKNOWN' or revocation_pending(data)):
        raise ValueError('bootstrap requires an unused held session')
    marker = RUNTIME / 'admissible'
    if marker.exists() or marker.is_symlink():
        raise ValueError('bootstrap marker must be absent')
    if not releasable(unit_state(service)):
        raise ValueError('bootstrap runner must be inactive and disabled')
    generation = witness(snapshot)
    sample = observation(snapshot)
    if (sample != dict(generation=generation, count=0, workers=[]) or
            witness(snapshot) != generation):
        raise ValueError('bootstrap witness changed or is not clean')
    print('held:' + data['session'] + ':' + generation)


class LockBusy(BlockingIOError):
    """No lock acquired; a safety hold has already published its request."""


def status_state():
    # Every admission writer replaces admission.json (and boot the session)
    # before acting, so identical bytes around a read bracket no transition.
    protected(STATE, 0o700)
    return read_bytes(STATE / 'admission.json'), read_bytes(RUNTIME / 'session')


def read_bytes(path):
    protected(path, 0o600)
    with path.open('rb') as stream:
        raw = stream.read(4097)
    if len(raw) > 4096:
        raise ValueError('oversized admission record')
    return raw


def status_reply():
    data = record()
    if data['phase'] == 'RELEASED':
        data, _, sample = checked_observation()
        fields = unit_state(config()[0])
        binding = ':' + data['session'] + ':' + data['token'] + ':' + data['generation']
        if (data['start_attempted'] and not data['job'] and sample['count'] == 0 and
                not sample['workers'] and fields['UnitFileState'] == 'disabled' and stopped_state(fields)):
            # The once-only Listener ran (precheck passed) and stopped, inactive
            # or failed, with no job seen and no unit process or cgroup left.
            # Never reported before the start, so a release read-back still
            # reads released.
            return 'stopped' + binding
        if fields['UnitFileState'] != 'disabled' or fields['Result'] != 'success':
            raise ValueError('runner boot/failure state unreconciled')
        phase = 'released' if sample['count'] == 0 else ('running' if sample['workers'] else 'finished')
        return phase + binding
    fields = unit_state(config()[0])
    phase = ('held' if releasable(fields) else 'held-unreconciled') if stopped_state(fields) else 'unknown'
    return phase + ':' + data['session']


def status():
    """Lock-free read-only status, valid only if no transition overlapped it."""
    before = status_state()
    try:
        reply = status_reply()
    except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError):
        if status_state() != before:
            raise LockBusy('admission changed during status') from None
        raise
    if status_state() != before:
        # A concurrent transition: report the typed no-submission busy reply.
        raise LockBusy('admission changed during status')
    return reply


@contextlib.contextmanager
def locked(*, hold=False, check=False, release=False):
    protected(STATE, 0o700)
    path = STATE / 'lock'
    if path.exists() or path.is_symlink():
        protected(path, 0o600)
    fd = os.open(path, os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
    try:
        wait = (CHECK_LOCK_WAIT_SECONDS if check else RELEASE_LOCK_WAIT_SECONDS if release else
                HOLD_LOCK_WAIT_SECONDS if hold else LOCK_WAIT_SECONDS)
        deadline = time.monotonic() + wait
        while True:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    raise LockBusy('admission lock busy') from None
                time.sleep(min(.01, remaining))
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
    if args not in (['--check'], ['--monitor'], ['--hold'], ['--status']) and not (len(args) == 3 and args[0] in ('--session', '--bootstrap-status')) and not (
            len(args) == 4 and args[0] in ('--release', '--release-status')):
        raise ValueError('invalid admission operation')
    if args == ['--hold']:
        # Atomic, root-only and file+directory synced before any lock wait.
        # A unique nonce fences even an in-progress release; only a later held
        # session can acknowledge it. Process death/cap exhaustion cannot lose
        # this request, and it is NOT evidence that a stop was submitted.
        write(STATE / 'revoke-request', secrets.token_hex(32))
    if args == ['--status']:
        # Read-only: never take the admission lock, so a slow observation
        # cannot starve the monitor's marker refresh and revoke a running job.
        print(status())
        return
    with locked(hold=args == ['--hold'], check=args == ['--check'], release=args[0] == '--release'):
        if args == ['--check']:
            try:
                # Persist before the FINAL freshness/revocation check: fsync
                # may stall or overlap a lock-free hold request. A crash or
                # failed write cannot establish an unused release.
                data = record()
                if data['phase'] == 'RELEASED':
                    data['start_attempted'] = True
                    write(STATE / 'admission.json', data)
                check()
            except (ValueError, OSError, subprocess.SubprocessError):
                # Precheck must only veto; invoking stop synchronously from a
                # starting unit would deadlock its systemd start transaction.
                data = record()
                if data['phase'] == 'RELEASED':
                    data['phase'] = 'VETO'
                    if not data['reason']:
                        data['reason'] = 'precheck'
                    write(STATE / 'admission.json', data)
                    remove_marker()
                raise
        elif args == ['--monitor']:
            monitor()
        elif args == ['--hold']:
            close()
            print('closed')
        elif args[0] == '--bootstrap-status':
            bootstrap_status(*args[1:])
        elif args[0] == '--release-status':
            release_status(*args[1:])
        elif args[0] == '--session':
            if tuple(args[1:]) != config():
                raise ValueError('host/guest admission binding mismatch')
            print(record()['session'])
        else:
            release(*args[1:])


def contention_status(args):
    if args == ['--hold']:
        return 1  # Request retained; closure unconfirmed, never non-submission.
    if args == ['--monitor']:
        try:
            data = record()
            if revocation_pending(data):
                return 1
            # RELEASING has consumed a token but grants no start authority.
            # Its locked publisher may not have installed the marker yet.
            if data['phase'] == 'RELEASED':
                marker = read(RUNTIME / 'admissible')
                age = time.monotonic_ns() - marker['issued']
                if (age < 0 or age > MAX_AGE_NS or
                        not all(marker[key] == data[key] for key in ('session', 'token', 'generation'))):
                    return 1  # Genuine safety alert; OnFailure must attempt hold.
        except (OSError, ValueError, KeyError, TypeError):
            return 1
    return 75


if __name__ == '__main__':
    os.umask(0o077)
    try:
        main(sys.argv[1:])
    except LockBusy:
        # Ordinary 75 proves non-submission, unlike a transport timeout. A
        # safety hold already persisted its request and must report failure.
        status = contention_status(sys.argv[1:])
        if status == 75:
            print('lock-busy:no-submission')
        elif sys.argv[1:] == ['--hold']:
            print('ALERT: revocation pending; stop unconfirmed', file=sys.stderr)
        sys.exit(status)
    except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError) as error:
        # No record, environment or transport contents in diagnostics.
        if isinstance(error, StaleMarker) and sys.argv[1:] == ['--check']:
            # The normal precheck veto is already durable. Waiting never
            # refreshes authority or turns expiration into UNKNOWN stop work.
            sys.exit('REFUSE: admission marker stale; start denied')
        sys.exit('ALERT: admission HELD/UNKNOWN; inspect protected state and original systemd job')
