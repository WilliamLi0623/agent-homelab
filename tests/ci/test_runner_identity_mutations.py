"""Executable identity/state mutations supplement all 64 adopted shell mappings."""
import multiprocessing
import subprocess
import unittest
from unittest import mock

import test_runner_hardening as hardening
import test_runner_identity as identity


# Each entry alters one safety decision and names a behavioral oracle. No source
# substring assertion or syntax/runtime error is accepted as a mutant kill.
IDENTITY_MUTANTS = [
    ('root-owner', 'info.st_uid != 0 or', '', 'ConfigTrust', 'test_original_config_trust_metadata'),
    ('ancestry', 'for item in (path, *path.parents):', 'for item in (path,):',
     'ConfigTrust', 'test_original_config_trust_metadata'),
    ('symlink', 'stat.S_ISLNK(info.st_mode) or ', '', 'ConfigTrust', 'test_original_config_trust_metadata'),
    ('writable', 'info.st_mode & 0o022', 'False', 'ConfigTrust', 'test_original_config_trust_metadata'),
    ('wrong-parent-absence', "raise ValueError('Worker lineage unavailable; reconcile')", 'continue',
     'WorkerIdentity', 'test_wrong_parent_is_unknown'),
    ('deleted-worker', "raise ValueError('running Worker executable was replaced; reconcile')", 'continue',
     'WorkerIdentity', 'test_deleted_candidate_executable_refuses_before_mutation'),
    ('deleted-listener', "raise ValueError('running Listener executable was replaced; reconcile')", 'continue',
     'WorkerIdentity', 'test_deleted_candidate_executable_refuses_before_mutation'),
    ('eacces', '\n        except (FileNotFoundError, ProcessLookupError):',
     '\n        except PermissionError:\n            continue\n        except (FileNotFoundError, ProcessLookupError):',
     'WorkerIdentity', 'test_unreadable_candidate_exe_is_unknown_not_absent'),
    ('absence-requires-no-candidate', '                entry.stat()',
     "                raise FileNotFoundError('mutated exit proof')",
     'WorkerIdentity', 'test_parent_disappears_mid_scan_is_unknown'),
    ('terminal-disabled', 'if terminal_group(entry, before):', 'if False:',
     'WorkerIdentity', 'test_terminal_unrelated_zombie_allows_idle_reset_and_ready'),
    ('terminal-ignore-threads', "if any(record[0] not in ('Z', 'X') for record in records.values()):",
     'if False:', 'WorkerIdentity', 'test_terminal_zombie_leader_with_live_thread_is_unknown'),
    ('terminal-skip-second-read', 'second = snapshot()', 'second = first',
     'WorkerIdentity', 'test_terminal_second_thread_read_must_be_terminal'),
    ('terminal-ignore-task-changes', 'first != second or ', '',
     'WorkerIdentity', 'test_terminal_unstable_task_listing_is_unknown'),
    ('terminal-ignore-thread-incarnation', 'first != second or ', '',
     'WorkerIdentity', 'test_terminal_changed_thread_starttime_is_unknown'),
    ('terminal-ignore-initial-incarnation', 'if leader[1:] != before:', 'if False:',
     'WorkerIdentity', 'test_terminal_changed_leader_starttime_is_unknown'),
    ('terminal-ignore-final-incarnation', ' or terminal_record(entry) != leader', '',
     'WorkerIdentity', 'test_terminal_leader_rechecked_after_task_reads'),
    ('terminal-ignore-leader-task', 'if records.get(entry.name) != leader:', 'if False:',
     'WorkerIdentity', 'test_terminal_task_leader_must_match_process_leader'),
]

