"""Offline-qualified scratch JIT driver. No live adapter or command-line entry.

The trusted transport performs ONE operation per Request, without retries,
redirects, refresh or hidden reads. See runner-jit-minimal-driver-20261201.md.
"""
from dataclasses import dataclass, field, replace, asdict
from enum import Enum, auto
import fcntl
import hashlib
import json
import os
from os import fsync
from pathlib import Path
import re
import secrets
import stat
import time

LIMIT = 65536
_SEAL = object()


class Halt(Exception):
    """Constant, secret-free refusal; manual reconciliation only."""


class JournalError(Halt):
    pass


class Phase(Enum):
    MINT_CLEAN = auto(); TOKEN = auto(); TOKEN_SCOPE = auto(); NAME = auto()
    REGISTER_CLEAN = auto(); REGISTER = auto(); DELIVER_ID = auto(); DELIVER_CLEAN = auto()
    DELIVER = auto(); DELIVERY = auto(); START_ID = auto(); START_LOCAL = auto(); START = auto()
    QUALIFY_ID = auto(); QUALIFY_LOCAL = auto(); RELEASE_ID = auto(); RELEASE_LOCAL = auto()
    RELEASE = auto(); EXIT = auto(); CLEANUP_ID = auto(); CLEANUP_SCOPE = auto()
    SHUTDOWN_EXIT = auto(); SHUTDOWN = auto(); STOPPED = auto(); TARGET = auto()
    ROLLBACK = auto(); TASK = auto(); BOOT_CHECK = auto(); BOOT = auto(); RESTORED = auto()
    DELETE_ID = auto(); DELETE_LOCAL = auto(); DELETE_SCOPE = auto(); DELETE = auto(); DELETED_ID = auto()
    DELETED_SCOPE = auto(); REVOKE = auto(); HALTED = auto(); IDLE = auto()


class Kind(Enum):
    MALFORMED = auto(); UNKNOWN = auto(); DENIED = auto(); CONFLICT = auto()
    MISSING = auto(); ABSENT = auto(); SCOPE = auto(); TOKEN = auto()
    OFFLINE = auto(); ONLINE = auto(); BUSY = auto(); CLEAN = auto()
    DELIVERED = auto(); RUNNING = auto(); EXITED = auto(); WAIT = auto()
    ACK = auto(); STOPPED = auto(); TASK = auto(); DONE = auto(); RESTORED = auto()


@dataclass(frozen=True)
class Target:
    vmid: int
    node: str
    rootfs: str
    storage_sha256: str
    snapshot: str
    snapshot_time: int
    snapshot_marker: str
    listener_sha256: str
    launch_sha256: str
    egress_sha256: str


def positive(value):
    return type(value) is int and 0 < value < 2**53


def boot_id(value):
    return (type(value) is str and re.fullmatch(r'[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}', value)
            and value != '00000000-0000-0000-0000-000000000000')


@dataclass(frozen=True)
class Certificate:
    repository: str
    repository_id: int
    production_repository_id: int
    production_vmid: int
    boot: str
    target: Target
    job: str
    head: str
    app_id: int
    installation_id: int

    def validate(self):
        t = self.target
        if (type(t) is not Target or not all(positive(x) for x in
                (self.repository_id, self.production_repository_id, self.production_vmid, t.vmid, t.snapshot_time,
                 self.app_id, self.installation_id))
                or self.repository_id == self.production_repository_id or t.vmid == self.production_vmid
                or not 100 <= t.vmid < 3000 or t.vmid in (101, 210) or not boot_id(self.boot)
                or not re.fullmatch(r'[A-Za-z0-9_-]+/[A-Za-z0-9_.-]+', self.repository)
                or self.repository.split('/')[1].lower() in ('.', '..', 'agent-homelab')
                or not re.fullmatch(r'jit-scratch-[A-Za-z0-9_-]+', t.snapshot)
                or not re.fullmatch(r'jit-scratch-[a-f0-9]{32}', t.snapshot_marker)
                or not re.fullmatch(r'[A-Za-z0-9-]+', t.node)
                or not re.fullmatch(r'[A-Za-z0-9_-]+:subvol-' + str(t.vmid) + r'-disk-[0-9]+', t.rootfs)
                or not all(type(v) is str and re.fullmatch('[a-f0-9]{64}', v) for v in
                           (t.storage_sha256, t.listener_sha256, t.launch_sha256, t.egress_sha256))
                or not re.fullmatch(r'[1-9][0-9]*:[1-9][0-9]*:[1-9][0-9]*', self.job) or not re.fullmatch('[a-f0-9]{40}', self.head)):
            raise Halt('certificate')

    def fingerprint(self):
        return hashlib.sha256(json.dumps(asdict(replace(self, job='', head='')), sort_keys=True).encode()).hexdigest()


