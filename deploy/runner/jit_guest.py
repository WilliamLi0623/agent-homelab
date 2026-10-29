"""Guest endpoint for the opt-in JIT unit. Contains no GitHub credential logic."""
import json
import os
from pathlib import Path
import pwd
import re
import stat
import subprocess
import sys

CONFIG = Path('/etc/homelab-runner/jit-launch.json')
RUNTIME = Path('/run/homelab-runner-jit')
BOOT = Path('/proc/sys/kernel/random/boot_id')
CGROUP = Path('/sys/fs/cgroup')
LIMIT = 512 * 1024
ENV = {'PATH': '/usr/sbin:/usr/bin:/sbin:/bin', 'LANG': 'C'}


def trusted(path, mode=None, directory=False):
    path = Path(path)
    if not path.is_absolute() or '..' in path.parts:
        raise ValueError()
    for part in (path, *path.parents):
        info = part.lstat()
        if info.st_uid != 0 or info.st_mode & 0o022 or stat.S_ISLNK(info.st_mode):
            raise ValueError()
    info = path.stat()
    if not (stat.S_ISDIR(info.st_mode) if directory else stat.S_ISREG(info.st_mode)):
        raise ValueError()
    if mode is not None and stat.S_IMODE(info.st_mode) != mode:
        raise ValueError()


def configuration():
    trusted(CONFIG, 0o644)
    cfg = json.loads(CONFIG.read_bytes())
    if set(cfg) != {'runner_dir', 'runner_uid', 'persistent_service', 'argv'}:
        raise ValueError()
    if (not re.fullmatch(r'/[A-Za-z0-9_/-]+', cfg['runner_dir']) or cfg['runner_dir'].endswith('/')
            or type(cfg['runner_uid']) is not int or cfg['runner_uid'] <= 0
            or cfg['runner_uid'] != pwd.getpwnam('runner').pw_uid
            or not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9_.@-]*\.service', cfg['persistent_service'])):
        raise ValueError()
    argv = cfg['argv']
    # UNVERIFIED launch interface: one deployment-owned argv template, no shell.
    # No working default ships; settle argv on the throwaway runner version.
    if (not isinstance(argv, list) or not argv or len(argv) > 20
            or any(not isinstance(a, str) or not a or '\x00' in a or '\n' in a for a in argv)
            or argv[0] != cfg['runner_dir'] + '/bin/Runner.Listener'
            or sum(a.count('{jitconfig}') for a in argv) != 1):
        raise ValueError()
    return cfg


def tmpfs():
    def mount_path(raw):
        # Decode once: a literal backslash followed by 040 is not a space.
        if re.search(r'\\(?!040|011|012|134)', raw):
            raise ValueError()
        decoded = re.sub(r'\\(040|011|012|134)', lambda m: chr(int(m[1], 8)), raw)
        path = Path(decoded)
        if (not path.is_absolute() or decoded.startswith('//') or '\x00' in decoded
                or '..' in path.parts or str(path) != decoded):
            raise ValueError()
        return path

    mounts, covering = {}, {}
    lines = Path('/proc/self/mountinfo').read_text().split('\n')
    if lines[-1] == '':
        lines.pop()
    for line in lines:
        left, right = line.split(' - ', 1)
        fields, filesystem = left.split(' '), right.split(' ')
        if (len(fields) < 6 or len(filesystem) != 3
                or any(not field or re.search(r'\s|\x00', field) for field in fields + filesystem)
                or not re.fullmatch(r'[1-9][0-9]*', fields[0])
                or not re.fullmatch(r'[0-9]+', fields[1])
                or not re.fullmatch(r'[0-9]+:[0-9]+', fields[2])
                or not re.fullmatch(r'(rw|ro)(,[^,]+)*', fields[5])):
            raise ValueError()
        mid, parent = int(fields[0]), int(fields[1])
        if mid in mounts:
            raise ValueError()
        # A bind mount's root need not be /. Its mount point controls coverage.
        mount_path(fields[3])
        mount = mount_path(fields[4])
        mounts[mid] = (parent, mount, filesystem[0])
        if mount == RUNTIME or mount in RUNTIME.parents:
            covering[mid] = mounts[mid]

    # Overmounts name the covered mount as parent, including at the same path.
    # Demand one complete chain through ALL covering mounts. A unique leaf
    # alone could conceal a detached cycle or a mount hidden by an ancestor.
    leaves = set(covering) - {parent for parent, _, _ in covering.values()}
    if len(leaves) != 1:
        raise ValueError()
    visible = current = leaves.pop()
    seen = set()
    while current in covering:
        if current in seen:
            raise ValueError()
        seen.add(current)
        parent, mount, _ = covering[current]
        if parent in mounts:
            parent_mount = mounts[parent][1]
            if parent_mount != mount and parent_mount not in mount.parents:
                raise ValueError()
        current = parent
    # Only the chain's bottom may have a parent outside the visible namespace.
    if len(seen) != len(covering) or covering[visible][2] != 'tmpfs':
        raise ValueError()


