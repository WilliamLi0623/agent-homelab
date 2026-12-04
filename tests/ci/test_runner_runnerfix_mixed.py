"""Runner-audit fixes, slow composed checks (review RV-runnerfix, 2026-12-04).

Split from test_runner_runnerfix to keep each CI shard well inside its task
timeout. Fake PVE/systemd fixtures only; never contacts PVE or a guest.
"""
import json
import os
import re
import subprocess
import unittest

import test_runner_admission as admission
import test_runner_hardening as hardening
from runner_test_clock import script_clock, set_time
# Helpers only; importing no TestCase keeps discovery from running them twice.
from test_runner_runnerfix import BASE_COMMIT, FULL_RESET, HOST_FILES, HostCase


MIXED_CTL = """#!/usr/bin/python3
import json, pathlib, subprocess, sys
base = pathlib.Path(__file__).parent
args = sys.argv[1:]
with (base / 'calls').open('a') as log: log.write(json.dumps(args) + '\\n')
active = base / 'active'
if (base / 'show-fail').exists() and args[0] == 'show': sys.exit(1)
failed = (base / 'unit-failed').exists()
if args[0] == 'stop': active.unlink(missing_ok=True)
elif args[0] == 'show':
    state = 'active' if active.exists() else ('failed' if failed else 'inactive')
    fields = dict(ActiveState=state, Job='', MainPID='0', ControlPID='0', ControlGroup='',
                  UnitFileState='disabled', Result='exit-code' if failed and not active.exists() else 'success')
    if '--value' in args: print(state)
    else:
        for key, value in fields.items():
            if key in args: print(key + '=' + value)
elif args[0] == 'start':
    result = subprocess.run(['/usr/bin/python3', '-I', '-S', str(base / 'admission.py'), '--check'])
    if result.returncode: sys.exit(result.returncode)
    active.touch()
elif args[0] == 'is-active':
    state = 'active' if active.exists() else ('failed' if failed else 'inactive')
    if '--quiet' not in args: print(state)
    sys.exit(0 if active.exists() else 3)
else: sys.exit(99)
"""


