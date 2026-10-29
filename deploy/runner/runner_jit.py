"""One JIT generation, opt-in only. No retry of an uncertain mutation.

The shell entry uses common.sh's root/path guards. Python repeats those guards
for configuration/state. Transport and guest objects are injectable in offline
tests, never selected by an environment variable or by untrusted job input.
"""
import argparse
import base64
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import resource
import stat
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request

LIMIT = 1024 * 1024
STATE = Path('/var/lib/homelab-runner-jit')
RESET_STATE = Path('/var/lib/homelab-runner-reset')
HELPER = '/usr/local/lib/homelab-runner/jit_guest.py'
ENV = {'PATH': '/usr/sbin:/usr/bin:/sbin:/bin', 'LANG': 'C'}
PHASES = {'NEW', 'READY', 'POST_PENDING', 'REJECTED', 'REGISTERED', 'DELIVERY_PENDING',
          'DELIVERED', 'START_PENDING', 'RUNNING', 'EXITED', 'ORPHAN', 'SHUTDOWN_PENDING',
          'SHUTDOWN_DONE', 'ROLLBACK_PENDING', 'ROLLBACK_DONE', 'BOOT_PENDING', 'BOOT_DONE',
          'CLEANUP', 'DELETE_PENDING', 'REMOTE_ABSENT', 'STOP_PENDING', 'STOP_UNCONFIRMED',
          'COMPLETE', 'HALTED'}
# --read-counter protocol. Each row is (reset action, clean/pre-mint action):
# None permits that check; a status durably halts the generation. Keep the
# result/action table in the runbook in sync. A gap is distinct from bad data.
WITNESS_ACTIONS = {
    'zero': (None, None),
    'one': (None, 'witness-not-clean'),
    'multiple': ('witness-multiple-jobs', 'witness-multiple-jobs'),
    'observation-gap': (None, 'witness-not-clean'),
    'baseline-mismatch': ('witness-baseline-mismatch', 'witness-baseline-mismatch'),
    'invalid': ('witness-invalid-output', 'witness-invalid-output'),
    'unavailable': ('witness-unavailable', 'witness-unavailable'),
}


class Refusal(Exception):
    """Only constant, non-secret messages may cross the CLI boundary."""


class WitnessRefusal(Refusal):
    def __init__(self, status):
        self.status = status
        super().__init__('witness refused; owner reconciliation required')


def witness_result(raw):
    """Parse one ASCII protocol token, optionally followed by one line feed."""
    token = raw.removesuffix(b'\n')
    if re.fullmatch(rb'(0|[1-9][0-9]{0,19})', token):
        return 'zero' if token == b'0' else 'one' if token == b'1' else 'multiple'
    return {b'observation-gap': 'observation-gap',
            b'baseline-mismatch': 'baseline-mismatch'}.get(token, 'invalid')


class APIError(Refusal):
    def __init__(self, status=0):
        self.status = status
        super().__init__('GitHub outcome requires reconciliation')


def trusted(path, mode=None, directory=False):
    path = Path(path)
    if not path.is_absolute() or '..' in path.parts:
        raise Refusal('unsafe protected path')
    for item in (path, *path.parents):
        info = item.lstat()
        if stat.S_ISLNK(info.st_mode) or info.st_uid != 0 or info.st_mode & 0o022:
            raise Refusal('untrusted protected path')
    info = path.stat()
    if not (stat.S_ISDIR(info.st_mode) if directory else stat.S_ISREG(info.st_mode)):
        raise Refusal('unexpected protected file type')
    if mode is not None and stat.S_IMODE(info.st_mode) != mode:
        raise Refusal('incorrect protected file mode')


def decode(raw):
    def pairs(items):
        result = {}
        for key, value in items:
            if key in result:
                raise Refusal('duplicate JSON field')
            result[key] = value
        return result
    if len(raw) > LIMIT:
        raise Refusal('oversized data')
    return json.loads(raw, object_pairs_hook=pairs)


def positive(value):
    return type(value) is int and 0 < value < 2**53