@dataclass(frozen=True, repr=False)
class Observation:
    kind: Kind
    runner: int = 0
    task: str = ''
    boot: str = ''
    secret: str = field(default='', repr=False)
    expiry: float = 0
    provenance: str = ''
    seal: object = field(default=None, repr=False)

    def __post_init__(self):
        if self.seal is not _SEAL or type(self.kind) is not Kind:
            raise Halt('untyped-observation')


@dataclass(frozen=True)
class Request:
    phase: Phase
    operation: str
    mutation: bool
    nonce: str
    generation: int
    name: str
    runner: int
    boot: str
    task: str
    certificate: Certificate
    missing: Observation | None = field(default=None, repr=False)
    token: str = field(default='', repr=False)
    config: str = field(default='', repr=False)
    labels: tuple = ('self-hosted', 'Linux', 'X64', 'jit-scratch')
    prior_tasks: tuple = ()


@dataclass(frozen=True, repr=False)
class Reply:
    nonce: str
    status: int
    body: bytes
    complete: bool


def decode(raw):
    def pairs(items):
        result = {}
        for key, value in items:
            if key in result:
                raise ValueError()
            result[key] = value
        return result
    return json.loads(raw, object_pairs_hook=pairs,
                      parse_constant=lambda _: (_ for _ in ()).throw(ValueError()))