class MixedGuest(unittest.TestCase):
    """Reviewer probe: these host files against the REAL guest admission.py,
    the 8a14cd6 one (baseline 17) and the current one (baseline 18)."""

    def build(self, guest_source):
        case = admission.new_reset_fixture(self.addCleanup)
        base = case.base
        g = base / 'guest'
        g.mkdir(mode=0o700)
        (g / 'state').mkdir(mode=0o700)
        (g / 'runtime').mkdir(mode=0o700)
        conf = g / 'admission.conf'
        conf.write_text('GUEST_SERVICE=runner-test.service\nSNAPSHOT=clean-synthetic\n')
        conf.chmod(0o600)
        gate = g / 'admission.py'
        witness = g / 'witness'
        witness.write_text('#!/bin/sh\n[ -f "' + str(base / 'restored') + '" ] || exit 2\n'
                           'if [ "$1" = --read-observation ]; then\n'
                           '  printf \'{"generation":"1","count":0,"workers":[]}\\n\'\n'
                           'else printf "1\\n"; fi\n')
        witness.chmod(0o755)
        ctl = g / 'systemctl'
        ctl.write_text(MIXED_CTL)
        ctl.chmod(0o755)
        edits = (
            ("STATE = Path('/var/lib/homelab-runner-admission')", f'STATE = Path({str(g / "state")!r})'),
            ("RUNTIME = Path('/run/homelab-runner-admission')", f'RUNTIME = Path({str(g / "runtime")!r})'),
            ("CONFIG = Path('/etc/homelab-runner/admission.conf')", f'CONFIG = Path({str(conf)!r})'),
            ("WITNESS = '/usr/local/lib/homelab-runner/job-witness.sh'", f'WITNESS = {str(witness)!r}'),
            ('ROOT_UID = ROOT_GID = 0', 'ROOT_UID, ROOT_GID = os.getuid(), os.getgid()'),
            ('*, boundary=None', f'*, boundary=Path({str(base)!r})'),
            ('if os.geteuid() != 0:', 'if False:'),
            ("['/usr/bin/systemctl', *args]", f'[{str(ctl)!r}, *args]'),
        )
        self.assertTrue(admission.rewrite_fixture(gate, *edits, source=guest_source))
        clock = g / 'clock'
        set_time(clock, 10_000_000_000)
        gate.write_text(script_clock(gate.read_text(), 'TOKEN = re.compile', clock, advance_retry='True'))
        pct = case.bin / 'pct'
        code = pct.read_text().replace("    if sub[0] == '/usr/bin/python3'", f'''    if sub[0] == '/usr/bin/python3':
        import subprocess, fcntl
        flag = base / ('lock-on' + sub[4])
        lockf = None
        if flag.exists():
            lockf = open({str(g / 'state' / 'lock')!r}, 'a'); fcntl.flock(lockf, fcntl.LOCK_EX)
        rc = subprocess.run(['/usr/bin/python3', '-I', '-S', {str(gate)!r}, *sub[4:]]).returncode
        if lockf: lockf.close()
        sys.exit(rc)
    if sub[:1] == ['systemctl'] and sub[-1] == 'runner-test.service':
        import subprocess
        sys.exit(subprocess.run([{str(ctl)!r}, *sub[1:]]).returncode)
    if sub[0] == '/usr/bin/python3' ''', 1)
        # A rollback restores the guest's systemd state as well.
        code = code.replace("    (base / 'restored').touch()\n",
                            "    (base / 'restored').touch()\n"
                            f"    pathlib.Path({str(g / 'unit-failed')!r}).unlink(missing_ok=True)\n", 1)
        code = code.replace("    (base / 'state').write_text('stopped' if scenario == 'start-stopped' else 'running')", f'''    (base / 'state').write_text('running')
    import subprocess
    sys.exit(subprocess.run(['/usr/bin/python3', '-I', '-S', {str(gate)!r}, '--boot']).returncode)''')
        pct.write_text(code)
        self.assertEqual(self.guest_rc(gate, '--boot'), 0)
        self.assertEqual(self.guest_rc(gate, '--monitor'), 0)
        return case, g, gate

    @staticmethod
    def guest_rc(gate, *args):
        return subprocess.run(['/usr/bin/python3', '-I', '-S', str(gate), *args], capture_output=True).returncode

    def tick(self, case, scenario=''):
        (case.base / 'calls').unlink(missing_ok=True)
        result = subprocess.run(['bash', str(case.base / 'runner-reset.sh'), '--live'],
                                env=dict(os.environ, RUNNER_CASE=str(case.base), RUNNER_SCENARIO=scenario),
                                capture_output=True, text=True, timeout=300)
        path = case.base / 'calls'
        calls = [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []
        return result, [c[0] for c in hardening.ResetBehavior.mutations(calls)], calls

    def record(self, g):
        return json.loads((g / 'state/admission.json').read_text())

    def sources(self):
        old = subprocess.run(['git', '-C', str(hardening.ROOT), 'show', f'{BASE_COMMIT}:deploy/runner/admission.py'],
                             capture_output=True, text=True)
        return [('new', hardening.source_text('admission.py'))] + (
            [('old', old.stdout)] if old.returncode == 0 else [])

    def test_persistent_veto_after_every_release_is_bounded(self):
        for label, source in self.sources():
            with self.subTest(guest=label):
                case, g, gate = self.build(source)
                result, mutations, _ = self.tick(case)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(self.record(g)['phase'], 'RELEASED')
                for n in (1, 2):
                    self.guest_rc(gate, '--hold')
                    result, mutations, _ = self.tick(case, 'clean')
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertIn('rollback', mutations)
                    self.assertEqual('ALERT' in result.stderr, n >= 2, result.stderr)
                self.guest_rc(gate, '--hold')
                result, mutations, _ = self.tick(case, 'clean')
                self.assertEqual((result.returncode, mutations), (1, []), result.stderr)
                self.assertIn('ALERT: clean-tick conversion 3 reaches limit 3', result.stderr)
                result, mutations, calls = self.tick(case, 'clean')
                self.assertEqual((result.returncode, calls), (1, []), result.stderr)

    def test_listener_exit_without_job(self):
        for label, source in self.sources():
            for unit in ('inactive', 'failed'):
                with self.subTest(guest=label, unit=unit):
                    case, g, gate = self.build(source)
                    result, mutations, _ = self.tick(case)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    (g / 'active').unlink()  # Listener exited by itself; count stays 0.
                    if unit == 'failed':
                        (g / 'unit-failed').touch()
                    result, mutations, _ = self.tick(case, 'clean')
                    if label == 'old' and unit == 'failed':
                        # Baseline 17 cannot prove it: --status fails, ALERT + refuse.
                        self.assertEqual((result.returncode, mutations), (1, []), result.stderr)
                        self.assertIn('ALERT: clean witness but admission state inconclusive', result.stderr)
                    else:
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertIn('rollback', mutations)
                        self.assertEqual(self.record(g)['phase'], 'RELEASED')

    def test_release_lock_contention_then_reset(self):
        for label, source in self.sources():
            with self.subTest(guest=label):
                case, g, gate = self.build(source)
                (case.base / 'lock-on--release').touch()
                result, mutations, _ = self.tick(case)
                (case.base / 'lock-on--release').unlink()
                self.assertEqual(result.returncode, 1)
                self.assertIn('release not submitted', result.stderr)
                result, mutations, _ = self.tick(case, 'clean')
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(self.record(g)['phase'], 'RELEASED')
                result, mutations, _ = self.tick(case, 'clean')
                self.assertEqual((result.returncode, mutations), (0, []), result.stderr)


def base_sources():
    sources = {}
    for name in HOST_FILES:
        result = subprocess.run(['git', '-C', str(hardening.ROOT), 'show', f'{BASE_COMMIT}:deploy/runner/{name}'],
                                capture_output=True, text=True)
        if result.returncode != 0:
            return None
        sources[name] = result.stdout
    return sources


class HostDifferential(unittest.TestCase):
    """Every path outside F1/F2 behaves exactly as at 8a14cd6.

    Each scenario runs two ticks, then one clean tick, against both sources.
    Compared: exit status, PVE/guest mutations, the refusal/mode lines and the
    durable host state. Only a clean tick after a host closure may differ,
    and only by taking the ordinary full reset. Read-only reads may be added.
    """

    SCENARIOS = ['', 'busy', 'worker-remains', 'late-worker', 'probe-error', 'probe-garbage',
                 'witness-gap', 'witness-garbage', 'dirty-error', 'baseline-mismatch', 'restored-dirty',
                 'stop-error', 'stop-timeout', 'still-active', 'service-error', 'shutdown-error',
                 'shutdown-timeout', 'shutdown-still-running', 'rollback-error', 'start-error',
                 'start-stopped', 'not-ready', 'release-error', 'status-error', 'missing-snapshot',
                 'wrong-host', 'initial-stopped', 'stuck-busy', 'clean']

    def view(self, host, result, calls):
        state = {}
        for path in sorted(host.state.iterdir()):
            if path.name in ('reset.lock', 'clean-conversions'):
                continue  # New host-only record (review B1), covered by ConversionBound.
            text = path.read_text()
            name = re.sub(r'[0-9a-f]{64}', '<token>', path.name)
            state[name] = re.sub(r'release=[0-9a-f]{64}', 'release=<token>', text)
        refusals = [line.split(' runner-reset vmid=900001 ', 1)[-1] for line in result.stderr.splitlines()
                    if 'REFUSE' in line or 'ALERT' in line or 'mode=' in line]
        mutations = [re.sub(r'[0-9a-f]{64}', '<token>', json.dumps(c))
                     for c in hardening.ResetBehavior.mutations(calls)]
        return result.returncode, mutations, refusals, state

    def run_sequence(self, sources, scenario, mode):
        host = HostCase(self, sources)
        views = []
        for tick in (scenario, scenario, 'clean'):
            result, calls, _ = host.tick(tick, mode)
            views.append(self.view(host, result, calls))
        return views

    def test_other_paths_unchanged_from_base(self):
        base = base_sources()
        if base is None:
            self.skipTest(f'{BASE_COMMIT} is not in this clone; differential needs the base blobs')
        candidate = {name: hardening.source_text(name) for name in HOST_FILES}
        self.assertNotEqual(base, candidate)
        from concurrent.futures import ThreadPoolExecutor
        jobs = [(scenario, mode) for scenario in self.SCENARIOS for mode in ('--live', '--dry-run')]
        # Independent private fixtures; subprocess-bound, so threads suffice.
        # One worker inside a CI shard (its single slot), four standalone.
        with ThreadPoolExecutor(max_workers=hardening.contract_pool_size(1)) as pool:
            expected = list(pool.map(lambda job: self.run_sequence(base, *job), jobs))
            actual = list(pool.map(lambda job: self.run_sequence(candidate, *job), jobs))
        changed = 0
        for (scenario, mode), want, got in zip(jobs, expected, actual):
            with self.subTest(scenario=scenario, mode=mode):
                # The scenario ticks themselves are identical.
                self.assertEqual(got[:2], want[:2])
                veto = want[1][3].get('admission-veto', '')
                if veto.endswith('stop=CLOSED\n') and want[2][:2] == (0, []) and mode == '--live':
                    # F1 exactly: the host closed the guest and the following
                    # clean tick was silent at the base. It must now take the
                    # ordinary full reset (no second hold) and complete it.
                    changed += 1
                    self.assertEqual(got[2][0], 0)
                    self.assertEqual([json.loads(c)[0] for c in got[2][1]], FULL_RESET[1:])
                    self.assertNotIn('admission-veto', got[2][3])
                    self.assertNotIn('pending', got[2][3])
                else:
                    # Including every clean tick after a completed reset.
                    self.assertEqual(got[2], want[2])
        self.assertGreater(changed, 0, 'differential no longer exercises the F1 path')


if __name__ == '__main__':
    unittest.main()