def config(path):
    path = Path(path)
    if path.name == 'reset.conf' or any((p / '.git').exists() for p in path.parents):
        raise Refusal('JIT configuration must be outside the repository and reset.conf')
    trusted(path, 0o600)
    data = decode(Path(path).read_bytes())
    keys = {'app_id', 'installation_id', 'private_key_file', 'api_url', 'repository',
            'vmid', 'snapshot', 'hostname', 'runner_dir', 'runner_uid',
            'persistent_service', 'reset_lockfile', 'runner_group_id', 'labels'}
    if not isinstance(data, dict) or set(data) != keys:
        raise Refusal('invalid JIT configuration keys')
    for key in ('app_id', 'installation_id', 'vmid', 'runner_uid', 'runner_group_id'):
        if not positive(data[key]):
            raise Refusal('invalid numeric configuration')
    vmid = data['vmid']
    if vmid < 100 or vmid in (101, 210) or 3000 <= vmid <= 4999:
        raise Refusal('protected VMID')
    patterns = {
        'repository': r'[A-Za-z0-9_-]+/[A-Za-z0-9_.-]+',
        'snapshot': r'[A-Za-z][A-Za-z0-9_-]{0,39}',
        'hostname': r'[A-Za-z0-9][A-Za-z0-9.-]*',
        'runner_dir': r'/[A-Za-z0-9_/-]+',
        'persistent_service': r'[A-Za-z0-9][A-Za-z0-9_.@-]*\.service',
        'reset_lockfile': r'/var/lib/homelab-runner-reset/[A-Za-z0-9_-]+\.lock',
    }
    for key, pattern in patterns.items():
        if not isinstance(data[key], str) or not re.fullmatch(pattern, data[key]):
            raise Refusal('invalid target configuration')
    if data['snapshot'] == 'current' or data['runner_dir'].endswith('/'):
        raise Refusal('invalid snapshot or runner directory')
    if data['repository'].split('/')[1] in ('.', '..'):
        raise Refusal('invalid repository')
    url = urllib.parse.urlsplit(data['api_url'])
    if (url.scheme != 'https' or not url.hostname or url.username or url.password
            or url.query or url.fragment or url.path not in ('', '/api/v3')
            or url.port not in (None, 443)):
        raise Refusal('API URL must be a direct HTTPS origin')
    labels = data['labels']
    if (not isinstance(labels, list) or not labels or len(labels) > 20
            or any(not isinstance(x, str) or not re.fullmatch(r'[A-Za-z0-9_-]{1,64}', x) for x in labels)
            or not {'self-hosted', 'Linux', 'X64'}.issubset(labels)
            or len(set(labels)) != len(labels)):
        raise Refusal('explicit runner labels required')
    if any((p / '.git').exists() for p in Path(data['private_key_file']).parents):
        raise Refusal('private key must be outside the repository')
    trusted(data['private_key_file'], 0o600)
    return data


