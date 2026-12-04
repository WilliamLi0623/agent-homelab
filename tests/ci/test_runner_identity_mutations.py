"""Executable identity/state mutations supplement all 64 adopted shell mappings."""
import multiprocessing
import subprocess
import unittest
from unittest import mock

import test_runner_hardening as hardening
import test_runner_identity as identity
import test_runner_update as update
import test_runner_identity_fix as identity_fix
import test_runner_scan_cost as scan_cost


# Each entry alters one safety decision and names a behavioral oracle. No source
# substring assertion or syntax/runtime error is accepted as a mutant kill.
IDENTITY_MUTANTS = [
    ('prefilter-fresh-incarnation', 'fresh != incarnation(current) or', '',
     'TransientExe', 'test_prefilter_fresh_read_rejects_second_identity_change'),
    ('decode-process-stat', "record = (entry / 'stat').read_bytes()",
     "record = (entry / 'stat').read_text(encoding='utf-8').encode('utf-8')",
     'WorkerIdentity', 'test_probe_identifies_worker_with_non_utf8_comm'),
    ('decode-task-stat', "(entry / 'stat').read_bytes().rpartition(b')')",
     "(entry / 'stat').read_text(encoding='utf-8').encode('utf-8').rpartition(b')')",
     'WorkerIdentity', 'test_probe_ignores_non_utf8_comm_on_listener_thread'),
    ('singleton-only-missing-exe', '            if candidate is None:',
     '            if True:', 'SingletonExit', 'test_observed_worker_executable_never_uses_singleton_shortcut'),
    ('singleton-terminal-state', "fields[0] in (b'Z', b'X') and fields[17] == b'1'",
     "fields[17] == b'1'", 'SingletonExit', 'test_nonterminal_single_thread_cannot_prove_exit'),
    ('singleton-thread-count', " and fields[17] == b'1'", '',
     'SingletonExit', 'test_multiple_threads_require_full_proof_even_with_singleton_listings'),
    ('singleton-final-read', '    current = singleton_record(pid_prefix, fd)', '    current = leader',
     'SingletonExit', 'test_final_leader_read_rejects_reuse_and_reparenting'),
    ('singleton-final-pin', 'current is None or current[1] != leader[1] or current[2] != leader[2]', 'current is None',
     'SingletonExit', 'test_final_leader_read_rejects_reuse_and_reparenting'),
    ('singleton-final-terminal-count', 'current is None or current[1] != leader[1] or current[2] != leader[2]',
     'current is not None and (current[1] != leader[1] or current[2] != leader[2])',
     'SingletonExit', 'test_final_leader_must_still_be_terminal_and_single_threaded'),
    ('singleton-final-incarnation-only', '    current = singleton_record(pid_prefix, fd)',
     "    fields = os.pread(fd, 4096, 0).rpartition(b')')[2].split()\n"
     "    current = (leader[0], fields[1], fields[19])",
     'SingletonExit', 'test_final_leader_must_still_be_terminal_and_single_threaded'),
    ('singleton-equal-pair', '    if current != leader:', '    if False:',
     'SingletonExit', 'test_terminal_state_transition_requires_a_fresh_pair'),
    ('singleton-retry-repin', '                    retried = True',
     '                    before = incarnation(entry)\n                    retried = True',
     'SingletonExit', 'test_singleton_read_failure_retries_without_repinning'),
    ('singleton-renew-budget', 'if sample is not None and exit_deadline is None:',
     'if sample is not None:', 'SingletonExit', 'test_singleton_stat_retries_share_the_exit_budget'),
    ('singleton-stat-pid', 'not data.startswith(pid_prefix, 0, end) or',
     '', 'SingletonExit', 'test_stat_pid_and_numeric_fields_are_validated'),
    ('singleton-stat-parent', 'not fields[1].isdigit() or', '',
     'SingletonExit', 'test_stat_pid_and_numeric_fields_are_validated'),
    ('singleton-stat-start', 'not fields[19].isdigit() or', '',
     'SingletonExit', 'test_stat_pid_and_numeric_fields_are_validated'),
    ('singleton-stat-threads', 'not fields[17].isdigit()', 'False',
     'SingletonExit', 'test_stat_pid_and_numeric_fields_are_validated'),
    ('singleton-stat-size', 'len(data) == 4096 or ', '',
     'SingletonExit', 'test_bounded_stat_read_refuses_truncation_and_closes_fd'),
    ('singleton-stat-completeness', "not data.endswith(b'\\n')", 'False',
     'SingletonExit', 'test_bounded_stat_read_refuses_truncation_and_closes_fd'),
    ('singleton-pread-offset', 'os.pread(fd, 4096, 0)', 'os.read(fd, 4096)',
     'SingletonExit', 'test_singleton_proof_uses_two_small_reads_and_no_task_listing'),
    ('teardown-group-no-retry', "raise FileNotFoundError('terminal process group teardown during scan')",
     "raise ValueError('terminal process group teardown during scan')",
     'WorkerIdentity', 'test_teardown_shrink_recovers_with_original_pins'),
    ('teardown-group-false-exit', "raise FileNotFoundError('terminal process group teardown during scan')",
     'return None, None, None',
     'WorkerIdentity', 'test_teardown_shrink_recovers_with_original_pins'),
    ('teardown-leader-no-retry', "raise FileNotFoundError('terminal task leader teardown during scan')",
     "raise ValueError('terminal task leader teardown during scan')",
     'WorkerIdentity', 'test_teardown_missing_leader_retries_in_either_snapshot'),
    ('teardown-leader-false-exit', "raise FileNotFoundError('terminal task leader teardown during scan')",
     'return {entry.name: leader}',
     'WorkerIdentity', 'test_teardown_missing_leader_retries_in_either_snapshot'),
    ('teardown-current-pin', "current[1:] == before and ", '',
     'WorkerIdentity', 'test_teardown_leader_pin_or_live_state_changes_refuse_without_retry'),
    ('teardown-current-terminal', "current[0] in ('Z', 'X')", 'True',
     'WorkerIdentity', 'test_teardown_leader_pin_or_live_state_changes_refuse_without_retry'),
    ('teardown-task-leader-pin', '(entry.name not in records or records[entry.name][1:] == before) and',
     'True and', 'WorkerIdentity', 'test_teardown_changed_task_leader_pin_refuses'),
    ('teardown-tasks-terminal', "all(record[0] in ('Z', 'X') for record in records.values()) and",
     'True and', 'WorkerIdentity', 'test_teardown_live_task_refuses_even_when_leader_is_missing'),
    ('teardown-subset', 'records.keys() <= previous.keys() and', '',
     'WorkerIdentity', 'test_teardown_new_task_refuses_even_when_leader_is_missing'),
    ('teardown-previous-terminal', "all(record[0] in ('Z', 'X') for record in previous.values())",
     'True', 'WorkerIdentity', 'test_teardown_missing_leader_after_live_snapshot_is_not_benign'),
    ('teardown-missing-leader-recheck', 'pinned_terminal(terminal_record(entry))',
     'pinned_terminal(leader)',
     'WorkerIdentity', 'test_teardown_leader_pin_or_live_state_changes_refuse_without_retry'),
    ('teardown-second-previous', 'second = snapshot(first)', 'second = snapshot()',
     'WorkerIdentity', 'test_teardown_new_task_refuses_even_when_leader_is_missing'),
    ('teardown-live-previous', 'after = snapshot(first)', 'after = snapshot()',
     'WorkerIdentity', 'test_teardown_missing_leader_after_live_snapshot_is_not_benign'),
    ('teardown-forget-pins', '    first = snapshot()', '    seen_tasks.clear()\n    first = snapshot()',
     'WorkerIdentity', 'test_teardown_reappearing_thread_keeps_original_pin'),
    ('teardown-forget-missing-leader-pins', '    first = snapshot()', '    seen_tasks.clear()\n    first = snapshot()',
     'WorkerIdentity', 'test_teardown_missing_leader_keeps_seen_thread_pin'),
    ('teardown-reject-state-transition', 'if pinned_terminal(current):',
     'if current == leader and first.keys() != second.keys() and pinned_terminal(current):',
     'WorkerIdentity', 'test_teardown_terminal_state_changes_require_fresh_equal_snapshots'),
    ('teardown-check-before-read', '    if not benign_teardown(second, first):',
     '    if terminal_record(entry) and not benign_teardown(second, first):',
     'WorkerIdentity', 'test_teardown_invalid_snapshot_is_not_masked_by_missing_leader_stat'),
    ('teardown-missing-check-before-read',
     'benign_teardown(records, previous) and pinned_terminal(terminal_record(entry))',
     'pinned_terminal(terminal_record(entry)) and benign_teardown(records, previous)',
     'WorkerIdentity', 'test_teardown_invalid_snapshot_is_not_masked_by_missing_leader_stat'),
    ('teardown-renew-budget', '                        if exit_deadline is None:',
     '                        if True:',
     'WorkerIdentity', 'test_teardown_shrinking_groups_share_one_exit_budget'),
    ('teardown-return-partial-workers', '            if executable is None:\n                continue',
     '            if executable is None:\n                return found',
     'WorkerIdentity', 'test_teardown_recovery_returns_every_live_worker'),
    ('candidate-comparison', 'if candidate is not None and executable != candidate:', 'if False:',
     'LazyIncarnation', 'test_candidate_replaced_between_prefilter_and_incarnation_is_unknown'),
    ('deleted-worker-prefilter', "not in ('Runner.Worker', 'Runner.Worker (deleted)')",
     "not in ('Runner.Worker',)",
     'LazyIncarnation', 'test_deleted_and_other_worker_paths_remain_unknown'),
    ('empty-task-no-retry', "raise FileNotFoundError('terminal task listing unavailable')",
     "raise ValueError('terminal task listing unavailable')",
     'LazyIncarnation', 'test_empty_task_listing_retries_same_entry_without_reenumeration'),
    ('empty-task-false-exit', "raise FileNotFoundError('terminal task listing unavailable')",
     'return {entry.name: leader}',
     'LazyIncarnation', 'test_persistent_empty_task_listing_exhausts_shared_budget'),
    # Complete leader/task replacement changes UNKNOWN to ABSENT, not error wording.
    ('empty-task-refresh-leader', '                    retried = True',
     '                    before = incarnation(entry)\n                    retried = True',
     'LazyIncarnation', 'test_empty_task_retry_keeps_original_leader_incarnation'),
    ('empty-task-forget-thread-pins', '    first = snapshot()',
     '    seen_tasks.clear()\n    first = snapshot()',
     'LazyIncarnation', 'test_empty_task_retry_keeps_seen_thread_incarnations'),
    ('prefilter-result-reuse', 'executable = exe_reads.read(executable_link, before)',
     'executable = candidate if candidate is not None else exe_reads.read(executable_link, before)',
     'LazyIncarnation', 'test_candidate_replaced_between_prefilter_and_incarnation_is_unknown'),
    ('identity-forget-invalidation', '            _identity_invalid = True', '            pass',
     'RunnerIdentityFix', 'test_observed_a_b_a_layout_change_is_sticky'),
    ('identity-ignore-invalidation', '    if _identity_invalid:', '    if False:',
     'RunnerIdentityFix', 'test_observed_a_b_a_layout_change_is_sticky'),
    ('identity-directory-owner', 'owner = runner_uid(match[2])', 'owner = Path(directory).stat().st_uid',
     'RunnerIdentityFix', 'test_executable_owner_is_runner_account_not_directory_owner'),
    ('identity-account-pin', 'pin = [owner]', 'pin = []',
     'RunnerIdentityFix', 'test_config_uid_change_and_invalid_layout_cannot_be_restored_clean'),
    ('identity-host-uid-binding', 'expected_uid is not None and owner != runner_uid(expected_uid)', 'False',
     'RunnerIdentityFix', 'test_host_and_guest_uid_must_agree'),
    ('update-return-alias', '    return resolved', '    return str(path)',
     'RunnerUpdate', 'test_oct24_2026_runner_self_update_outage'),
    ('update-sibling-spelling', "target not in (sibling, str(root / sibling)) or", '',
     'RunnerUpdate', 'test_only_versioned_sibling_links_are_accepted'),
    ('update-version', r"not re.fullmatch(re.escape(name) + r'\.[0-9]+(\.[0-9]+){1,3}', sibling)", 'False',
     'RunnerUpdate', 'test_only_versioned_sibling_links_are_accepted'),
    ('update-directory-chain', 'not stat.S_ISDIR(directory.lstat().st_mode)',
     'not stat.S_ISDIR(directory.stat().st_mode)',
     'RunnerUpdate', 'test_only_versioned_sibling_links_are_accepted'),
    ('update-executable-alias', 'resolved != str(directory / path.name) or', '',
     'RunnerUpdate', 'test_symlinked_install_or_parent_and_executable_aliases_refuse'),
    ('update-executable-owner', 'info.st_uid not in (0, owner)', 'False',
     'RunnerUpdate', 'test_executable_modes_and_owners'),
    ('update-executable-mode', 'or info.st_mode & 0o022):', '):',
     'RunnerUpdate', 'test_executable_modes_and_owners'),
    ('update-forget-pin', 'if _pinned_identity is not None and pin != _pinned_identity:', 'if False:',
     'RunnerUpdate', 'test_witness_update_between_scans_cannot_repin_or_publish_progress'),
    ('update-pin-externals', 'Path(worker).parent, externals,', 'Path(worker).parent,',
     'RunnerUpdate', 'test_layout_is_rechecked_at_scan_end_and_pin_survives_retry'),
    ('update-scan-end', '    identity(expected, expected_uid)\n    return found', '    return found',
     'RunnerUpdate', 'test_witness_mid_scan_update_refuses_all_retries_before_ready'),
    ('update-noncurrent-worker', "if Path(executable.removesuffix(' (deleted)')).name == 'Runner.Worker':", 'if False:',
     'RunnerUpdate', 'test_noncurrent_worker_or_listener_image_is_unknown'),
    ('per-scan-process', 'resolved = os.path.realpath(path, strict=True)',
     "resolved = __import__('subprocess').check_output(['/usr/bin/readlink', '-e', '--', str(path)], text=True, timeout=5).strip()",
     'WorkerIdentity', 'test_scan_does_not_spawn_and_revalidates_identity'),
    ('identity-exception-type', "f'{type(error).__name__}: {error}'", "f'{error}'",
     'WorkerIdentity', 'test_cli_reports_exception_type_and_message'),
    ('root-owner', 'info.st_uid != 0 or', '', 'ConfigTrust', 'test_original_config_trust_metadata'),
    ('ancestry', 'for item in (path, *path.parents):', 'for item in (path,):',
     'ConfigTrust', 'test_original_config_trust_metadata'),
    ('symlink', 'stat.S_ISLNK(info.st_mode) or ', '', 'ConfigTrust', 'test_original_config_trust_metadata'),
    ('writable', '                info.st_mode & 0o022):', '                False):',
     'ConfigTrust', 'test_original_config_trust_metadata'),
    ('wrong-parent-absence', "raise ValueError('Worker lineage unavailable; reconcile')", 'continue',
     'WorkerIdentity', 'test_wrong_parent_is_unknown'),
    ('deleted-worker', "raise ValueError('running Worker executable was replaced; reconcile')", 'continue',
     'WorkerIdentity', 'test_deleted_candidate_executable_refuses_before_mutation'),
    ('deleted-listener', "raise ValueError('running Listener executable was replaced; reconcile')", 'continue',
     'WorkerIdentity', 'test_deleted_candidate_executable_refuses_before_mutation'),
    ('eacces', '\n        except (FileNotFoundError, ProcessLookupError):',
     '\n        except PermissionError:\n            continue\n        except (FileNotFoundError, ProcessLookupError):',
     'WorkerIdentity', 'test_unreadable_candidate_exe_is_unknown_not_absent'),
    ('absence-requires-no-candidate', '\n                os.stat(entry)',
     "\n                raise FileNotFoundError('mutated exit proof')",
     'WorkerIdentity', 'test_parent_disappears_mid_scan_is_unknown'),
    ('terminal-disabled', 'return None, None, None',
     "raise FileNotFoundError('mutated terminal proof')",
     'WorkerIdentity', 'test_terminal_unrelated_zombie_allows_idle_reset_and_ready'),
    ('live-thread-ignore', '    if live:\n', '    if live:\n        return None, None, None\n',
     'WorkerIdentity', 'test_live_thread_worker_with_listener_is_found'),
    ('live-thread-always-raise', '    if live:\n',
     "    if live:\n        raise ValueError('mutated live group refusal')\n",
     'WorkerIdentity', 'test_live_thread_unrelated_executable_is_absent'),
    ('live-thread-leader-exe', "executable = exe_reads.read(thread / 'exe', first[tid][1:])",
     "executable = exe_reads.read(entry / 'exe', before)",
     'WorkerIdentity', 'test_live_thread_worker_with_listener_is_found'),
    ('live-thread-permission-absence', '            except (FileNotFoundError, ProcessLookupError):\n                # Another live thread',
     '            except PermissionError:\n                return None, None, None\n            except (FileNotFoundError, ProcessLookupError):\n                # Another live thread',
     'WorkerIdentity', 'test_live_thread_exe_errors_propagate'),
    ('terminal-skip-second-read', 'second = snapshot(first)', 'second = first',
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
     'WorkerIdentity', 'test_terminal_changed_leader_with_live_unrelated_thread_is_unknown'),
    ('terminal-ignore-final-incarnation', ' or current != leader', '',
     'WorkerIdentity', 'test_terminal_leader_rechecked_after_task_reads'),
    ('terminal-ignore-leader-task', 'if records.get(entry.name) != leader:', 'if False:',
     'WorkerIdentity', 'test_terminal_task_leader_must_match_process_leader'),
]