def run(argv):
    result = subprocess.run(argv, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                            timeout=20, env=ENV, check=False)
    if result.returncode or len(result.stdout) > LIMIT:
        raise ValueError()
    return result.stdout.decode()


def unit_state(unit):
    raw = run(['systemctl', 'show', '--property=LoadState,ActiveState,MainPID,ControlPID,Job,ControlGroup', '--', unit])
    fields = {}
    for line in raw.splitlines():
        key, sep, value = line.partition('=')
        if not sep or key in fields:
            raise ValueError()
        fields[key] = value
    if set(fields) != {'LoadState', 'ActiveState', 'MainPID', 'ControlPID', 'Job', 'ControlGroup'}:
        raise ValueError()
    return fields


def stopped(unit, missing=False, failed=True):
    fields = unit_state(unit)
    if fields['LoadState'] not in (('loaded', 'not-found') if missing else ('loaded',)):
        raise ValueError()
    if (fields['ActiveState'] not in (('inactive', 'failed') if failed else ('inactive',)) or fields['MainPID'] != '0'
            or fields['ControlPID'] != '0' or fields['Job'] not in ('', '0')):
        return False
    group = fields['ControlGroup']
    if group:
        if not group.startswith('/') or '..' in Path(group).parts:
            raise ValueError()
        events = CGROUP / group.lstrip('/') / 'cgroup.events'
        # A systemd-retained cgroup that cannot be read is UNKNOWN.
        if 'populated 0' not in events.read_text().splitlines():
            return False
    return True


def preflight(cfg, generation):
    tmpfs()
    if not stopped(cfg['persistent_service'], failed=False):
        raise ValueError()
    enabled = run(['systemctl', 'show', '--property=UnitFileState', '--value', '--', cfg['persistent_service']]).strip()
    if enabled not in ('disabled', 'masked'):
        raise ValueError()
    if not stopped('homelab-runner-jit@' + generation + '.service', missing=True, failed=False):
        raise ValueError()
    active = run(['systemctl', 'list-units', '--all', '--plain', '--no-legend',
                  'homelab-runner-jit@*.service'])
    for line in active.splitlines():
        unit = line.split()[0]
        if not re.fullmatch(r'homelab-runner-jit@[1-9][0-9]*\.service', unit) or not stopped(unit, failed=False):
            raise ValueError()
    # Names only; no registration/credential contents are ever opened.
    install = Path(cfg['runner_dir'])
    if any(p.name.startswith(('.runner', '.credentials')) for p in install.iterdir()):
        raise ValueError()
    if os.path.lexists(RUNTIME):
        trusted(RUNTIME, 0o755, directory=True)
        if any(RUNTIME.iterdir()):
            raise ValueError()
    return {'boot_id': BOOT.read_text().strip(), 'persistent_service': cfg['persistent_service'],
            'runner_dir': cfg['runner_dir'], 'runner_uid': cfg['runner_uid']}


