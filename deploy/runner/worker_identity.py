#!/usr/bin/python3
"""Guest-root Worker identity, shared by witness and reset probe.

Configuration is protected; runner binaries may remain job-writable for upstream
self-update. This is executable path/parent identity, NOT binary attestation.
"""
import errno
import locale
import os
from pathlib import Path
import re
import stat
import sys
import time

CONFIG = Path('/etc/homelab-runner/identity.conf')
PROC = Path('/proc')
# A witness imports this module once. Keep its first validated layout across
# scans AND whole-scan retries; only a new observer may establish a new pin.
_pinned_identity = None
_identity_invalid = False


class IdentityChanged(ValueError):
    """Terminal uncertainty for this observer, even if the old layout returns."""


def protected_config(path):
    for item in (path, *path.parents):
        info = item.lstat()
        if (stat.S_ISLNK(info.st_mode) or info.st_uid != 0 or
                info.st_mode & 0o022):
            raise ValueError('identity config must have protected root-owned ancestry')
    info = path.stat()
    if not stat.S_ISREG(info.st_mode) or stat.S_IMODE(info.st_mode) != 0o600:
        raise ValueError('identity config must be a root-only regular file')


def runner_root(root):
    if not root.is_absolute() or '..' in root.parts:
        raise ValueError('invalid runner directory')
    for ancestor in (root, *root.parents):
        if not stat.S_ISDIR(ancestor.lstat().st_mode):
            raise ValueError('runner directory ancestry must be real directories')
    return root.stat()


def layout_directory(root, name):
    if name not in ('bin', 'externals'):
        raise ValueError('invalid runner layout directory')
    directory = root / name
    if stat.S_ISLNK(directory.lstat().st_mode):
        target = os.readlink(directory)
        sibling = Path(target).name
        # Accept only a bare sibling name or its exact absolute spelling.
        # In particular, do not normalize away '..', '.', or nested aliases.
        if (target not in (sibling, str(root / sibling)) or
                not re.fullmatch(re.escape(name) + r'\.[0-9]+(\.[0-9]+){1,3}', sibling)):
            raise ValueError('runner update link must name a versioned sibling')
        directory = root / sibling
    # lstat refuses a chain even if realpath would reach a valid directory.
    if not stat.S_ISDIR(directory.lstat().st_mode):
        raise ValueError('runner layout target must be a real directory')
    return directory


def canonical_binary(path, owner):
    root = path.parent.parent
    runner_root(root)
    directory = layout_directory(root, path.parent.name)
    # Resolve without fork/exec; no alias is permitted on the executable leaf.
    resolved = os.path.realpath(path, strict=True)
    info = Path(resolved).lstat()
    if (resolved != str(directory / path.name) or
            not stat.S_ISREG(info.st_mode) or not os.access(resolved, os.X_OK) or
            info.st_uid not in (0, owner) or info.st_mode & 0o022):
        raise ValueError('runner executable must be a canonical executable regular file')
    return resolved


def runner_uid(value):
    # A configured, non-root service account; never infer authority from an
    # installation directory's owner. Reject Linux's invalid UID sentinel.
    if not re.fullmatch(r'[1-9][0-9]{0,9}', value) or int(value) >= 4294967295:
        raise ValueError('invalid runner UID')
    return int(value)


def resolve_identity(expected, expected_uid):
    protected_config(CONFIG)
    data = CONFIG.read_text()
    match = re.fullmatch(r'RUNNER_DIR=(/[a-zA-Z0-9_./-]+)\nRUNNER_UID=([^\n]+)\n', data)
    if not match:
        raise ValueError('invalid identity config')
    directory = match[1]
    if directory == '/' or directory.endswith('/') or any(p in ('', '.', '..') for p in directory[1:].split('/')):
        raise ValueError('invalid runner directory')
    if expected is not None and directory != expected:
        raise ValueError('host/guest runner directory mismatch')
    owner = runner_uid(match[2])
    if expected_uid is not None and owner != runner_uid(expected_uid):
        raise ValueError('host/guest runner UID mismatch')
    root = Path(directory)
    runner_root(root)
    externals = layout_directory(root, 'externals')
    worker = canonical_binary(root / 'bin/Runner.Worker', owner)
    listener = canonical_binary(root / 'bin/Runner.Listener', owner)
    paths = (root, Path(worker).parent, externals, Path(worker), Path(listener))
    # Paths detect version switches; inode/owner/mode detect replacement at an
    # unchanged name. This does not attest contents of a runner-writable inode.
    pin = [owner]
    for path in paths:
        info = path.lstat()
        pin.append((str(path), info.st_dev, info.st_ino, info.st_uid, info.st_mode))
    return worker, listener, pin