def command(argv, payload=None, timeout=30, *, pass_fds=()):
    # Child stderr (including openssl and pct diagnostics) is never journaled.
    try:
        result = subprocess.run(argv, input=payload, stdout=subprocess.PIPE,
                                stderr=subprocess.DEVNULL, timeout=timeout, env=ENV,
                                check=False, pass_fds=pass_fds)
    except (OSError, subprocess.TimeoutExpired):
        raise Refusal('command outcome unknown') from None
    if result.returncode or len(result.stdout) > LIMIT:
        raise Refusal('command failed or outcome unknown')
    return result.stdout


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class GitHub:
    def __init__(self, cfg, transport=None, signer=command, now=time.time):
        self.cfg, self.signer, self.now = cfg, signer, now
        self.transport = transport or self.http
        self.token, self.expires = None, 0
        self.repo = '/repos/' + cfg['repository']

    def http(self, method, path, auth, body):
        request = urllib.request.Request(
            self.cfg['api_url'] + path, method=method,
            data=None if body is None else json.dumps(body).encode(),
            headers={'Authorization': 'Bearer ' + auth, 'Accept': 'application/vnd.github+json',
                     'Content-Type': 'application/json', 'User-Agent': 'homelab-runner-jit',
                     'X-GitHub-Api-Version': '2022-11-28'})
        # No environment proxy, redirect forwarding, HTTP retry or body logging.
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
        try:
            with opener.open(request, timeout=30) as response:
                raw = response.read(LIMIT + 1)
                return response.status, decode(raw) if raw else {}
        except urllib.error.HTTPError as error:
            status = error.code
            error.close()
            raise APIError(status) from None
        except Exception:
            raise APIError() from None

    def authorize(self):
        if self.token and self.now() < self.expires:
            return
        def b64(value):
            return base64.urlsafe_b64encode(value).rstrip(b'=').decode()
        now = int(self.now())
        header = b64(b'{"alg":"RS256","typ":"JWT"}')
        claims = b64(json.dumps({'iat': now - 60, 'exp': now + 540,
                                 'iss': str(self.cfg['app_id'])}).encode())
        signing = (header + '.' + claims).encode()
        # config() has checked trust and repository ancestry. The child gets
        # only this descriptor; the deployment-owned key path stays in-process.
        try:
            with open(self.cfg['private_key_file'], 'rb') as key:
                signature = self.signer(['openssl', 'dgst', '-sha256', '-sign',
                                         '/dev/fd/' + str(key.fileno())], signing,
                                        pass_fds=(key.fileno(),))
        except OSError:
            raise Refusal('private key unavailable') from None
        jwt = signing.decode() + '.' + b64(signature)
        status, data = self.transport('POST', '/app/installations/' + str(self.cfg['installation_id'])
                                      + '/access_tokens', jwt,
                                      {'repositories': [self.cfg['repository'].split('/')[1]],
                                       'permissions': {'administration': 'write'}})
        if status != 201 or not isinstance(data, dict):
            raise APIError(status)
        token = data.get('token')
        if not isinstance(token, str) or not token or any(ord(c) < 33 or ord(c) > 126 for c in token):
            raise APIError()
        # GitHub returns an ISO timestamp, nominally one hour; never assume TTL.
        import datetime
        try:
            expiry = datetime.datetime.fromisoformat(data['expires_at'].replace('Z', '+00:00'))
            deadline = expiry.timestamp()
        except Exception:
            raise APIError() from None
        if expiry.tzinfo is None or not now + 60 < deadline <= now + 3660:
            raise APIError()
        self.token, self.expires = token, deadline - 60

    def request(self, method, suffix, body=None):
        self.authorize()
        return self.transport(method, self.repo + '/actions/runners' + suffix, self.token, body)

    def generate(self, name):
        status, data = self.request('POST', '/generate-jitconfig',
                                    {'name': name, 'runner_group_id': self.cfg['runner_group_id'],
                                     'labels': self.cfg['labels'], 'work_folder': '_work'})
        if status != 201:
            raise APIError(status)
        try:
            runner = data['runner']
            encoded = data['encoded_jit_config']
            if (runner['name'] != name or not positive(runner['id']) or not isinstance(encoded, str)
                    or not encoded or len(encoded) > LIMIT // 2
                    or not re.fullmatch(r'[A-Za-z0-9+/=_-]+', encoded)):
                raise ValueError()
            return runner['id'], encoded.encode()
        except (ValueError, KeyError, TypeError):
            raise APIError() from None

    def find(self, name):
        # Exact name filter; reject truncation, duplicates and alien entries.
        status, data = self.request('GET', '?' + urllib.parse.urlencode({'name': name, 'per_page': 100}))
        if status != 200 or not isinstance(data, dict):
            raise APIError(status)
        runners = data.get('runners')
        count = data.get('total_count')
        if (type(count) is not int or count not in (0, 1) or not isinstance(runners, list)
                or len(runners) != count):
            raise APIError()
        if not runners:
            return None
        runner = runners[0]
        if (not isinstance(runner, dict) or runner.get('name') != name
                or not positive(runner.get('id')) or type(runner.get('busy')) is not bool):
            raise APIError()
        return {'id': runner['id'], 'busy': runner['busy']}

    def delete(self, runner_id):
        status, _ = self.request('DELETE', '/' + str(runner_id))
        if status not in (204, 404):
            raise APIError(status)