def parse(request, reply, now):
    """The ONLY raw reply boundary. Failure is a variant, never an exception/default."""
    def obs(kind, **values):
        return Observation(kind, seal=_SEAL, **values)
    try:
        if reply is None:
            return obs(Kind.UNKNOWN)
        if (type(reply) is not Reply or reply.nonce != request.nonce or reply.complete is not True
                or type(reply.status) is not int or type(reply.body) is not bytes or len(reply.body) > LIMIT):
            return obs(Kind.MALFORMED)
        op, p, c = request.operation, request.phase, request.certificate
        if reply.status == 404 and op == 'runner' and positive(request.runner):
            return obs(Kind.MISSING, runner=request.runner, provenance=request.nonce)
        expected = 201 if op in ('token', 'register') else 204 if op in ('delete', 'revoke') else 200
        if reply.status != expected:
            return obs(Kind.DENIED if 400 <= reply.status < 500 else Kind.UNKNOWN)
        if op in ('delete', 'revoke'):
            return obs(Kind.ACK) if reply.body == b'' else obs(Kind.MALFORMED)
        data = decode(reply.body)
        if type(data) is not dict:
            return obs(Kind.MALFORMED)
        if op == 'scope':
            if (type(data.get('id')) is not int or data['id'] != c.repository_id
                    or data.get('full_name') != c.repository or data.get('private') is not True):
                return obs(Kind.MALFORMED)
            if p in (Phase.CLEANUP_SCOPE, Phase.DELETE_SCOPE, Phase.DELETED_SCOPE):
                missing = request.missing
                if (type(missing) is not Observation or missing.kind is not Kind.MISSING
                        or missing.runner != request.runner or not missing.provenance):
                    return obs(Kind.MALFORMED)
                return obs(Kind.ABSENT, provenance='scoped-404:' + missing.provenance)
            return obs(Kind.SCOPE)
        if op == 'token':
            if (type(data.get('token')) is not str or not re.fullmatch(r'[A-Za-z0-9_-]{1,4096}', data['token'])
                    or type(data.get('expires_in')) is not int or not 60 < data['expires_in'] <= 3600
                    or data.get('repository_ids') != [c.repository_id]
                    or any(type(v) is not int for v in data['repository_ids'])
                    or data.get('permissions') != {'administration': 'write'}):
                return obs(Kind.MALFORMED)
            return obs(Kind.TOKEN, secret=data['token'], expiry=now + data['expires_in'] - 60)
        if op == 'list':
            count, rows = data.get('total_count'), data.get('runners')
            if (type(count) is not int or count < 0 or type(rows) is not list or len(rows) != count
                    or any(type(row) is not dict for row in rows) or set(data) != {'total_count', 'runners'}):
                return obs(Kind.MALFORMED)
            if count == 0:
                return obs(Kind.ABSENT, provenance='empty-list:' + request.nonce)
            return obs(Kind.CONFLICT)
        if op in ('runner', 'register'):
            row = data.get('runner') if op == 'register' else data
            if (type(row) is not dict or not positive(row.get('id')) or row.get('name') != request.name
                    or op == 'runner' and row['id'] != request.runner):
                return obs(Kind.MALFORMED)
            rid = row['id']
            if type(row.get('busy')) is not bool or row.get('status') not in ('online', 'offline'):
                return obs(Kind.MALFORMED, runner=rid)
            config = data.get('encoded_jit_config', '') if op == 'register' else ''
            if op == 'register' and (type(config) is not str or not re.fullmatch(r'[A-Za-z0-9+/=_-]{1,60000}', config)):
                return obs(Kind.MALFORMED, runner=rid)
            kind = Kind.BUSY if row['busy'] else Kind.ONLINE if row['status'] == 'online' else Kind.OFFLINE
            return obs(kind, runner=rid, secret=config)
        target = asdict(c.target) | {'snapshot_config_time': c.target.snapshot_time,
                                    'attachments': [], 'unprivileged': True}
        # Exact JSON comparison also distinguishes bool, float and integer identities.
        if json.dumps(data.get('target'), sort_keys=True) != json.dumps(target, sort_keys=True):
            return obs(Kind.MALFORMED)
        if op == 'stopped':
            return obs(Kind.STOPPED if data.get('power') == 'stopped' else Kind.MALFORMED)
        if op in ('rollback', 'task'):
            task = data.get('task')
            if (type(task) is not str or not re.fullmatch(r'[A-Za-z0-9:_.@-]{1,256}', task)
                    or type(data.get('generation')) is not int or data['generation'] != request.generation):
                return obs(Kind.MALFORMED)
            if op == 'rollback':
                if data.get('nonce') == request.nonce and task != request.task and task not in request.prior_tasks:
                    return obs(Kind.TASK, task=task)
            elif task == request.task:
                if data.get('status') == 'running' and 'exitstatus' not in data:
                    return obs(Kind.WAIT)
                if data.get('status') == 'stopped' and data.get('exitstatus') == 'OK':
                    return obs(Kind.DONE)
            return obs(Kind.MALFORMED)
        if (type(data.get('generation')) is not int or data['generation'] != request.generation
                or type(data.get('runner_id')) is not int or data['runner_id'] != request.runner):
            return obs(Kind.MALFORMED)
        if op != 'local':
            if (data.get('nonce') == request.nonce and data.get('boot') == request.boot
                    and data.get('job') == c.job and data.get('head') == c.head):
                return obs(Kind.ACK)
            return obs(Kind.MALFORMED)
        boot = data.get('boot')
        if (not boot_id(boot) or (boot == request.boot) != (p != Phase.RESTORED)
                or type(data.get('worker')) is not bool or data['worker'] and p != Phase.EXIT
                or type(data.get('witness')) is not int
                or data['witness'] not in (0, 1)
                or any(type(data.get(k)) is not bool for k in ('listener', 'delivered', 'exit'))):
            return obs(Kind.MALFORMED)
        unit, listener, delivered, exited = (data[k] for k in ('unit', 'listener', 'delivered', 'exit'))
        if unit == 'stopped' and not listener and not exited and data['witness'] == 0:
            return obs(Kind.DELIVERED if delivered else Kind.RESTORED if p == Phase.RESTORED else Kind.CLEAN, boot=boot)
        if unit == 'running' and listener and delivered and not exited and (p == Phase.EXIT or data['witness'] == 0):
            return obs(Kind.RUNNING)
        if (unit == 'stopped' and not listener and delivered and exited and data['worker'] is False
                and data['witness'] == 1
                and data.get('job') == c.job and data.get('head') == c.head):
            return obs(Kind.EXITED)
        if p == Phase.QUALIFY_LOCAL and unit == 'starting' and not listener and delivered and not exited and data['witness'] == 0:
            return obs(Kind.WAIT)
        return obs(Kind.MALFORMED)
    except (ValueError, TypeError, KeyError, RecursionError, OverflowError):
        return obs(Kind.MALFORMED)