def identity(expected=None, expected_uid=None):
    global _pinned_identity, _identity_invalid
    if _identity_invalid:
        raise IdentityChanged('runner identity changed; reconcile before restarting observer')
    try:
        worker, listener, pin = resolve_identity(expected, expected_uid)
        if _pinned_identity is not None and pin != _pinned_identity:
            raise ValueError('runner identity pin mismatch')
    except (OSError, ValueError) as error:
        if _pinned_identity is not None:
            # Includes an invalid/disappearing layout after a successful pin.
            # Process-exit races happen outside identity() and remain retryable.
            _identity_invalid = True
            raise IdentityChanged('runner identity changed; reconcile before restarting observer') from error
        raise
    _pinned_identity = pin
    return worker, listener


def stat_text_parts(prefix, tail):
    # Only bytes inside the first '(' and last ')' are opaque. With no
    # closing delimiter, rpartition leaves the entire record in tail.
    header, opening, _ = prefix.partition(b'(')
    encoding = locale.getpreferredencoding(False)  # Path.read_text's default
    return (header + opening).decode(encoding), tail.decode(encoding)


def incarnation(entry):
    # comm may contain spaces and closing parentheses. Fields after the final
    # ')' start at state; PPID and starttime distinguish reparenting/PID reuse.
    record = (entry / 'stat').read_bytes()
    prefix, separator, tail = record.rpartition(b')')
    _, tail = stat_text_parts(prefix, tail)
    if not separator:
        raise IndexError('list index out of range')
    fields = tail.split()
    return fields[1], fields[19]


class ProcessChanged(ValueError):
    """An executable retry crossed a process incarnation; never authenticate it."""


class ExeReads:
    """Retry EACCES with one lazy deadline shared by every exe in a scan."""

    def __init__(self):
        self.deadline = None

    def read(self, link, before=None, *, resolve=False):
        try:
            return link.resolve(strict=True) if resolve else os.readlink(link)
        except PermissionError as error:
            if error.errno != errno.EACCES:
                raise
            # Attach helpers were unreadable for at least 0.6-1.0 ms. Allow
            # 5 ms pauses within 50 ms total, not a fresh budget per process.
            if self.deadline is None:
                self.deadline = time.monotonic() + 0.05
            entry = Path(link).parent
            if before is None:
                before = incarnation(entry)
            while True:
                remaining = self.deadline - time.monotonic()
                if remaining <= 0:
                    raise error
                time.sleep(min(0.005, remaining))
                if before != incarnation(entry):
                    raise ProcessChanged('process identity changed during exe retry')
                try:
                    value = link.resolve(strict=True) if resolve else os.readlink(link)
                except PermissionError as retry_error:
                    if retry_error.errno != errno.EACCES:
                        raise
                    error = retry_error
                    continue
                except (FileNotFoundError, ProcessLookupError):
                    # Missing exe still needs the caller's full exit proof.
                    if before != incarnation(entry):
                        raise ProcessChanged('process identity changed during exe retry')
                    raise
                if before != incarnation(entry):
                    raise ProcessChanged('process identity changed during exe retry')
                return value


def terminal_record(entry):
    # Validate the fields used as exit evidence, including the PID/TID. As with
    # incarnation(), comm can contain spaces and closing parentheses.
    prefix, separator, tail = (entry / 'stat').read_bytes().rpartition(b')')
    prefix, tail = stat_text_parts(prefix, tail)
    fields = tail.split()
    if (not separator or not prefix.startswith(entry.name + ' (') or
            len(fields) < 20 or len(fields[0]) != 1 or
            not re.fullmatch(r'[0-9]+', fields[1]) or
            not re.fullmatch(r'[0-9]+', fields[19])):
        raise ValueError('invalid terminal process record')
    return fields[0], fields[1], fields[19]