class Journal:
    """One file per generation, atomic replacement + directory fsync before IO."""
    def __init__(self, directory, identity):
        self.directory, self.identity, self.record = Path(directory), identity, None

    def begin(self, generation):
        files = sorted(self.directory.glob('generation-*.json'),
                       key=lambda p: int(p.stem.split('-')[1]))
        latest = decode(files[-1].read_bytes()) if files else None
        if files:
            if (latest.get('identity') != self.identity or not positive(latest.get('generation'))
                    or latest.get('name') != 'homelab-runner-g' + str(latest['generation'])
                    or latest.get('phase') not in PHASES
                    or files[-1].name != 'generation-' + str(latest['generation']) + '.json'
                    or (latest.get('phase') == 'COMPLETE' and
                        (not latest.get('reset_boot') or latest.get('remote_absence_confirmed') is not True))):
                raise Refusal('generation identity mismatch')
            if generation == latest['generation']:
                self.record = latest
                return False
            if generation != latest['generation'] + 1 or latest.get('phase') != 'COMPLETE':
                raise Refusal('previous generation unresolved or generation not sequential')
        elif generation != 1:
            raise Refusal('initial generation must be one')
        self.record = {'identity': self.identity, 'generation': generation,
                       'name': 'homelab-runner-g' + str(generation), 'phase': 'NEW',
                       'previous_boot': latest.get('reset_boot') if latest else None}
        self.save()
        return True

    def save(self, **fields):
        self.record.update(fields)
        # Preserve mutation/confirmation history without responses or secrets.
        self.record.setdefault('events', []).append({
            key: self.record[key] for key in ('phase', 'status', 'runner_id', 'delete_for') if key in self.record})
        path = self.directory / ('generation-' + str(self.record['generation']) + '.json')
        fd, temporary = tempfile.mkstemp(prefix='.record-', dir=self.directory)
        try:
            with os.fdopen(fd, 'w') as stream:
                json.dump(self.record, stream, sort_keys=True)
                stream.write('\n')
                stream.flush()
                os.fsync(stream.fileno())
            os.replace(temporary, path)
            directory = os.open(self.directory, os.O_RDONLY | os.O_DIRECTORY)
            try:
                os.fsync(directory)
            finally:
                os.close(directory)
        finally:
            if os.path.exists(temporary):
                os.unlink(temporary)