# Keep this review finding visible in every sweep. Strict resolve(strict=True)
# performs a fresh lookup inside the incarnation bracket, so this behavioral
# replacement oracle still refuses the changed executable. A source-string or
# read-call ordering difference is not a safety kill. This survivor does not
# establish equivalence for every possible race.
KNOWN_SURVIVORS = {
    'prefilter-result-reuse': 'strict resolution does a fresh bracketed lookup',
}

WITNESS_RECHECK = """                if (gap_present() or counter() != count or
                        number('generation') != generation or
                        number('observer-active') != generation or
                        read('clean-baseline') != baseline):"""

WITNESS_MUTANTS = [
    ('identity-change-retry',
     '        except identity_module.IdentityChanged:\n            # An observed layout/config change is not a transient proc exit.\n            raise\n',
     '', 'RunnerIdentityFix', 'test_witness_observed_a_b_a_records_gap_and_stops_progress'),
    ('identity-change-gap',
     '                    except identity_module.IdentityChanged:\n                        count = record_gap(count, generation)',
     '                    except identity_module.IdentityChanged:\n                        pass',
     'RunnerIdentityFix', 'test_witness_observed_a_b_a_records_gap_and_stops_progress'),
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
    ('unknown-preserves-streak', '        admission_close\n        if [[ $probe_transport',
     '        admission_close; rm -f -- "$BUSY"\n        if [[ $probe_transport',
     'test_dirty_busy_unknown_preserves_streak_and_lower_limit_saturates'),
    ('stuck-nonzero', "refuse 'STUCK: dirty/busy limit reached; owner reconciliation required; no automatic retry, reset or runner restart'",
     "log 'STUCK: mutant accepted'", 'test_dirty_busy_records_and_bound'),
    ('stuck-observers', 'if [[ $mode != --live ]]; then return 0; fi', ':',
     'test_stuck_observers_do_not_change_counter_or_latches'),
    ('stuck-intent', 'intent stop-runner', ':',
     'test_stuck_stop_once_after_durable_intent_and_before_readback'),
    ('stuck-stop', '    admission_hold', '    :',
     'test_stuck_stop_once_after_durable_intent_and_before_readback'),
    ('stuck-clear-only', 'if [[ $mode != --clear-pending && $mode != --reconcile-admission && $mode != --reset-conversions ]]; then', 'if false; then',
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
    module = (scan_cost if suite in ('LazyIncarnation', 'SingletonExit') else
              identity_fix if suite == 'RunnerIdentityFix' else
              update if suite == 'RunnerUpdate' else
              hardening if suite in ('ResetBehavior', 'WitnessBehavior') else identity)
    case_type = getattr(module, suite)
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
        targets += [('update-unknown-alert', 'runner-reset.sh',
                     "        log 'ALERT: Worker probe unknown; inspect witness and runner layout; reset remains refused'",
                     '        :', 'RunnerUpdate', 'test_unknown_probe_alert_does_not_consume_busy_ticks')]
        fixture = hardening.ResetBehavior()
        fixture.setUp()
        try:
            sources = {name: hardening.source_text(name) for name in
                       ('worker_identity.py', 'job-witness.sh', 'runner-reset.sh', 'host-admission.sh', 'common.sh')}
            with multiprocessing.get_context('spawn').Pool(
                    processes=hardening.contract_pool_size(1), initializer=hardening.mutation_worker_init,
                    initargs=(str(fixture.bin), sources)) as pool:
                outcomes = pool.map_async(run_safety_mutant, targets, chunksize=1).get(timeout=hardening.POOL_TIMEOUT)
        finally:
            fixture.doCleanups()
        print(f'Executed {len(targets)} identity/streak safety mutants', flush=True)
        self.assertEqual(len(outcomes), len(targets))
        killed = [name for name, syntax, failures, errors in outcomes if not syntax and not errors and failures]
        survived = [name for name, syntax, failures, errors in outcomes if not syntax and not errors and not failures]
        invalid = [name for name, syntax, _, errors in outcomes if syntax or errors]
        print(f'Identity/streak/witness mutants: {len(killed)} killed, '
              f'{len(survived)} survivors, {len(invalid)} invalid', flush=True)
        for name in survived:
            print(f'SURVIVED {name}: {KNOWN_SURVIVORS.get(name, "unexplained")}', flush=True)
        for name, syntax, failures, errors in outcomes:
            with self.subTest(mutant=name):
                self.assertEqual(syntax, '', 'invalid mutation is not a behavioral kill')
                self.assertEqual(errors, [], 'harness errors are not behavioral kills')
                if name not in KNOWN_SURVIVORS:
                    self.assertGreater(failures, 0, 'surviving safety mutant')