def singleton_record(pid_prefix, fd):
    """Sample a terminal, single-thread leader, or leave the full proof to run."""
    # One bounded binary read: no TextIO buffering/decoding, EOF read or task
    # directory lookup. comm is arbitrary bytes (including ')' and newlines).
    # Offset zero restarts the proc seq_file on each call; proc_single_show
    # looks up the task from the inode's struct pid again. Keeping this fd
    # also prevents a recycled numeric PID from changing the proc inode.
    data = os.pread(fd, 4096, 0)
    if len(data) == 4096 or not data.endswith(b'\n'):
        raise ValueError('incomplete terminal process record')
    end = data.rfind(b')')
    # Only fields through starttime are used. Limit splitting the ignored
    # suffix, and keep the validated pin as bytes across the two samples.
    fields = data[end + 1:].split(None, 20)
    if (end < 0 or not data.startswith(pid_prefix, 0, end) or
            len(fields) < 20 or len(fields[0]) != 1 or
            not fields[1].isdigit() or not fields[19].isdigit() or
            not fields[17].isdigit()):
        raise ValueError('invalid terminal process record')
    if fields[0] in (b'Z', b'X') and fields[17] == b'1':
        return fields[0], fields[1], fields[19]
    return None


def terminal_singleton(pid_prefix, leader, fd):
    """Corroborate singleton exit with a fresh state/count/incarnation read."""
    # fs/proc/array.c:do_task_stat samples state and signal->nr_threads;
    # kernel/exit.c releases mm before exit_notify sets EXIT_ZOMBIE, and
    # __exit_signal decrements nr_threads on release. A terminal sole task
    # cannot exec/clone. No task listings are needed for this kernel count.
    # BUT stat fields are not one atomic snapshot: fs/exec.c:de_thread can
    # replace a zombie leader, inheriting its PID AND starttime. Conservatively
    # corroborate state/count on a second lookup instead of relying on the
    # precise synchronization of the separate state/count/release paths. A
    # bare incarnation() cannot detect that replacement. PPID is no filter.
    current = singleton_record(pid_prefix, fd)
    if current is None or current[1] != leader[1] or current[2] != leader[2]:
        raise ValueError('terminal process identity changed during scan')
    if current != leader:
        raise FileNotFoundError('terminal singleton teardown during scan')
    return True


def terminal_group(entry, before, seen_tasks, exe_reads):
    """Return (executable, live task, task identity), or all None if exited."""
    # A missing exe alone is not exit proof: the main thread can be a zombie
    # while another thread still runs. Require the entire group to be terminal
    # in two complete task reads, or authenticate a live thread's executable.
    # Both paths are bracketed by the same leader and task incarnations.
    leader = terminal_record(entry)
    if leader[1:] != before:
        raise ValueError('terminal process identity changed during scan')
    if leader[0] not in ('Z', 'X'):
        raise FileNotFoundError('nonterminal process executable unavailable')

    def benign_teardown(records, previous):
        # snapshot() has checked every seen TID pin before reaching this test.
        # Neither shrinking evidence nor a Z/X transition proves group exit.
        return ((entry.name not in records or records[entry.name][1:] == before) and
                all(record[0] in ('Z', 'X') for record in records.values()) and
                (previous is None or
                 (records.keys() <= previous.keys() and
                  all(record[0] in ('Z', 'X') for record in previous.values()))))

    def pinned_terminal(current):
        return current[1:] == before and current[0] in ('Z', 'X')

    def snapshot(previous=None):
        tasks = list((entry / 'task').iterdir())
        if not tasks:
            # Proc can expose an empty task directory during final teardown.
            # This is incomplete evidence, not terminal proof. Use the existing
            # bounded per-entry retry with the original leader/seen-task pins;
            # only a vanished entry or a fresh complete group can settle it.
            raise FileNotFoundError('terminal task listing unavailable')
        if any(not re.fullmatch(r'[1-9][0-9]*', task.name) for task in tasks):
            raise ValueError('invalid terminal task listing')
        records = {task.name: terminal_record(task) for task in tasks}
        for tid, record in records.items():
            if tid in seen_tasks and seen_tasks[tid] != record[1:]:
                raise ValueError('thread identity changed during scan')
            seen_tasks[tid] = record[1:]
        if records.get(entry.name) != leader:
            # Reject known contradictory evidence before a fresh leader read:
            # its disappearance must not turn a refusal into a teardown retry.
            if benign_teardown(records, previous) and pinned_terminal(terminal_record(entry)):
                raise FileNotFoundError('terminal task leader teardown during scan')
            raise ValueError('terminal task leader missing or changed')
        return records

    first = snapshot()
    live = [tid for tid, record in first.items() if record[0] not in ('Z', 'X')]
    if live:
        for tid in live:
            thread = entry / 'task' / tid
            try:
                executable = exe_reads.read(thread / 'exe', first[tid][1:])
            except (FileNotFoundError, ProcessLookupError):
                # Another live thread may still expose the shared mm. If none
                # does, workers() re-snapshots within the shared exit budget.
                continue
            after = snapshot(first)
            if terminal_record(entry) != leader:
                raise ValueError('terminal process identity changed during scan')
            if first.keys() != after.keys() or after[tid][0] in ('Z', 'X'):
                raise FileNotFoundError('live task listing changed during scan')
            return executable, thread, first[tid][1:]
        raise FileNotFoundError('live thread executable unavailable')
    second = snapshot(first)
    if not benign_teardown(second, first):
        raise ValueError('terminal process group changed during scan')
    current = terminal_record(entry)
    if first != second or current != leader:
        if pinned_terminal(current):
            raise FileNotFoundError('terminal process group teardown during scan')
        raise ValueError('terminal process group changed during scan')
    return None, None, None