# All policy authority is here. Unlisted cells, including HALTED, stay HALTED.
_ADVANCE = (
    (Phase.MINT_CLEAN, Kind.CLEAN, Phase.TOKEN), (Phase.TOKEN, Kind.TOKEN, Phase.TOKEN_SCOPE),
    (Phase.TOKEN_SCOPE, Kind.SCOPE, Phase.NAME), (Phase.NAME, Kind.ABSENT, Phase.REGISTER_CLEAN),
    (Phase.REGISTER_CLEAN, Kind.CLEAN, Phase.REGISTER), (Phase.REGISTER, Kind.OFFLINE, Phase.DELIVER_ID),
    (Phase.DELIVER_ID, Kind.OFFLINE, Phase.DELIVER_CLEAN), (Phase.DELIVER_CLEAN, Kind.CLEAN, Phase.DELIVER),
    (Phase.DELIVER, Kind.ACK, Phase.DELIVERY), (Phase.DELIVERY, Kind.DELIVERED, Phase.START_ID),
    (Phase.START_ID, Kind.OFFLINE, Phase.START_LOCAL), (Phase.START_LOCAL, Kind.DELIVERED, Phase.START),
    (Phase.START, Kind.ACK, Phase.QUALIFY_ID), (Phase.QUALIFY_ID, Kind.ONLINE, Phase.QUALIFY_LOCAL),
    (Phase.QUALIFY_ID, Kind.OFFLINE, Phase.QUALIFY_ID), (Phase.QUALIFY_LOCAL, Kind.RUNNING, Phase.RELEASE_ID),
    (Phase.QUALIFY_LOCAL, Kind.WAIT, Phase.QUALIFY_ID), (Phase.RELEASE_ID, Kind.ONLINE, Phase.RELEASE_LOCAL),
    (Phase.RELEASE_LOCAL, Kind.RUNNING, Phase.RELEASE), (Phase.RELEASE, Kind.ACK, Phase.EXIT),
    (Phase.EXIT, Kind.RUNNING, Phase.EXIT), (Phase.EXIT, Kind.EXITED, Phase.CLEANUP_ID),
    (Phase.CLEANUP_ID, Kind.OFFLINE, Phase.SHUTDOWN_EXIT), (Phase.CLEANUP_ID, Kind.MISSING, Phase.CLEANUP_SCOPE),
    (Phase.CLEANUP_SCOPE, Kind.ABSENT, Phase.SHUTDOWN_EXIT), (Phase.SHUTDOWN_EXIT, Kind.EXITED, Phase.SHUTDOWN),
    (Phase.SHUTDOWN, Kind.ACK, Phase.STOPPED), (Phase.STOPPED, Kind.STOPPED, Phase.TARGET),
    (Phase.TARGET, Kind.STOPPED, Phase.ROLLBACK), (Phase.ROLLBACK, Kind.TASK, Phase.TASK),
    (Phase.TASK, Kind.WAIT, Phase.TASK), (Phase.TASK, Kind.DONE, Phase.BOOT_CHECK),
    (Phase.BOOT_CHECK, Kind.STOPPED, Phase.BOOT), (Phase.BOOT, Kind.ACK, Phase.RESTORED),
    (Phase.RESTORED, Kind.RESTORED, Phase.DELETE_ID), (Phase.DELETE_ID, Kind.OFFLINE, Phase.DELETE_LOCAL),
    (Phase.DELETE_LOCAL, Kind.CLEAN, Phase.DELETE),
    (Phase.DELETE_ID, Kind.MISSING, Phase.DELETE_SCOPE), (Phase.DELETE_SCOPE, Kind.ABSENT, Phase.REVOKE),
    (Phase.DELETE, Kind.ACK, Phase.DELETED_ID), (Phase.DELETED_ID, Kind.MISSING, Phase.DELETED_SCOPE),
    (Phase.DELETED_SCOPE, Kind.ABSENT, Phase.REVOKE), (Phase.REVOKE, Kind.ACK, Phase.IDLE),
)