def receive(cfg, generation, stream):
    preflight(cfg, generation)
    encoded = stream.read(LIMIT + 1)
    if not encoded or len(encoded) > LIMIT or not re.fullmatch(rb'[A-Za-z0-9+/=_-]+', encoded):
        raise ValueError()
    RUNTIME.mkdir(mode=0o755, exist_ok=True)
    os.chmod(RUNTIME, 0o755)
    trusted(RUNTIME, 0o755, directory=True)
    # O_EXCL: a lost delivery cannot overwrite/reuse a config. Only rollback
    # clears it. Root owns the directory; runner can read but cannot rename it.
    fd = os.open(RUNTIME / ('config-' + generation), os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o400)
    with os.fdopen(fd, 'wb') as output:
        output.write(encoded)
        output.flush()
        os.fchown(output.fileno(), cfg['runner_uid'], pwd.getpwnam('runner').pw_gid)
        os.fchmod(output.fileno(), 0o400)


def exited(generation):
    tmpfs()
    # Root ExecStopPost creates evidence even if ExecStart failed. It doesn't
    # grant absence until systemd and the cgroup also report stopped.
    if not RUNTIME.exists():
        return
    trusted(RUNTIME, 0o755, directory=True)
    record = {'generation': generation, 'boot_id': BOOT.read_text().strip()}
    fd = os.open(RUNTIME / ('exit-' + generation), os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, 'w') as output:
        json.dump(record, output)


def status(generation):
    tmpfs()
    boot = BOOT.read_text().strip()
    path = RUNTIME / ('exit-' + generation)
    done = False
    if os.path.lexists(path):
        trusted(path, 0o600)
        record = json.loads(path.read_bytes())
        if record != {'generation': generation, 'boot_id': boot}:
            raise ValueError()
        done = stopped('homelab-runner-jit@' + generation + '.service', missing=True)
    return {'boot_id': boot, 'exited': done}


def launch(cfg, generation):
    if os.geteuid() != cfg['runner_uid']:
        raise ValueError()
    tmpfs()
    trusted(RUNTIME, 0o755, directory=True)
    fd = os.open(RUNTIME / ('config-' + generation), os.O_RDONLY | os.O_NOFOLLOW)
    with os.fdopen(fd, 'rb') as source:
        info = os.fstat(source.fileno())
        if (not stat.S_ISREG(info.st_mode) or info.st_uid != cfg['runner_uid']
                or stat.S_IMODE(info.st_mode) != 0o400 or info.st_nlink != 1):
            raise ValueError()
        encoded = source.read(LIMIT + 1)
    if not encoded or len(encoded) > LIMIT or not re.fullmatch(rb'[A-Za-z0-9+/=_-]+', encoded):
        raise ValueError()
    argv = [arg.replace('{jitconfig}', encoded.decode()) for arg in cfg['argv']]
    os.chdir(cfg['runner_dir'])
    # Unit stdout/stderr are null. The argv exposure and Listener's own disk
    # diagnostics remain explicit throwaway acceptance gates.
    os.execve(argv[0], argv, {**ENV, 'HOME': pwd.getpwnam('runner').pw_dir})


def main(argv=None):
    args = sys.argv[1:] if argv is None else argv
    os.umask(0o077)
    try:
        if len(args) != 2 or not re.fullmatch(r'[1-9][0-9]{0,15}', args[1]):
            raise ValueError()
        action, generation = args
        if action != 'launch' and os.geteuid() != 0:
            raise ValueError()
        if action == 'exited':
            exited(generation)
        elif action == 'status':
            print(json.dumps(status(generation)))
        else:
            cfg = configuration()
            if action == 'preflight':
                print(json.dumps(preflight(cfg, generation)))
            elif action == 'receive':
                receive(cfg, generation, sys.stdin.buffer)
            elif action == 'launch':
                launch(cfg, generation)
            else:
                raise ValueError()
        return 0
    except Exception:
        print('REFUSE: guest JIT check or operation failed', file=sys.stderr)
        return 1


if __name__ == '__main__':
    sys.exit(main())