def workers(expected=None, proc=None, expected_uid=None):
    worker, listener = identity(expected, expected_uid)
    proc = PROC if proc is None else proc
    found = set()
    exit_deadline = None
    exe_reads = ExeReads()
    proc_prefix = str(proc) + '/'
    for name in os.listdir(proc):
        if not name.isdecimal():
            continue
        # Enumerate the whole directory, but allocate Path objects only for
        # authentication or the full group proof, not ordinary singletons.
        entry = proc_prefix + name
        record_fd = None
        try:
            # One kernel-link read is enough to ignore an unrelated executable;
            # do not open/parse stat for every build subprocess. This is only a
            # prefilter, never the executable used to authenticate a Worker.
            try:
                try:
                    candidate = exe_reads.read(entry + '/exe')
                except ProcessChanged:
                    # Only the unclassified prefilter may discard its old pin.
                    # A fresh, stable non-runner executable proves this entry
                    # unrelated; it never authenticates a Worker or its parent.
                    current = Path(entry)
                    fresh = incarnation(current)
                    candidate = os.readlink(current / 'exe')
                    if (fresh != incarnation(current) or
                            Path(candidate.removesuffix(' (deleted)')).name in
                            ('Runner.Worker', 'Runner.Listener')):
                        raise
            except (FileNotFoundError, ProcessLookupError):
                candidate = None  # Still requires a complete exit/group proof.
            if (candidate is not None and candidate.rsplit('/', 1)[-1]
                    not in ('Runner.Worker', 'Runner.Worker (deleted)')):
                continue
            # Bracket a NEW readlink with incarnation reads. Reusing the
            # prefilter result here could splice a prior PID's executable onto
            # a replacement process's PPID/starttime. Exec after an unrelated
            # sample is observed on the next scan, as with the old single read.
            singleton = None
            if candidate is None:
                record_fd = os.open(entry + '/stat', os.O_RDONLY | os.O_CLOEXEC)
                pid_prefix = name.encode('ascii') + b' ('
                singleton = singleton_record(pid_prefix, record_fd)
            if singleton is not None:
                before = None  # The original singleton sample holds the pin.
            else:
                entry = Path(entry)
                before = incarnation(entry)
            # /proc/PID/exe is a kernel link, not a comm supplied by job code.
            retried = False
            seen_tasks = None
            thread = thread_before = None
            while True:
                try:
                    # Attempt the singleton proof once. Incomplete evidence
                    # retries through terminal_group with this original pin,
                    # never a refreshed identity or a per-process budget.
                    sample, singleton = singleton, None
                    if sample is not None and exit_deadline is None:
                        exit_deadline = time.monotonic() + 0.5
                    if sample is not None and terminal_singleton(pid_prefix, sample, record_fd):
                        executable = None
                    else:
                        executable_link = entry / 'exe'
                        try:
                            executable = exe_reads.read(executable_link, before)
                        except (FileNotFoundError, ProcessLookupError):
                            if exit_deadline is None:
                                exit_deadline = time.monotonic() + 0.5
                            if seen_tasks is None:
                                seen_tasks = {}
                            executable, thread, thread_before = terminal_group(entry, before, seen_tasks, exe_reads)
                            if thread is not None:
                                executable_link = thread / 'exe'
                    if retried and before != incarnation(entry):
                        raise ValueError('process identity changed during scan')
                    if candidate is not None and executable != candidate:
                        raise ValueError('candidate executable changed during scan')
                    break
                except (FileNotFoundError, ProcessLookupError):
                    if sample is not None:
                        # Adapt the ORIGINAL pin to the full proof's text
                        # interface only on retry. Do not reread/refresh it.
                        entry = Path(entry)
                        before = tuple(value.decode('ascii') for value in sample[1:])
                    # A vanished process needs no further thread retries. Let
                    # the outer absence check confirm it without another wait.
                    os.stat(entry)
                    # Mid-exit processes can lose exe before becoming Z/X.
                    # Recheck read-only evidence, keeping the original identity
                    # and one budget for the whole scan, not one per process.
                    now = time.monotonic()
                    remaining = exit_deadline - now
                    if remaining <= 0:
                        raise
                    time.sleep(min(0.01, remaining))
                    retried = True
            if executable is None:
                continue
            if executable == worker + ' (deleted)':
                raise ValueError('running Worker executable was replaced; reconcile')
            if executable != worker:
                # An old version (or a same-named job alias) cannot prove idle
                # after the updater changes bin. comm alone remains irrelevant.
                if Path(executable.removesuffix(' (deleted)')).name == 'Runner.Worker':
                    raise ValueError('Worker executable is not the resolved runner identity')
                continue
            if str(exe_reads.read(executable_link, thread_before if thread is not None else before,
                                  resolve=True)) != worker:
                raise ValueError('Worker executable resolution changed')
            parent = proc / before[0]
            parent_before = incarnation(parent)
            parent_exe = exe_reads.read(parent / 'exe', parent_before)
            if parent_exe == listener + ' (deleted)':
                raise ValueError('running Listener executable was replaced; reconcile')
            if parent_exe != listener:
                # A matching Worker is still potentially active even without
                # authenticated lineage (including reparenting after exit).
                raise ValueError('Worker lineage unavailable; reconcile')
            if str(exe_reads.read(parent / 'exe', parent_before, resolve=True)) != listener:
                raise ValueError('Listener executable resolution changed')
            if before != incarnation(entry) or parent_before != incarnation(parent):
                raise ValueError('process identity changed during scan')
            if thread is not None and terminal_record(thread)[1:] != thread_before:
                raise ValueError('thread identity changed during authentication')
            found.add(entry.name)
        except (FileNotFoundError, ProcessLookupError):
            # ENOENT may belong to the PARENT or executable, not the Worker.
            # Only a fresh check that the process entry itself vanished proves
            # exit. A retained entry with incomplete records is uncertainty.
            # Do not use exists(): it can suppress permission/other errors.
            try:
                os.stat(entry)
            except (FileNotFoundError, ProcessLookupError):
                continue
            raise ValueError('process still present after incomplete scan; reconcile')
        finally:
            if record_fd is not None:
                os.close(record_fd)
    # Bracket even empty/terminal-only scans. Re-resolve the configured links;
    # validating the already-resolved files would miss an updater switch.
    identity(expected, expected_uid)
    return found


