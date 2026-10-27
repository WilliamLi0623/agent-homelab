#!/usr/bin/env python3
"""Opt-in Linux benchmark; intentionally NOT a test discovered by CI.

Supply the baseline worker_identity.py and job-witness.sh as --before-identity
and --before-witness. Uses real /proc, private synthetic runner configuration,
3000 owned sleepers, and a bounded fork/exec storm. No service/config deployment.
Run serially, without test gates or other benchmark loads. JSON records source
hashes, scan quantiles (including failures), error branches and idle CPU percent
of one core. The idle witness executes the shipped daemon body with real clocks
and state writes; only config/ownership and systemd notifications are fixtures.
"""
import argparse
from collections import Counter
import hashlib
import importlib.util
import json
import math
import multiprocessing
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import traceback

import test_runner_hardening as hardening


def emit(**data):
    print(json.dumps(data, sort_keys=True), flush=True)


def quantiles(values):
    ordered = sorted(values)
    return {f'p{percent}': round(ordered[max(0, math.ceil(len(ordered) * percent / 100) - 1)], 3)
            for percent in (50, 90, 99)} if ordered else {}


def stop_children(children):
    for child in children:
        if child.poll() is None:
            child.terminate()
    for child in children:
        try:
            child.wait(timeout=5)
        except subprocess.TimeoutExpired:
            child.kill()
            child.wait()


