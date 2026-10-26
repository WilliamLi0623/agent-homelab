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
    ('per-scan-process', 'resolved = os.path.realpath(path, strict=True)',
     "resolved = __import__('subprocess').check_output(['/usr/bin/readlink', '-e', '--', str(path)], text=True, timeout=5).strip()",
     'WorkerIdentity', 'test_scan_does_not_spawn_and_validates_identity_once'),
    ('identity-exception-type', "f'{type(error).__name__}: {error}'", "f'{error}'",
     'WorkerIdentity', 'test_cli_reports_exception_type_and_message'),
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
    ('terminal-disabled', 'return None, None, None',
     "raise FileNotFoundError('mutated terminal proof')",
     'WorkerIdentity', 'test_terminal_unrelated_zombie_allows_idle_reset_and_ready'),
    ('live-thread-ignore', '    if live:\n', '    if live:\n        return None, None, None\n',
     'WorkerIdentity', 'test_live_thread_worker_with_listener_is_found'),
    ('live-thread-always-raise', '    if live:\n',
     "    if live:\n        raise ValueError('mutated live group refusal')\n",
     'WorkerIdentity', 'test_live_thread_unrelated_executable_is_absent'),
    ('live-thread-leader-exe', "executable = os.readlink(thread / 'exe')",
     "executable = os.readlink(entry / 'exe')",
     'WorkerIdentity', 'test_live_thread_worker_with_listener_is_found'),
    ('live-thread-permission-absence', '            except (FileNotFoundError, ProcessLookupError):\n                # Another live thread',
     '            except PermissionError:\n                return None, None, None\n            except (FileNotFoundError, ProcessLookupError):\n                # Another live thread',
     'WorkerIdentity', 'test_live_thread_exe_errors_propagate'),
    ('terminal-skip-second-read', 'second = snapshot()', 'second = first',
     'WorkerIdentity', 'test_terminal_second_thread_read_must_be_terminal'),
    ('terminal-ignore-task-changes', 'first != second or ', '',
     'WorkerIdentity', 'test_terminal_unstable_task_listing_is_unknown'),
    ('live-thread-ignore-incarnation', 'if tid in seen_tasks and seen_tasks[tid] != record[1:]:', 'if False:',
     'WorkerIdentity', 'test_live_thread_reuse_is_unknown'),
    ('live-thread-forget-retry-incarnation', '    first = snapshot()',
     '    seen_tasks.clear()\n    first = snapshot()',
     'WorkerIdentity', 'test_live_thread_retry_rejects_reused_tid'),
    ('live-thread-ignore-final-incarnation', 'if thread is not None and terminal_record(thread)[1:] != thread_before:',
     'if False:', 'WorkerIdentity', 'test_live_thread_worker_resolution_and_late_reuse_are_unknown'),
    ('terminal-ignore-initial-incarnation', 'if leader[1:] != before:', 'if False:',
     'WorkerIdentity', 'test_terminal_changed_leader_starttime_is_unknown'),
    ('terminal-ignore-final-incarnation', ' or terminal_record(entry) != leader', '',
     'WorkerIdentity', 'test_terminal_leader_rechecked_after_task_reads'),
    ('terminal-ignore-leader-task', 'if records.get(entry.name) != leader:', 'if False:',
     'WorkerIdentity', 'test_terminal_task_leader_must_match_process_leader'),
]

WITNESS_RECHECK = """                if (gap_present() or counter() != count or
                        number('generation') != generation or
                        number('observer-active') != generation or
                        read('clean-baseline') != baseline):"""