def report(expected_uid=None):
    worker, listener = identity(expected_uid=expected_uid)
    print('WARNING: executable path/parent identity is not binary integrity; runner self-update remains enabled', file=sys.stderr)
    for path in (Path(worker).parent.parent, Path(worker).parent, Path(worker), Path(listener)):
        info = path.stat()
        print(f'RUNNER INSTALL: {path} uid={info.st_uid} gid={info.st_gid} mode={stat.S_IMODE(info.st_mode):04o}', file=sys.stderr)
    print('WARNING: audit job-user access including ancestors, groups and ACLs; writable binaries/directories allow identity forgery and are OUT OF SCOPE', file=sys.stderr)


if __name__ == '__main__':
    try:
        if sys.argv[1:] == ['--report']:
            report()
        elif len(sys.argv) == 3 and sys.argv[1] == '--report':
            report(sys.argv[2])
        elif len(sys.argv) == 4 and sys.argv[1] == '--probe':
            # Reserve 10 for absence; Python startup/unhandled errors exit 1.
            sys.exit(0 if workers(sys.argv[2], expected_uid=sys.argv[3]) else 10)
        else:
            raise ValueError('usage: --report [RUNNER_UID] | --probe RUNNER_DIR RUNNER_UID')
    except (OSError, ValueError, IndexError) as error:
        print(f'{type(error).__name__}: {error}', file=sys.stderr, flush=True)
        print('REFUSE: Worker identity unavailable; inspect protected config and executables', file=sys.stderr)
        sys.exit(2)