def spawn_sleep(seconds):
    return subprocess.Popen(['/usr/bin/sleep', str(seconds)], stdin=subprocess.DEVNULL,
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def storm(stop, width, result):
    children = []
    spawned = 0
    failure = None
    try:
        while not stop.is_set():
            for index in range(width):
                if stop.is_set():
                    break
                if index == len(children):
                    children.append(spawn_sleep('.003'))
                    spawned += 1
                elif children[index].poll() is not None:
                    children[index] = spawn_sleep('.003')
                    spawned += 1
    except OSError as error:
        failure = f'{type(error).__name__}: errno={error.errno}'
    finally:
        stop_children(children)
        result.send(dict(spawned=spawned, failure=failure))
        result.close()


def fixture(base, source):
    base.mkdir()
    hardening.SOURCE_CACHE['worker_identity.py'] = source
    helper, _ = hardening.identity_fixture(base)
    spec = importlib.util.spec_from_file_location('benchmark_identity', helper)
    module = importlib.util.module_from_spec(spec)
    # Compile explicitly so repeated measurements never reuse stale bytecode.
    exec(compile(helper.read_text(), str(helper), 'exec'), module.__dict__)
    return helper, module


def scans(modules, count=None, seconds=None):
    observations = {name: dict(wall=[], cpu=[], pids=[], errors=Counter()) for name in modules}
    deadline = time.monotonic() + seconds if seconds is not None else None
    rounds = 0
    while (rounds < count if count is not None else time.monotonic() < deadline):
        # Alternate order to reduce order/temperature bias under churn.
        names = list(modules) if rounds % 2 == 0 else list(reversed(modules))
        for name in names:
            record = observations[name]
            record['pids'].append(sum(item.isdecimal() for item in os.listdir('/proc')))
            start, cpu = time.perf_counter_ns(), time.process_time_ns()
            try:
                if modules[name].workers():
                    raise RuntimeError('unexpected authenticated Worker in benchmark namespace')
            except (OSError, ValueError, IndexError) as error:
                frame = traceback.extract_tb(error.__traceback__)[-1]
                key = f'{type(error).__name__}: {error} [{frame.name}:{frame.lineno}]'
                record['errors'][key] += 1
            record['wall'].append((time.perf_counter_ns() - start) / 1e6)
            record['cpu'].append((time.process_time_ns() - cpu) / 1e6)
        rounds += 1
    return {name: dict(scans=len(data['wall']), scan_ms=quantiles(data['wall']),
                       cpu_ms=quantiles(data['cpu']), errors=dict(data['errors']),
                       pids_min=min(data['pids']), pids_max=max(data['pids']))
            for name, data in observations.items()}


def idle_witness(base, helper, source, seconds):
    state = base / 'state'
    state.mkdir(mode=0o700)
    for name, value in (('jobs-seen', '0\n'), ('generation', '0\n'),
                        ('clean-baseline', 'clean-synthetic\n0\n')):
        path = state / name
        path.write_text(value)
        path.chmod(0o600)
    body = source.split("<<'PYTHON'\n", 1)[1].rsplit('\nPYTHON', 1)[0]
    body = body.replace('/usr/local/lib/homelab-runner/worker_identity.py', str(helper))
    body = body.replace('(0, 0)', '(os.getuid(), os.getgid())')
    instrumentation = f'''
_bench_wall = _bench_cpu = None
_bench_scans = 0
def notify(message):
    global _bench_wall, _bench_cpu, _bench_scans, stopping
    if message == 'READY=1':
        _bench_wall, _bench_cpu = time.monotonic(), time.process_time()
    elif message == 'WATCHDOG=1':
        _bench_scans += 1
        if time.monotonic() - _bench_wall >= {seconds!r}:
            stopping = True
'''
    body = body.replace('try:\n    baseline_mode', instrumentation + '\ntry:\n    baseline_mode')
    body += '''
wall, cpu = time.monotonic() - _bench_wall, time.process_time() - _bench_cpu
print(json.dumps(dict(wall_seconds=wall, cpu_seconds=cpu, cpu_percent_one_core=100*cpu/wall,
                      scans=_bench_scans, gap=(state / 'gap').exists())))
'''
    script = base / 'witness.py'
    script.write_text(body)
    run = subprocess.run([sys.executable, '-I', '-S', str(script), str(state)],
                         capture_output=True, text=True, timeout=seconds + 30)
    if run.returncode:
        return dict(exit_code=run.returncode, stderr=run.stderr)
    return dict(exit_code=0, **json.loads(run.stdout))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--before-identity', type=Path, required=True)
    parser.add_argument('--before-witness', type=Path, required=True)
    parser.add_argument('--sleepers', type=int, default=3000)
    parser.add_argument('--scans', type=int, default=100)
    parser.add_argument('--storm-width', type=int, default=300)
    parser.add_argument('--storm-seconds', type=float, default=20)
    parser.add_argument('--idle-seconds', type=float, default=10)
    args = parser.parse_args()
    if min(args.sleepers, args.scans, args.storm_width, args.storm_seconds, args.idle_seconds) <= 0:
        parser.error('all sizes and durations must be positive')
    identities = dict(before=args.before_identity.read_text(),
                      after=(hardening.DEPLOY / 'worker_identity.py').read_text())
    witnesses = dict(before=args.before_witness.read_text(),
                     after=(hardening.DEPLOY / 'job-witness.sh').read_text())
    emit(phase='environment', python=sys.version.split()[0], cpus=os.cpu_count(),
         sources={name: dict(identity_sha256=hashlib.sha256(identities[name].encode()).hexdigest(),
                             witness_sha256=hashlib.sha256(witnesses[name].encode()).hexdigest())
                  for name in identities},
         scope='full visible /proc; synthetic config trust; no systemd notification transport')
    with tempfile.TemporaryDirectory(prefix='runner-scan-') as temporary:
        root = Path(temporary)
        fixtures = {name: fixture(root / name, source) for name, source in identities.items()}
        modules = {name: item[1] for name, item in fixtures.items()}
        emit(phase='idle_scans', results=scans(modules, count=args.scans))
        for name, (helper, _) in fixtures.items():
            emit(phase='idle_witness', version=name,
                 result=idle_witness(root / name, helper, witnesses[name], args.idle_seconds))
        children = []
        try:
            for _ in range(args.sleepers):
                children.append(spawn_sleep(600))
            # Confirm every child has exec'd sleep before the steady measurement.
            deadline = time.monotonic() + 10
            for child in children:
                while os.readlink(f'/proc/{child.pid}/exe') != os.path.realpath('/usr/bin/sleep'):
                    if time.monotonic() > deadline:
                        raise RuntimeError('sleeper exec did not finish')
                    time.sleep(.001)
            emit(phase='sleepers', requested=args.sleepers, started=len(children),
                 results=scans(modules, count=args.scans))
        except OSError as error:
            emit(phase='sleepers_unavailable', requested=args.sleepers, started=len(children),
                 error=f'{type(error).__name__}: errno={error.errno}')
            return 1
        finally:
            stop_children(children)
        context = multiprocessing.get_context('spawn')
        stop = context.Event()
        reader, writer = context.Pipe(duplex=False)
        churn = context.Process(target=storm, args=(stop, args.storm_width, writer))
        churn.start()
        writer.close()
        try:
            time.sleep(.25)
            emit(phase='fork_storm', width=args.storm_width,
                 results=scans(modules, seconds=args.storm_seconds))
        finally:
            stop.set()
            churn.join(timeout=20)
            if churn.is_alive():
                raise RuntimeError('storm did not stop; inspect owned benchmark process')
            emit(phase='storm_cleanup', exit_code=churn.exitcode,
                 result=reader.recv() if reader.poll() else None)
            reader.close()
    return 0


if __name__ == '__main__':
    sys.exit(main())