WITNESS_MUTANTS = [
    ('incoherent-reader', WITNESS_RECHECK, '                if False:',
     'WitnessBehavior', 'test_read_counter_stall_recovery_is_coherent'),
    ('incoherent-restored-reader', WITNESS_RECHECK, '                if False:',
     'WitnessBehavior', 'test_restored_witness_race_keeps_pending'),
    ('reader-gap-recheck', 'gap_present() or counter() != count or', 'counter() != count or',
     'WitnessBehavior', 'test_read_counter_revalidates_each_observation_field'),
    ('reader-counter-recheck', 'counter() != count or', '',
     'WitnessBehavior', 'test_read_counter_revalidates_each_observation_field'),
    ('reader-generation-recheck', "number('generation') != generation or", '',
     'WitnessBehavior', 'test_read_counter_revalidates_each_observation_field'),
    ('reader-marker-recheck', "number('observer-active') != generation or", '',
     'WitnessBehavior', 'test_read_counter_revalidates_each_observation_field'),
    ('reader-baseline-recheck', "read('clean-baseline') != baseline", 'False',
     'WitnessBehavior', 'test_read_counter_revalidates_each_observation_field'),
    ('proc-iteration-no-retry', 'found = scan_workers(scan_start)', 'found = workers()',
     'WorkerIdentity', 'test_witness_retry_discards_partial_scan_and_revalidates_config'),
    ('proc-iteration-false-absence',
     '            if attempt >= 3 or time.monotonic_ns() - scan_start >= MAX_SCAN_NS:\n                raise',
     '            if attempt >= 3 or time.monotonic_ns() - scan_start >= MAX_SCAN_NS:\n                return set()',
     'WorkerIdentity', 'test_witness_persistent_proc_iteration_failure_refuses_without_disclosure'),
    ('proc-iteration-environment-disclosure',
     "    fail('unavailable; preserve state and inspect service journal')",
     "    print(os.environ.get('WITNESS_SYNTHETIC_SECRET', ''), file=sys.stderr)\n    fail('unavailable; preserve state and inspect service journal')",
     'WorkerIdentity', 'test_witness_persistent_proc_iteration_failure_refuses_without_disclosure'),
    ('unbounded-scan-retry', 'attempt >= 3 or ', '',
     'WitnessBehavior', 'test_scan_retry_bound_refuses_before_fourth_attempt'),
    ('retry-budget', ' or time.monotonic_ns() - scan_start >= MAX_SCAN_NS', '',
     'WitnessBehavior', 'test_scan_retry_stops_at_one_second_budget'),
    ('witness-exception-type', "f'{type(error).__name__}: {error}'", "f'{error}'",
     'WitnessBehavior', 'test_scan_transients_retry_before_ready_and_watchdog'),
    ('witness-outer-exception-type',
     "    print(f'{type(error).__name__}: {error}', file=sys.stderr, flush=True)\n    fail('unavailable;",
     "    print(f'{error}', file=sys.stderr, flush=True)\n    fail('unavailable;",
     'WitnessBehavior', 'test_scan_progress_write_error_is_diagnosed_without_watchdog'),
    ('raised-gap-budget', 'MAX_SCAN_NS = 1_000_000_000', 'MAX_SCAN_NS = 2_000_000_000',
     'WitnessBehavior', 'test_loop_period_over_one_second_records_gap'),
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
    ('unknown-preserves-streak', "|| { admission_close; refuse 'Worker probe unknown'; }",
     "|| { admission_close; rm -f -- \"$BUSY\"; refuse 'Worker probe unknown'; }",
     'test_dirty_busy_unknown_preserves_streak_and_lower_limit_saturates'),
    ('stuck-nonzero', "refuse 'STUCK: dirty/busy limit reached; owner reconciliation required; no automatic retry, reset or runner restart'",
     "log 'STUCK: mutant accepted'", 'test_dirty_busy_records_and_bound'),
    ('stuck-observers', 'if [[ $mode != --live ]]; then return 0; fi', ':',
     'test_stuck_observers_do_not_change_counter_or_latches'),
    ('stuck-intent', 'intent stop-runner', ':',
     'test_stuck_stop_once_after_durable_intent_and_before_readback'),
    ('stuck-stop', '    admission_hold', '    :',
     'test_stuck_stop_once_after_durable_intent_and_before_readback'),
    ('stuck-clear-only', 'if [[ $mode != --clear-pending && $mode != --reconcile-admission ]]; then', 'if false; then',
     'test_stuck_stop_once_after_durable_intent_and_before_readback'),
]


def run_safety_mutant(target):
    name, source, needle, replacement, suite, method = target
    original = hardening.source_text(source)
    # Both the stuck refusal and witness diagnostics have two mutation sites.
    expected = 2 if name in ('stuck-nonzero', 'witness-exception-type') else 1
    if original.count(needle) != expected:
        return name, 'mutation anchor count changed', 0, []
    mutant = original.replace(needle, replacement)
    if source.endswith('.py'):
        compile(mutant, source, 'exec')
    else:
        syntax = subprocess.run(['bash', '-n'], input=mutant, text=True, capture_output=True)
        if syntax.returncode:
            return name, syntax.stderr, 0, []
    case_type = getattr(hardening if suite in ('ResetBehavior', 'WitnessBehavior') else identity, suite)
    if source == 'job-witness.sh':
        compile(mutant.split("<<'PYTHON'\n", 1)[1].rsplit('\nPYTHON', 1)[0], source, 'exec')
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
        targets += [(name, 'host-admission.sh' if name == 'stuck-intent' else 'runner-reset.sh', needle, replacement, 'ResetBehavior', method)
                    for name, needle, replacement, method in STATE_MUTANTS]
        targets += [(name, 'job-witness.sh', needle, replacement, suite, method)
                    for name, needle, replacement, suite, method in WITNESS_MUTANTS]
        fixture = hardening.ResetBehavior()
        fixture.setUp()
        try:
            sources = {name: hardening.source_text(name) for name in
                       ('worker_identity.py', 'job-witness.sh', 'runner-reset.sh', 'host-admission.sh', 'common.sh')}
            with multiprocessing.get_context('spawn').Pool(
                    processes=4, initializer=hardening.mutation_worker_init,
                    initargs=(str(fixture.bin), sources)) as pool:
                outcomes = pool.map_async(run_safety_mutant, targets, chunksize=1).get(timeout=hardening.POOL_TIMEOUT)
        finally:
            fixture.doCleanups()
        print(f'Executed {len(targets)} identity/streak safety mutants', flush=True)
        self.assertEqual(len(outcomes), len(targets))
        for name, syntax, failures, errors in outcomes:
            with self.subTest(mutant=name):
                self.assertEqual(syntax, '', 'invalid mutation is not a behavioral kill')
                self.assertEqual(errors, [], 'harness errors are not behavioral kills')
                self.assertGreater(failures, 0, 'surviving safety mutant')
        print(f'Identity/streak/witness mutants: {len(targets)} killed, 0 survivors', flush=True)