def decide(phase, observation):
    kind = observation.kind if type(observation) is Observation else observation
    return next((dest for src, accepted, dest in _ADVANCE if src is phase and accepted is kind), Phase.HALTED)


_OPERATIONS = {
    'local': 'MINT_CLEAN REGISTER_CLEAN DELIVER_CLEAN DELIVERY START_LOCAL QUALIFY_LOCAL RELEASE_LOCAL EXIT SHUTDOWN_EXIT RESTORED DELETE_LOCAL',
    'scope': 'TOKEN_SCOPE CLEANUP_SCOPE DELETE_SCOPE DELETED_SCOPE', 'token': 'TOKEN', 'list': 'NAME',
    'register': 'REGISTER', 'runner': 'DELIVER_ID START_ID QUALIFY_ID RELEASE_ID CLEANUP_ID DELETE_ID DELETED_ID',
    'deliver': 'DELIVER', 'start': 'START', 'release': 'RELEASE', 'shutdown': 'SHUTDOWN',
    'stopped': 'STOPPED TARGET BOOT_CHECK', 'rollback': 'ROLLBACK', 'task': 'TASK', 'boot': 'BOOT',
    'delete': 'DELETE', 'revoke': 'REVOKE',
}
MUTATIONS = {'token', 'register', 'deliver', 'start', 'release', 'shutdown', 'rollback', 'boot', 'delete', 'revoke'}
APPROVALS = {Phase[name] for name in 'MINT_CLEAN NAME DELIVER_ID START_ID RELEASE_ID CLEANUP_ID TARGET BOOT_CHECK DELETE_ID REVOKE'.split()}


@dataclass(frozen=True)
class Record:
    sequence: int
    fingerprint: str
    state: str
    phase: str
    generation: int
    nonce: str
    runner: int
    task: str
    boot: str
    reason: str
    job: str = ''
    head: str = ''