STATE_MUTANTS = [
    ('record-mode', 'if [[ ! -f $file || $(stat -c \'%a\' -- "$file") != 600 ]]; then',
     'if false; then', 'test_dirty_busy_damaged_record_refuses'),
    ('record-identity', 'if [[ $content != "$busy_identity"$\'\\n\'"$ticks" || ! $ticks =~ ^[1-9][0-9]{0,3}$ ]]; then',
     'if false; then', 'test_dirty_busy_damaged_record_refuses'),
    ('read-streak', 'if [[ -e $BUSY || -L $BUSY ]]; then check_busy_record "$BUSY"; fi',
     ':', 'test_dirty_busy_records_and_bound'),
    ('sticky-stuck', 'if [[ -e $STUCK || -L $STUCK ]]; then', 'if false; then',
     'test_dirty_busy_records_and_bound'),
    ('increment', 'busy_ticks=$((busy_ticks + 1))', ':', 'test_dirty_busy_records_and_bound'),
    ('saturate', 'if (( busy_ticks < DIRTY_BUSY_TICKS )); then', 'if true; then',
     'test_dirty_busy_unknown_preserves_streak_and_lower_limit_saturates'),
    ('persist-streak', 'write_busy_record "$BUSY"', ':', 'test_dirty_busy_records_and_bound'),
    ('threshold', 'if (( busy_ticks >= DIRTY_BUSY_TICKS )); then',
     'if (( busy_ticks > DIRTY_BUSY_TICKS )); then', 'test_dirty_busy_records_and_bound'),
    ('persist-stuck', 'write_busy_record "$STUCK"', ':', 'test_dirty_busy_records_and_bound'),
    ('clear-streak', 'rm -- "$BUSY"', ':', 'test_dirty_busy_records_and_bound'),
    ('tick-validation', "[[ $DIRTY_BUSY_TICKS =~ ^[1-9][0-9]{0,3}$ ]] || die 'invalid dirty busy tick limit'",
     ':', 'test_dirty_busy_threshold_validation'),
    ('default-bound', 'DIRTY_BUSY_TICKS=${settings[DIRTY_BUSY_TICKS]:-60}',
     'DIRTY_BUSY_TICKS=${settings[DIRTY_BUSY_TICKS]:-61}', 'test_dirty_busy_threshold_validation'),
    ('unknown-preserves-streak', "|| refuse 'Worker probe unknown'",
     "|| { rm -f -- \"$BUSY\"; refuse 'Worker probe unknown'; }",
     'test_dirty_busy_unknown_preserves_streak_and_lower_limit_saturates'),
    ('stuck-nonzero', "refuse 'STUCK: dirty/busy limit reached; preserve evidence, disable timer and ask owner about closing admission; no automatic stop or reset'",
     "log 'STUCK: mutant accepted'", 'test_dirty_busy_records_and_bound'),
]


def run_safety_mutant(target):
    name, source, needle, replacement, suite, method = target
    original = hardening.source_text(source)
    # The stuck refusal intentionally has two sites, both covered by this mutant.
    expected = 2 if name == 'stuck-nonzero' else 1
    if original.count(needle) != expected:
        return name, 'mutation anchor count changed', 0, []
    mutant = original.replace(needle, replacement)
    if source.endswith('.py'):
        compile(mutant, source, 'exec')
    else:
        syntax = subprocess.run(['bash', '-n'], input=mutant, text=True, capture_output=True)
        if syntax.returncode:
            return name, syntax.stderr, 0, []
    case_type = getattr(identity, suite) if suite != 'ResetBehavior' else hardening.ResetBehavior
    case = case_type(method)
    outcome = unittest.TestResult()
    outcome.failfast = True
    with mock.patch.dict(hardening.SOURCE_CACHE, {source: mutant}):
        case.run(outcome)
    return name, '', len(outcome.failures), [detail for _, detail in outcome.errors]


class SafetyMutations(unittest.TestCase):
    def test_identity_and_streak_safety_mutants(self):
        targets = [(name, 'worker_identity.py', needle, replacement, suite, method)
                   for name, needle, replacement, suite, method in IDENTITY_MUTANTS]
        targets += [(name, 'runner-reset.sh', needle, replacement, 'ResetBehavior', method)
                    for name, needle, replacement, method in STATE_MUTANTS]
        fixture = hardening.ResetBehavior()
        fixture.setUp()
        try:
            sources = {name: hardening.source_text(name) for name in
                       ('worker_identity.py', 'runner-reset.sh', 'common.sh')}
            with multiprocessing.get_context('spawn').Pool(
                    processes=4, initializer=hardening.mutation_worker_init,
                    initargs=(str(fixture.bin), sources)) as pool:
                outcomes = pool.map_async(run_safety_mutant, targets, chunksize=1).get(timeout=90)
        finally:
            fixture.doCleanups()
        print(f'Executed {len(targets)} identity/streak safety mutants', flush=True)
        self.assertEqual(len(outcomes), len(targets))
        for name, syntax, failures, errors in outcomes:
            with self.subTest(mutant=name):
                self.assertEqual(syntax, '', 'invalid mutation is not a behavioral kill')
                self.assertEqual(errors, [], 'harness errors are not behavioral kills')
                self.assertGreater(failures, 0, 'surviving safety mutant')
