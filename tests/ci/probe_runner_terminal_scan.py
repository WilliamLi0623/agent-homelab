#!/usr/bin/env python3
"""Opt-in, Linux-only real-procfs singleton probe; never discovered as a CI test.

A private parent retains its own exited children until both scanners finish.
No privileges, service changes, real runner configuration or credentials needed.
All children are reaped in finally, including after a partial fork failure.
This measures hundreds of steady zombies, not the fork-chain workload or a
5,000-entry live acceptance run. Run without concurrent test/benchmark loads.
"""
import argparse
import errno
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import statistics
import sys
import time


def load(path, name):
    source = path.read_bytes()
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    exec(compile(source, str(path), 'exec'), module.__dict__)
    module.identity = lambda *args, **kwargs: (
        '/nonexistent/Runner.Worker', '/nonexistent/Runner.Listener')
    return module, hashlib.sha256(source).hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--before', type=Path, required=True)
    parser.add_argument('--after', type=Path, default=Path(__file__).resolve().parents[2] /
                        'deploy/runner/worker_identity.py')
    parser.add_argument('--children', type=int, default=300)
    parser.add_argument('--scans', type=int, default=10)
    args = parser.parse_args()
    if sys.platform != 'linux' or not 1 <= args.children <= 5000 or args.scans < 3:
        parser.error('requires Linux, 1..5000 children and at least 3 scans')
    modules = {name: load(path, name) for name, path in
               (('before', args.before), ('after', args.after))}
    samples = {name: [] for name in modules}
    errors = []
    children = []
    reaped = 0
    gate_read, gate_write = os.pipe()
    stat_fd = None
    descriptor_checks = {}
    try:
        for _ in range(args.children):
            pid = os.fork()
            if pid == 0:
                os.close(gate_write)
                os.read(gate_read, 1)
                os._exit(0)
            children.append(pid)
        stat_fd = os.open(f'/proc/{children[0]}/stat', os.O_RDONLY | os.O_CLOEXEC)
        live = os.pread(stat_fd, 4096, 0).rpartition(b')')[2].split()
        os.close(gate_write)
        gate_write = None
        for pid in children:
            # Observe exit without consuming the zombie. Each child is also
            # checked against real stat, not a synthetic fixture or comm.
            os.waitid(os.P_PID, pid, os.WEXITED | os.WNOWAIT)
        dead = os.pread(stat_fd, 4096, 0).rpartition(b')')[2].split()
        descriptor_checks['fresh_state_at_offset_zero'] = (
            live[0] not in (b'Z', b'X') and dead[0] == b'Z' and dead[17] == b'1' and
            (live[1], live[19]) == (dead[1], dead[19]))
        for _ in range(args.scans):
            for pid in children:
                fields = Path(f'/proc/{pid}/stat').read_bytes().rpartition(b')')[2].split()
                if fields[0] != b'Z' or fields[17] != b'1' or int(fields[1]) != os.getpid():
                    raise ValueError('owned load is not stable singleton zombies')
            for name in (('before', 'after') if _ % 2 == 0 else ('after', 'before')):
                start = time.perf_counter_ns()
                try:
                    if modules[name][0].workers():
                        raise ValueError('unexpected Worker with dummy identity')
                except (OSError, ValueError) as error:
                    errors.append(dict(scanner=name, error=type(error).__name__,
                                       errno=getattr(error, 'errno', None)))
                samples[name].append((time.perf_counter_ns() - start) / 1e9)
    except (OSError, ValueError) as error:
        errors.append(dict(phase='load', error=type(error).__name__, errno=getattr(error, 'errno', None)))
    finally:
        if gate_write is not None:
            os.close(gate_write)
        os.close(gate_read)
        for pid in children:
            os.waitpid(pid, 0)
            reaped += 1
        if stat_fd is not None:
            try:
                os.pread(stat_fd, 4096, 0)
                descriptor_checks['reaped_inode_refuses_read'] = False
            except ProcessLookupError as error:
                descriptor_checks['reaped_inode_refuses_read'] = error.errno == errno.ESRCH
            finally:
                os.close(stat_fd)
    result = dict(children=len(children), reaped=reaped, errors=errors,
                  python=sys.version.split()[0], platform=sys.platform,
                  source_sha256={name: value[1] for name, value in modules.items()},
                  scope='full visible /proc; dummy identity; own steady zombies; no deployment')
    result['descriptor_checks'] = descriptor_checks
    result['scanners'] = {
        name: dict(seconds=values, median_ms=statistics.median(values) * 1000,
                   median_us_per_child=statistics.median(values) * 1e6 / len(children))
        for name, values in samples.items() if values}
    result['complete'] = (not errors and len(children) == reaped == args.children and
                          len(descriptor_checks) == 2 and all(descriptor_checks.values()) and
                          all(len(values) == args.scans for values in samples.values()))
    print(json.dumps(result, indent=2))
    return 0 if result['complete'] else 1


if __name__ == '__main__':
    sys.exit(main())