class Journal:
    """Protected single-slot append log. No replacement, scan, clear or resume."""
    @staticmethod
    def initialize(path, certificate):
        certificate.validate()
        path = Path(path)
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
        try:
            record = Record(0, certificate.fingerprint(), 'idle', 'IDLE', 0, '', 0, '', certificate.boot, '')
            raw = (json.dumps(asdict(record), sort_keys=True) + '\n').encode()
            if os.write(fd, raw) != len(raw):
                raise JournalError('journal-initialize')
            fsync(fd)
            directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
            try:
                fsync(directory)
            finally:
                os.close(directory)
        finally:
            os.close(fd)

    def __init__(self, path, certificate):
        self.path, self.certificate, self.poisoned, self.fd = Path(path), certificate, False, None

    def __enter__(self):
        try:
            self.certificate.validate()
            parent = self.path.parent
            info = parent.lstat()
            if (not stat.S_ISDIR(info.st_mode) or info.st_uid != os.geteuid()
                    or stat.S_IMODE(info.st_mode) & 0o022 or parent.resolve() != parent):
                raise JournalError('journal-custody')
            self.fd = os.open(self.path, os.O_RDWR | os.O_APPEND | os.O_NOFOLLOW | os.O_NONBLOCK)
            info = os.fstat(self.fd)
            if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.geteuid() or info.st_nlink != 1
                    or stat.S_IMODE(info.st_mode) != 0o600 or info.st_size > 16 * 1024 * 1024):
                raise JournalError('journal-custody')
            fcntl.flock(self.fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            raw = bytearray()
            while len(raw) <= 16 * 1024 * 1024:
                block = os.read(self.fd, 65536)
                if not block:
                    break
                raw.extend(block)
            if not raw or raw[-1:] != b'\n':
                raise JournalError('journal-invalid')
            previous = None
            jobs, tasks = set(), set()
            for index, line in enumerate(raw.splitlines()):
                row = Record(**decode(line))
                if (type(row.sequence) is not int or row.sequence != index
                        or row.fingerprint != self.certificate.fingerprint()
                        or row.state not in ('idle', 'observing', 'acting', 'observed', 'halted')
                        or row.phase not in Phase.__members__ or not boot_id(row.boot)
                        or type(row.generation) is not int or row.generation < 0
                        or type(row.runner) is not int or row.runner < 0
                        or not all(type(v) is str for v in (row.nonce, row.task, row.reason))):
                    raise JournalError('journal-invalid')
                if previous is None:
                    if row != Record(0, self.certificate.fingerprint(), 'idle', 'IDLE', 0, '', 0, '', self.certificate.boot, ''):
                        raise JournalError('journal-invalid')
                elif (previous.state == 'halted' or row.generation != previous.generation + int(previous.state == 'idle')
                      or row.state == 'idle' and (previous.phase != 'REVOKE' or previous.state != 'observed'
                                                 or previous.reason != 'ACK')):
                    raise JournalError('journal-invalid')
                if row.state == 'idle' and (row.phase != 'IDLE' or row.runner or row.task or row.nonce or row.reason):
                    raise JournalError('journal-invalid')
                self.validate_chain(previous, row)
                if row.state == 'observed' and row.phase == 'ROLLBACK':
                    if row.task in tasks:
                        raise JournalError('journal-reused-task')
                    tasks.add(row.task)
                if previous is not None and previous.state == 'idle':
                    if row.job in jobs:
                        raise JournalError('journal-reused-job')
                    jobs.add(row.job)
                previous = row
            self.record = previous
            self.tasks = tuple(sorted(tasks))
            if self.record.state != 'idle' or self.certificate.job in jobs:
                raise Halt('restart-nonidle')
            return self
        except (OSError, ValueError, TypeError, KeyError, Halt):
            self.__exit__(None, None, None)
            raise Halt('journal-unavailable-or-nonidle') from None

    @staticmethod
    def validate_chain(previous, row):
        if previous is None:
            return
        same_request = (row.phase, row.nonce) == (previous.phase, previous.nonce)
        if (not re.fullmatch(r'[1-9][0-9]*:[1-9][0-9]*:[1-9][0-9]*', row.job)
                or not re.fullmatch('[a-f0-9]{40}', row.head)
                or previous.state != 'idle' and (row.job, row.head) != (previous.job, previous.head)):
            raise JournalError('journal-job')
        if previous.state == 'idle':
            valid = row.phase == 'MINT_CLEAN' and row.state == 'observing' and row.reason == 'approval-or-check'
        elif previous.state == 'observed':
            if previous.reason not in Kind.__members__:
                raise JournalError('journal-chain')
            destination = decide(Phase[previous.phase], Kind[previous.reason])
            valid = ((row.state == 'idle' and destination is Phase.IDLE)
                     or (row.state == 'observing' and row.phase == destination.name
                         and row.reason == 'approval-or-check' and row.nonce != previous.nonce)
                     or row.state == 'halted' and same_request)
        elif previous.reason == 'approval-or-check':
            op = next(op for op, names in _OPERATIONS.items() if previous.phase in names.split())
            valid = same_request and (row.state == 'halted' or
                    row.state == ('acting' if op in MUTATIONS else 'observing') and row.reason == '')
        else:
            valid = (same_request and row.state in ('observed', 'halted')
                     and row.reason in Kind.__members__)
        if row.state not in ('idle', 'halted'):
            if row.state == 'observed' and row.phase == 'REGISTER':
                valid = valid and positive(row.runner) and previous.runner == 0
            else:
                valid = valid and row.runner == (0 if previous.state == 'idle' else previous.runner)
            if row.state == 'observed' and row.phase == 'ROLLBACK':
                valid = valid and bool(row.task) and row.task != previous.task
            else:
                valid = valid and row.task == ('' if previous.state == 'idle' else previous.task)
            if row.state == 'observed' and row.phase == 'RESTORED':
                valid = valid and row.boot != previous.boot
            else:
                valid = valid and row.boot == previous.boot
        if row.state == 'idle':
            valid = valid and row.boot == previous.boot
        if not valid:
            raise JournalError('journal-chain')

    def __exit__(self, *_):
        if self.fd is not None:
            os.close(self.fd)
            self.fd = None

    def append(self, state, request, *, reason='', runner=None, task=None, boot=None):
        if self.poisoned:
            raise JournalError('journal-poisoned')
        row = Record(self.record.sequence + 1, self.certificate.fingerprint(), state, request.phase.name,
                     request.generation, request.nonce, request.runner if runner is None else runner,
                     request.task if task is None else task, request.boot if boot is None else boot, reason,
                     request.certificate.job, request.certificate.head)
        if state == 'idle':
            row = replace(row, phase='IDLE', nonce='', runner=0, task='', reason='')
        try:
            if not os.path.samestat(os.fstat(self.fd), self.path.lstat()):
                raise OSError()
            raw = (json.dumps(asdict(row), sort_keys=True) + '\n').encode()
            while raw:
                written = os.write(self.fd, raw)
                if written <= 0:
                    raise OSError()
                raw = raw[written:]
            fsync(self.fd)
        except OSError:
            self.poisoned = True
            raise JournalError('journal-write') from None
        self.record = row


class Driver:
    def __init__(self, path, certificate, transport, approve, *, polls=1800, clock=time.monotonic, sleep=time.sleep):
        self.path, self.certificate, self.transport, self.approve = path, certificate, transport, approve
        self.polls, self.clock, self.sleep = polls, clock, sleep

    def run(self):
        with Journal(self.path, self.certificate) as journal:
            phase, generation = Phase.MINT_CLEAN, journal.record.generation + 1
            boot, runner, task, token, config, expiry, missing = journal.record.boot, 0, '', '', '', 0, None
            remaining = self.polls
            request = None
            try:
                while phase is not Phase.IDLE:
                    operation = next(op for op, names in _OPERATIONS.items() if phase.name in names.split())
                    request = Request(phase, operation, operation in MUTATIONS, secrets.token_hex(16),
                                      generation, 'jit-scratch-g' + str(generation), runner, boot, task,
                                      self.certificate, missing, token, config, prior_tasks=journal.tasks)
                    # Approval callbacks are local only. They may not do remote work.
                    journal.append('observing', request, reason='approval-or-check')
                    if phase in APPROVALS and self.approve(request) is not True:
                        raise Halt('approval')
                    if token and self.clock() >= expiry:
                        raise Halt('token-expired')
                    journal.append('acting' if request.mutation else 'observing', request)
                    try:
                        observation = parse(request, self.transport(request), self.clock())
                    except Exception:
                        observation = parse(request, None, self.clock())
                    destination = decide(phase, observation)
                    # Receipt values only; no raw reply escapes parse().
                    runner = observation.runner or runner
                    task = observation.task or task
                    boot = observation.boot or boot
                    if observation.kind is Kind.MISSING:
                        missing = observation
                    if phase is Phase.TOKEN:
                        token, expiry = observation.secret, observation.expiry
                    if phase is Phase.REGISTER:
                        config = observation.secret
                    journal.append('halted' if destination is Phase.HALTED else 'observed', request,
                                   reason=observation.kind.name, runner=runner, task=task, boot=boot)
                    if destination is Phase.HALTED:
                        raise Halt('evidence-' + observation.kind.name)
                    if destination in (Phase.QUALIFY_ID, Phase.EXIT, Phase.TASK) and destination.value <= phase.value:
                        remaining -= 1
                        if remaining <= 0:
                            raise Halt('poll-budget')
                        self.sleep(1)
                    phase = destination
                journal.append('idle', request, boot=boot)
                return 'idle'
            except JournalError:
                raise Halt('journal-write') from None
            except Exception as error:
                if request is not None and journal.record.state != 'halted':
                    reason = 'interrupted'  # Never persist callback/transport exception text.
                    journal.append('halted', request, reason=reason, runner=runner, task=task, boot=boot)
                raise Halt('halted-manual-reconciliation') from None