class Guest:
    def __init__(self, cfg, run=command, sleep=time.sleep):
        self.cfg, self.run, self.sleep = cfg, run, sleep

    def pct(self, *args, payload=None, timeout=30):
        return self.run(['pct', args[0], str(self.cfg['vmid']), *args[1:]], payload, timeout)

    def helper(self, action, generation):
        return decode(self.pct('exec', '--', 'python3', '-I', '-S', HELPER,
                               action, str(generation)))

    def latches(self):
        # Do this before *any* PVE read, including on restart/reconcile.
        for name in ('pending', 'stuck', 'admission-veto', 'bootstrap-pending'):
            if os.path.lexists(RESET_STATE / name):
                raise Refusal('reset latch present; owner reconciliation required')

    def target(self):
        roots = []
        for extra in ((), ('--snapshot', self.cfg['snapshot'])):
            raw = self.pct('config', *extra).decode()
            fields = {}
            # Mirror runner-reset.sh validate_config, including its exact line
            # grammar, blank handling and identity-only duplicate checks. Raw
            # lxc.* directives can add storage/hooks outside rollback custody.
            for line in raw.split('\n'):
                if not line or line.startswith('#'):
                    continue
                match = re.fullmatch(r'([a-zA-Z][a-zA-Z0-9_]*):[ \t]*(.*)', line)
                if not match:
                    raise Refusal('invalid guest or snapshot configuration')
                key, value = match.groups()
                if re.fullmatch(r'mp[0-9]+', key):
                    raise Refusal('invalid guest or snapshot configuration')
                if key in ('rootfs', 'unprivileged', 'hostname', 'template'):
                    if key in fields:
                        raise Refusal('duplicate guest or snapshot identity field')
                    fields[key] = value
            if (fields.get('unprivileged') != '1' or (fields.get('template') or '0') != '0'
                    or fields.get('hostname') != self.cfg['hostname'] or not fields.get('rootfs')):
                raise Refusal('guest or snapshot identity mismatch')
            roots.append(fields['rootfs'])
        if roots[0] != roots[1]:
            raise Refusal('guest and snapshot storage differ')

    def state(self):
        result = self.pct('status').decode().strip()
        if result not in ('status: running', 'status: stopped'):
            raise Refusal('guest state unknown')
        return result.split(': ')[1]

    def counter(self, clean=False):
        try:
            raw = self.pct('exec', '--', '/usr/local/lib/homelab-runner/job-witness.sh',
                           '--read-counter', self.cfg['snapshot'])
        except Refusal:
            result = 'unavailable'
        else:
            result = witness_result(raw)
        status = WITNESS_ACTIONS[result][int(clean)]
        if status is not None:
            raise WitnessRefusal(status)
        return result

    def worker_absent(self):
        # Exit 10 is authenticated absence; pct exit 1/transport failure is not.
        result = self.pct('exec', '--', '/bin/bash', '-p', '-c',
                          'python3 -I -S /usr/local/lib/homelab-runner/worker_identity.py --probe "$1" "$2"; '
                          'rc=$?; [ "$rc" = 10 ] || exit 2; printf absent', '_',
                          self.cfg['runner_dir'], str(self.cfg['runner_uid']))
        if result != b'absent':
            raise Refusal('Worker present or unknown')

    def preconditions(self, generation):
        self.latches()
        self.target()
        if self.state() != 'running':
            raise Refusal('guest must be running')
        result = self.helper('preflight', generation)
        if (result.get('persistent_service') != self.cfg['persistent_service']
                or result.get('runner_dir') != self.cfg['runner_dir']
                or result.get('runner_uid') != self.cfg['runner_uid']):
            raise Refusal('host and guest configuration differ')
        self.worker_absent()
        self.counter(clean=True)
        return result['boot_id']

    def deliver(self, generation, encoded):
        self.pct('exec', '--', 'python3', '-I', '-S', HELPER, 'receive', str(generation), payload=encoded)

    def start(self, generation):
        self.pct('exec', '--', 'systemctl', 'start', '--', 'homelab-runner-jit@' + str(generation) + '.service')

    def exited(self, generation, boot):
        result = self.helper('status', generation)
        if result.get('boot_id') != boot:
            raise Refusal('guest rebooted without a confirmed reset')
        return result.get('exited') is True

    def stop(self, generation):
        self.worker_absent()
        self.pct('exec', '--', 'systemctl', 'stop', '--', 'homelab-runner-jit@' + str(generation) + '.service', timeout=75)


