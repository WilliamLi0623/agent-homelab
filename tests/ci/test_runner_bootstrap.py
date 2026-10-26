"""Operator-only first release from the captured clean HELD baseline."""
import fcntl
import json
import os
import subprocess
import unittest
from unittest import mock

import test_runner_drain as drain
import test_runner_hardening as hardening


class Bootstrap(unittest.TestCase):
    only_fault = None  # Mutation runs select a single behavioral counterexample.
    def setUp(self):
        self.case = drain.DrainTimeline()
        self.case.setUp()
        self.addCleanup(self.case.doCleanups)
        self.host = self.case.case
        self.state = self.host.state
        self.guest = self.case.guest

    def command(self, mode='--bootstrap-release', snapshot='clean-synthetic'):
        return self.case.baseline_command(mode, snapshot)

    def prepare(self):
        result = self.command('--record-baseline')
        self.assertEqual(result.returncode, 0, result.stderr)
        receipt = self.state / 'baseline'
        self.assertTrue(receipt.is_file())
        self.assertEqual(receipt.stat().st_mode & 0o777, 0o600)
        self.assertFalse((self.guest / 'active').exists())
        return receipt.read_bytes()

    def calls(self):
        path = self.host.base / 'calls'
        return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []

    def refused(self, mode='--bootstrap-release', snapshot='clean-synthetic', no_calls=False):
        before = self.calls()
        result = self.command(mode, snapshot)
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        new = self.calls()[len(before):]
        self.assertEqual(self.host.mutations(new), [], 'refusal submitted a mutation')
        if no_calls: self.assertEqual(new, [])
        return result

    def test_missing_receipt_and_confirmation_never_release(self):
        self.refused()
        for args in (['--bootstrap-release'], ['--record-baseline'],
                     ['--bootstrap-release', '--confirm-reconciled'],
                     ['--bootstrap-release', '--confirm-baseline'],
                     ['--live', '--confirm-baseline', 'clean-synthetic']):
            result = subprocess.run(['bash', str(self.host.base / 'runner-reset.sh'), *args],
                                    env=dict(os.environ, RUNNER_CASE=str(self.host.base)),
                                    text=True, capture_output=True)
            self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.host.mutations(self.calls()), [])

    def test_receipt_immutable_and_used_once_even_after_reboot(self):
        receipt = self.prepare()
        self.refused('--record-baseline')
        self.assertEqual((self.state / 'baseline').read_bytes(), receipt)
        result = self.command()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue((self.state / 'bootstrap-used').is_file())
        self.assertEqual(len(list(self.state.glob('completed-*'))), 1)
        self.assertEqual(len(list(self.state.glob('release-*'))), 1)
        self.refused(no_calls=True)
        (self.guest / 'active').unlink()
        self.case.invoke('--boot')
        self.refused(no_calls=True)
        self.refused('--record-baseline', no_calls=True)
        self.assertEqual((self.state / 'baseline').read_bytes(), receipt)

    def test_pending_stuck_busy_and_prior_veto_refuse(self):
        self.prepare()
        for name in ('pending', 'stuck', 'dirty-busy', 'admission-veto'):
            if self.only_fault and name != self.only_fault: continue
            with self.subTest(record=name):
                path = self.state / name
                path.write_text('vmid=900001\nsnapshot=clean-synthetic\nhostname=example.invalid\n1\n'
                                if name in ('stuck', 'dirty-busy') else 'unreconciled synthetic evidence\n')
                path.chmod(0o600)
                self.refused(no_calls=True)
                self.refused('--record-baseline', no_calls=True)
                path.unlink()

    def test_host_lock_required(self):
        self.prepare()
        with (self.state / 'reset.lock').open('r+') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            self.refused(no_calls=True)

    def test_unavailable_guest_snapshot_and_malformed_proof_refuse(self):
        self.prepare()
        state = self.host.base / 'state'
        for value in ('stopped', 'unknown'):
            state.write_text(value)
            self.refused()
        state.unlink()
        pct = self.host.bin / 'pct'
        original = pct.read_text()
        for needle, replacement in (
                ("if command == 'config':", "if command == 'config':\n    if '--snapshot' in args: sys.exit(2)"),
                ("    if sub[0] == '/usr/bin/python3':", "    if sub[0] == '/usr/bin/python3':\n        if sub[4] == '--bootstrap-status': print('held:malformed'); sys.exit(0)")):
            pct.write_text(original.replace(needle, replacement))
            self.refused()
            pct.write_text(original)

    def test_snapshot_config_and_target_identity_bound(self):
        self.prepare()
        self.refused(snapshot='other-snapshot', no_calls=True)
        config = self.host.base / 'reset.conf'
        original = config.read_text()
        for old, new in (('900001', '101'), ('example.invalid', 'other.invalid'),
                         ('clean-synthetic', 'other-snapshot'), ('IDLE_SECONDS=1', 'IDLE_SECONDS=2'),
                         ('/opt/runner', '/opt/other'), ('runner-test.service', 'other.service')):
            with self.subTest(field=old):
                config.write_text(original.replace(old, new))
                self.refused()
                config.write_text(original)
        good = 'rootfs: synthetic:volume\nunprivileged: 1\nhostname: example.invalid\n'
        for side in ('current', 'snapshot'):
            path = self.host.base / (side + '-config')
            for text in (good + 'cores: 3\n', good + 'mp0: synthetic:other\n',
                         good.replace('synthetic:volume', 'synthetic:other'),
                         good.replace('unprivileged: 1', 'unprivileged: 0')):
                with self.subTest(side=side, text=text):
                    path.write_text(text)
                    self.refused()
                    path.unlink()

    def test_unsafe_or_changed_receipt_refused(self):
        original = self.prepare()
        receipt = self.state / 'baseline'
        for damage in ('changed', 'mode', 'symlink', 'missing'):
            with self.subTest(damage=damage):
                receipt.unlink()
                if damage == 'symlink': receipt.symlink_to(self.host.base / 'reset.conf')
                elif damage != 'missing':
                    receipt.write_bytes(original + (b'changed\n' if damage == 'changed' else b''))
                    receipt.chmod(0o644 if damage == 'mode' else 0o600)
                self.refused()
                receipt.unlink(missing_ok=True)
                receipt.write_bytes(original)
                receipt.chmod(0o600)

    def test_guest_preconditions_each_refuse(self):
        self.prepare()
        path = self.guest / 'unit-overrides'
        for fields in (dict(UnitFileState='enabled'), dict(UnitFileState='enabled-runtime'),
                       dict(ActiveState='active'), dict(ActiveState='failed'),
                       dict(Result='exit-code'), dict(Job='7'), dict(MainPID='5'),
                       dict(ControlPID='6'), dict(ControlGroup='/missing-synthetic')):
            if self.only_fault and fields != self.only_fault: continue
            with self.subTest(fields=fields):
                path.write_text(json.dumps(fields))
                self.refused()
                path.unlink()
        record_path = self.guest / 'state/admission.json'
        original = record_path.read_text()
        for update in (dict(phase='VETO'), dict(phase='RELEASED'), dict(stop='UNKNOWN'),
                       dict(job=1), dict(token='d' * 64)):
            if self.only_fault and update != self.only_fault: continue
            with self.subTest(update=update):
                record = json.loads(original)
                record.update(update)
                if update.get('stop') == 'UNKNOWN': record['stop_session'] = record['session']
                record_path.write_text(json.dumps(record))
                self.refused()
                record_path.write_text(original)
        for name in ('external-worker', 'witness-fault', 'runtime/admissible', 'state/revoke-request'):
            if self.only_fault and name != self.only_fault: continue
            with self.subTest(fault=name):
                path = self.guest / name
                path.write_text(json.dumps('d' * 64))
                path.chmod(0o600)
                self.refused()
                path.unlink()
        for count, workers in ((1, []), (1, ['301']), (2, []), (0, ['301'])):
            if self.only_fault and (count, workers) != self.only_fault: continue
            with self.subTest(count=count, workers=workers):
                self.case.sample(count, workers)
                self.refused()
        self.case.sample(0, [])
        if self.only_fault: return
        self.case.invoke('--boot')
        self.refused()  # Receipt cannot authorize a replacement boot session.

    def test_zero_witness_never_autobootstraps(self):
        self.prepare()
        for _ in range(3):
            self.case.invoke('--monitor')
            self.case.host()
        self.assertEqual(self.host.mutations(self.calls()), [])
        self.assertFalse((self.state / 'bootstrap-used').exists())
        self.assertFalse((self.guest / 'active').exists())

    def test_generation_coherence_and_probe_uncertainty(self):
        self.prepare()
        witness = self.guest / 'witness'
        original = witness.read_text()
        # Either side of the guest's generation comparison can change.
        for needle, replacement in (("print(sample['generation'])", "print('2')"),
                                    ("print(json.dumps(sample))", "sample['generation'] = '2'; print(json.dumps(sample))")):
            with self.subTest(needle=needle):
                witness.write_text(original.replace(needle, replacement))
                self.refused()
                witness.write_text(original)
        pct = self.host.bin / 'pct'
        original = pct.read_text()
        needle = "    if sub[:3] == ['/bin/bash', '-p', '-c']:"
        for response in ("sys.exit(2)", "print('unknown'); sys.exit(0)"):
            pct.write_text(original.replace(needle, needle + '\n        ' + response))
            self.refused()
            pct.write_text(original)

    def test_configuration_and_generation_change_before_consumption(self):
        self.prepare()
        pct = self.host.bin / 'pct'
        original = pct.read_text()
        for fault in ('configuration', 'generation'):
            if self.only_fault and fault != self.only_fault: continue
            with self.subTest(fault=fault):
                marker = self.host.base / 'bootstrap-checks'
                if fault == 'configuration':
                    needle = "if command == 'config':"
                    injection = """
    if '--snapshot' not in args:
        marker = base / 'bootstrap-checks'
        if marker.exists():
            print('rootfs: synthetic:volume\\nunprivileged: 1\\nhostname: example.invalid\\ncores: 3')
            sys.exit(0)
        marker.touch()
"""
                else:
                    needle = "    if sub[0] == '/usr/bin/python3':"
                    injection = """
        if sub[4] == '--bootstrap-status':
            marker = base / 'bootstrap-checks'
            if marker.exists():
                sample = json.loads((guest / 'sample').read_text())
                sample['generation'] = '2'
                (guest / 'sample').write_text(json.dumps(sample))
            marker.touch()
"""
                pct.write_text(original.replace(needle, needle + '\n' + injection))
                self.refused()
                self.assertFalse((self.state / 'bootstrap-used').exists(), 'consumed changed evidence')
                marker.unlink(missing_ok=True)
                pct.write_text(original)
                self.case.sample(0, [])

    def test_single_submission_receipts_intent_and_readback_order(self):
        self.prepare()
        result = self.command()
        self.assertEqual(result.returncode, 0, result.stderr)
        calls = self.calls()
        mutations = self.host.mutations(calls)
        self.assertEqual(len(mutations), 2)
        self.assertIn('--release', mutations[0])
        self.assertEqual(mutations[1][3:5], ['systemctl', 'start'])
        delivery = calls.index(mutations[0])
        start = calls.index(mutations[1])
        self.assertTrue(any('--status' in call for call in calls[delivery + 1:start]))
        self.assertTrue(any(call[3:5] == ['systemctl', 'is-active'] for call in calls[start + 1:]))
        completed, = self.state.glob('completed-*')
        released, = self.state.glob('release-*')
        self.assertEqual(completed.read_bytes(), released.read_bytes())
        events = (self.host.base / 'events').read_text().splitlines()
        release_intents = [i for i, line in enumerate(events) if line.startswith('journal ') and 'intent=release' in line]
        start_intents = [i for i, line in enumerate(events) if line.startswith('journal ') and 'intent=start-runner' in line]
        self.assertEqual(len(release_intents), 1, 'release has no unique durable intent')
        self.assertEqual(len(start_intents), 1, 'start has no unique durable intent')
        release_intent, start_intent = release_intents[0], start_intents[0]
        release_call = next(i for i, line in enumerate(events) if line.startswith('pct ') and '"--release"' in line)
        start_call = next(i for i, line in enumerate(events) if line.startswith('pct ') and '"systemctl", "start"' in line)
        self.assertLess(release_intent, release_call)
        self.assertLess(release_call, start_intent)
        self.assertLess(start_intent, start_call)
        # Exact order of the durable receipt and claim publications is observed
        # at the filesystem boundary; fake sync records intent, not power loss.
        syncs = [line for line in events[:release_intent] if line.startswith('sync ')]
        self.assertTrue(any('.baseline.' in line for line in syncs))
        self.assertIn('sync -f ' + str(completed), syncs)
        self.assertIn('sync -f ' + str(released), syncs)
        self.assertFalse((self.state / 'pending').exists())

    def test_claim_durability_failure_never_submits(self):
        self.prepare()
        sync = self.host.bin / 'sync'
        sync.write_text('#!/bin/bash\n[[ ! -e "$RUNNER_CASE/state-dir/bootstrap-used" ]]\n')
        self.refused()
        self.assertTrue((self.state / 'bootstrap-used').is_file())
        self.assertTrue(list(self.state.glob('.baseline.*')), 'removed temporary before publication was durable')
        self.refused(no_calls=True)

    def test_crash_after_consumption_never_renews_bootstrap(self):
        self.prepare()
        helper = self.host.base / 'host-admission.sh'
        helper.write_text(helper.read_text().replace('    intent bootstrap-release', '    exit 72\n    intent bootstrap-release'))
        result = self.command()
        self.assertEqual(result.returncode, 72)
        self.assertTrue((self.state / 'bootstrap-used').is_file())
        self.assertFalse((self.state / 'pending').exists())
        self.assertEqual(self.host.mutations(self.calls()), [])
        self.refused(no_calls=True)

    def test_release_readback_mismatch_never_starts(self):
        self.prepare()
        pct = self.host.bin / 'pct'
        needle = "    if sub[0] == '/usr/bin/python3':"
        pct.write_text(pct.read_text().replace(needle, needle + "\n        if sub[4] == '--status': print('released:wrong-binding'); sys.exit(0)"))
        result = self.command()
        self.assertNotEqual(result.returncode, 0)
        self.assertTrue((self.state / 'pending').is_file())
        self.assertFalse((self.guest / 'active').exists())
        self.assertFalse(any(c[3:5] == ['systemctl', 'start'] for c in self.calls()))
        self.refused(no_calls=True)

    def test_unknown_release_and_start_never_resubmitted(self):
        # Each failure is a completed platform mutation whose reply is lost.
        for action in ('release', 'start'):
            with self.subTest(action=action):
                fixture = Bootstrap()
                fixture.setUp()
                try:
                    fixture.prepare()
                    pct = fixture.host.bin / 'pct'
                    text = pct.read_text()
                    needle = ("sys.exit(subprocess.run(['/usr/bin/python3', '-I', '-S', "
                              + repr(str(fixture.case.gate)) + ", *sub[4:]]).returncode)" if action == 'release' else
                              "sys.exit(subprocess.run([" + repr(str(fixture.case.ctl)) + ", *sub[1:]]).returncode)")
                    self.assertIn(needle, text)
                    command = needle[len('sys.exit('):-1]
                    condition = "sub[4] == '--release'" if action == 'release' else "sub[1] == 'start'"
                    pct.write_text(text.replace(needle, f"rc = {command}\n        sys.exit(124 if {condition} else rc)"))
                    result = fixture.command()
                    self.assertNotEqual(result.returncode, 0)
                    pending = (fixture.state / 'pending').read_text()
                    self.assertIn('step=' + ('release' if action == 'release' else 'start-runner'), pending)
                    self.assertEqual((fixture.guest / 'active').exists(), action == 'start')
                    before = fixture.calls()
                    fixture.refused(no_calls=True)
                    retry, calls = fixture.host.run_case()
                    self.assertNotEqual(retry.returncode, 0)
                    self.assertEqual(calls, before)
                    # Explicit reconciliation clears the latch only; it cannot
                    # renew the consumed bootstrap or resubmit either action.
                    result, _ = fixture.host.run_case(mode='--clear-pending', confirmation='--confirm-reconciled')
                    self.assertEqual(result.returncode, 0, result.stderr)
                    fixture.refused(no_calls=True)
                    self.assertEqual(len(list(fixture.state.glob('release-*'))), 1)
                finally:
                    fixture.doCleanups()


BOOTSTRAP_MUTANTS = [
    ('missing-receipt', 'host-admission.sh',
     '    [[ $(cat -- "$STATE_DIR/baseline") == "$receipt" ]]', '    [[ true ]]',
     'test_unsafe_or_changed_receipt_refused', None),
    ('reused-authority', 'host-admission.sh', ' "$STATE_DIR/bootstrap-used" "$STATE_DIR"/completed-* "$STATE_DIR"/release-*;', ';',
     'test_receipt_immutable_and_used_once_even_after_reboot', None),
    ('busy-ignored', 'host-admission.sh', ' "$STATE_DIR/dirty-busy"', '',
     'test_pending_stuck_busy_and_prior_veto_refuse', 'dirty-busy'),
    ('host-lock', 'runner-reset.sh', "flock -n 9 || die 'another reset is running'", ':',
     'test_host_lock_required', None),
    ('snapshot-confirmation', 'host-admission.sh', '[[ $1 == "$SNAPSHOT" ]]', '[[ true ]]',
     'test_snapshot_config_and_target_identity_bound', None),
    ('veto-bootstrap', 'admission.py', "data['phase'] != 'HELD' or data['token'] or data['job'] or", "data['token'] or data['job'] or",
     'test_guest_preconditions_each_refuse', dict(phase='VETO')),
    ('unknown-bootstrap', 'admission.py', "data['stop'] == 'UNKNOWN' or revocation_pending(data)", 'revocation_pending(data)',
     'test_guest_preconditions_each_refuse', dict(stop='UNKNOWN')),
    ('revoked-bootstrap', 'admission.py', "data['stop'] == 'UNKNOWN' or revocation_pending(data)", "data['stop'] == 'UNKNOWN'",
     'test_guest_preconditions_each_refuse', 'state/revoke-request'),
    ('marker-bootstrap', 'admission.py', 'if marker.exists() or marker.is_symlink():\n        raise ValueError(\'bootstrap marker must be absent\')',
     'if False:\n        raise ValueError(\'bootstrap marker must be absent\')',
     'test_guest_preconditions_each_refuse', 'runtime/admissible'),
    ('enabled-bootstrap', 'admission.py', "return (fields['UnitFileState'] == 'disabled' and", 'return (True and',
     'test_guest_preconditions_each_refuse', dict(UnitFileState='enabled')),
    ('coherence-bootstrap', 'admission.py', 'sample != dict(generation=generation, count=0, workers=[])', 'False',
     'test_generation_coherence_and_probe_uncertainty', None),
    ('config-revalidation', 'host-admission.sh', '[[ $checked == "$identity" ]]', '[[ true ]]',
     'test_configuration_and_generation_change_before_consumption', 'configuration'),
    ('generation-revalidation', 'host-admission.sh', '[[ $checked == "$result" ]]', '[[ true ]]',
     'test_configuration_and_generation_change_before_consumption', 'generation'),
    ('claim-sync', 'host-admission.sh', '    sync -f "$STATE_DIR" || exit 1\n    rm -- "$temporary"', '    :\n    rm -- "$temporary"',
     'test_claim_durability_failure_never_submits', None),
    ('release-readback', 'host-admission.sh', '[[ $result == "released:$session:$token:$generation" ]]', '[[ true ]]',
     'test_release_readback_mismatch_never_starts', None),
    ('bootstrap-intent', 'host-admission.sh', '    intent release', '    :',
     'test_single_submission_receipts_intent_and_readback_order', None),
]


class BootstrapMutations(unittest.TestCase):
    def test_bootstrap_guards(self):
        for name, source, needle, replacement, method, fault in BOOTSTRAP_MUTANTS:
            with self.subTest(mutant=name):
                original = hardening.source_text(source)
                self.assertEqual(original.count(needle), 1)
                changed = original.replace(needle, replacement)
                if source.endswith('.py'): compile(changed, source, 'exec')
                else:
                    syntax = subprocess.run(['bash', '-n'], input=changed, text=True, capture_output=True)
                    self.assertEqual(syntax.returncode, 0, syntax.stderr)
                outcome = unittest.TestResult()
                outcome.failfast = True
                case = Bootstrap(method)
                case.only_fault = fault
                with mock.patch.dict(hardening.SOURCE_CACHE, {source: changed}): case.run(outcome)
                self.assertEqual(outcome.errors, [], 'harness errors do not kill mutants')
                self.assertTrue(outcome.failures, 'surviving bootstrap mutant')
        print(f'Bootstrap mutants: {len(BOOTSTRAP_MUTANTS)} exercised', flush=True)


if __name__ == '__main__':
    unittest.main()