class Cycle:
    def __init__(self, journal, api, guest, sleep=time.sleep, clock=time.monotonic):
        self.j, self.api, self.guest, self.sleep, self.clock = journal, api, guest, sleep, clock

    def fail(self, status):
        self.j.save(status=status)
        raise Refusal('generation latched; inspect phase/status and reconcile')

    def mutation(self, phase, action, done):
        self.j.save(phase=phase, status='UNKNOWN')
        action()
        self.j.save(phase=done, status='confirmed')

    def reset(self, destination):
        self.guest.latches()
        self.guest.target()
        self.guest.worker_absent()
        self.guest.counter()
        self.mutation('SHUTDOWN_PENDING', lambda: self.guest.pct(
            'shutdown', '--timeout', '60', '--forceStop', '0', timeout=75), 'SHUTDOWN_DONE')
        if self.guest.state() != 'stopped':
            self.fail('shutdown-not-confirmed')
        self.mutation('ROLLBACK_PENDING', lambda: self.guest.pct(
            'rollback', self.guest.cfg['snapshot'], timeout=180), 'ROLLBACK_DONE')
        if self.guest.state() != 'stopped':
            self.fail('rollback-state-unknown')
        self.mutation('BOOT_PENDING', lambda: self.guest.pct('start', timeout=90), 'BOOT_DONE')
        # Read-only readiness probes only. No second boot/reset on uncertainty.
        for _ in range(60):
            try:
                boot = self.guest.preconditions(self.j.record['generation'])
                break
            except WitnessRefusal:
                # Readiness retries must never erase invalid witness evidence.
                raise
            except Refusal:
                self.sleep(2)
        else:
            self.fail('clean-witness-not-confirmed')
        self.j.save(phase=destination, reset_boot=boot, status='confirmed')

    def remove(self, idle=False):
        record = self.j.record
        found = self.api.find(record['name'])
        if found is not None:
            if found['id'] != record.get('runner_id'):
                self.fail('runner-id-mismatch')
            if found['busy']:
                self.fail('runner-busy-delete-refused')
            if record['phase'] == 'DELETE_PENDING':
                self.fail('delete-UNKNOWN-still-present')
            self.j.save(phase='DELETE_PENDING', delete_for='idle' if idle else 'cleanup',
                        delete_submitted=True, status='UNKNOWN')
            try:
                self.api.delete(record['runner_id'])
            except APIError:
                pass  # Always read back; never replay DELETE, including on 404.
            found = self.api.find(record['name'])
            if found is not None:
                self.fail('delete-UNKNOWN-still-present')
        self.j.save(phase='REMOTE_ABSENT', remote_absence_confirmed=True, status='absence-confirmed')

    def run(self, generation, stop_idle=False):
        try:
            return self._run(generation, stop_idle)
        except WitnessRefusal as error:
            # Persist the latch and its constant reason together, before any
            # caller can return or a fresh process can resume this generation.
            self.j.save(phase='HALTED', status=error.status)
            raise
        except APIError as error:
            if self.j.record is not None:
                if self.j.record['phase'] in ('NEW', 'READY') and error.status in (401, 403, 409, 429):
                    self.j.save(phase='REJECTED', status='authentication-or-rate-limit')
                else:
                    self.j.save(status='API-readback-unavailable')
            raise

    def _run(self, generation, stop_idle=False):
        self.guest.latches()
        self.j.begin(generation)
        r = self.j.record
        phase = r['phase']
        if phase == 'COMPLETE':
            return
        if phase in ('HALTED', 'REJECTED', 'STOP_UNCONFIRMED'):
            raise Refusal('generation latched; owner reconciliation required')
        if stop_idle and not (phase == 'RUNNING' or
                              (phase in ('DELETE_PENDING', 'REMOTE_ABSENT') and r.get('delete_for') == 'idle')):
            raise Refusal('stop-idle requires an existing started generation')
        if phase == 'NEW':
            boot = self.guest.preconditions(generation)
            if r['previous_boot'] is None:
                # Establish the first rollback locally; subsequent generations use
                # the preceding cycle's durable reset/clean-witness receipt.
                self.reset('READY')
                boot = r['reset_boot']
            elif r['previous_boot'] != boot:
                self.fail('prior-reset-boot-mismatch')
            self.j.save(phase='READY', boot=boot)
            phase = 'READY'
        if phase == 'READY':
            boot = self.guest.preconditions(generation)
            if boot != r.get('boot', r.get('reset_boot')):
                self.fail('pre-mint-boot-mismatch')
            # Pre-existing name is a conflict, never authority to adopt/delete.
            if self.api.find(r['name']) is not None:
                self.j.save(phase='REJECTED', status='name-conflict')
                self.fail('name-conflict')
            self.api.authorize()  # auth failure occurs before POST intent
            self.j.save(phase='POST_PENDING', boot=boot, status='UNKNOWN')
            try:
                runner_id, encoded = self.api.generate(r['name'])
            except APIError as error:
                if error.status in (401, 403, 409, 429):
                    self.j.save(phase='REJECTED', status={401: 'credential-expired', 403: 'forbidden-or-rate-limited',
                                409: 'name-conflict', 429: 'rate-limited'}[error.status])
                    self.fail(r['status'])
                # Includes 5xx, timeout, lost or malformed success reply. A
                # read-back may find the orphan but no config can be recovered.
                self.j.save(status='post-UNKNOWN')
                self.reconcile_post()
                return
            self.j.save(phase='REGISTERED', runner_id=runner_id, status='confirmed')
            self.mutation('DELIVERY_PENDING', lambda: self.guest.deliver(generation, encoded), 'DELIVERED')
            del encoded
            self.mutation('START_PENDING', lambda: self.guest.start(generation), 'RUNNING')
            phase = 'RUNNING'
        if phase == 'POST_PENDING':
            self.reconcile_post()
            return
        if phase == 'RUNNING':
            if stop_idle:
                self.guest.worker_absent()
                self.j.save(delete_for='idle')
                self.remove(idle=True)
                phase = 'REMOTE_ABSENT'
            else:
                deadline = self.clock() + 3300
                while not self.guest.exited(generation, r['boot']):
                    if self.clock() >= deadline:
                        self.fail('listener-timeout-no-automatic-stop')
                    self.sleep(2)
                self.j.save(phase='EXITED')
                phase = 'EXITED'
        if phase in ('REGISTERED', 'DELIVERED'):
            # Crash before/after pipe delivery: never reuse the saved config or
            # start an old generation. Neither stage has submitted a start.
            self.j.save(phase='ORPHAN')
            phase = 'ORPHAN'
        if phase in ('EXITED', 'ORPHAN'):
            self.j.save(delete_for='cleanup')
            self.reset('CLEANUP')
            phase = 'CLEANUP'
        if phase in ('CLEANUP', 'DELETE_PENDING'):
            self.remove(idle=r.get('delete_for') == 'idle')
            phase = 'REMOTE_ABSENT'
        if phase == 'REMOTE_ABSENT':
            if r.get('delete_for') == 'idle':
                # Assignment can race DELETE. Recheck local Worker AFTER server
                # absence; a busy/unknown probe refuses stop and reset.
                self.guest.worker_absent()
                self.j.save(phase='STOP_PENDING', status='UNKNOWN')
                self.guest.stop(generation)
                # Command completion alone grants no reset authority. Keep a
                # non-actionable phase through false, failed or rebooted reads,
                # including a host crash before the readback is persisted.
                self.j.save(phase='STOP_UNCONFIRMED', status='UNKNOWN')
                if not self.guest.exited(generation, r['boot']):
                    self.fail('stop-not-confirmed')
                self.j.save(phase='EXITED', status='confirmed', delete_for='cleanup')
                self.reset('CLEANUP')
                self.remove()
            self.j.save(phase='COMPLETE', status='reset-clean-and-remote-absent')
            return
        self.fail('manual-reconciliation-required')

    def reconcile_post(self):
        found = self.api.find(self.j.record['name'])
        if found is None:
            # Absence is not proof that a timed-out POST cannot finish later.
            self.fail('post-UNKNOWN-absent-not-terminal')
        self.j.save(phase='ORPHAN', runner_id=found['id'], status='orphan-found')
        self.reset('CLEANUP')
        self.remove()
        self.j.save(phase='COMPLETE', status='orphan-removed')


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--config', default=os.environ.get('HOMELAB_RUNNER_JIT_CONFIG'))
    parser.add_argument('--generation', required=True, type=int)
    parser.add_argument('--action', choices=('status', 'cycle', 'stop-idle'), default='status')
    args = parser.parse_args(argv)
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    os.umask(0o077)
    try:
        if os.geteuid() != 0 or not args.config or not positive(args.generation):
            raise Refusal('root, configuration and positive generation required')
        cfg = config(args.config)
        trusted(STATE, 0o700, directory=True)
        trusted(RESET_STATE, directory=True)
        for path in STATE.iterdir():
            trusted(path, 0o600)
        lockpath = Path(cfg['reset_lockfile'])
        if os.path.lexists(lockpath):
            trusted(lockpath, 0o600)
        with open(lockpath, 'a') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            # Second lock serializes JIT callers even if reset lock config drifts.
            with open(STATE / 'jit.lock', 'a') as jitlock:
                fcntl.flock(jitlock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                identity = hashlib.sha256(json.dumps(cfg, sort_keys=True).encode()).hexdigest()
                journal = Journal(STATE, identity)
                if args.action == 'status':
                    path = STATE / ('generation-' + str(args.generation) + '.json')
                    record = decode(path.read_bytes()) if path.exists() else {}
                    # No arbitrary retained data printed, even a damaged record.
                    phase = record.get('phase')
                    print(phase if isinstance(phase, str) and phase in PHASES else 'no-valid-generation-record')
                else:
                    Cycle(journal, GitHub(cfg), Guest(cfg)).run(args.generation, args.action == 'stop-idle')
                    print('generation complete')
        return 0
    except Refusal as error:
        print('REFUSE: ' + str(error), file=sys.stderr)
    except Exception:
        print('REFUSE: operation failed; inspect protected phase/status; never replay UNKNOWN', file=sys.stderr)
    return 1


if __name__ == '__main__':
    sys.exit(main())
