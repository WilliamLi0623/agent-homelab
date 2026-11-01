# W12 fill-in receipt templates (documentation only)

These are empty templates, not receipts of execution or authority. Follow the
[operator runbook](w12-operator-runbook.md) and [gates](w12-gates-and-open-items.md).
Create a unique receipt per stage/effect; never fill missing evidence from a
planned action. Every step still needs the owner's immediate exact confirmation
of target, credential reference and window. Antigravity is the named verifier;
if unavailable, leave verification blocked and unsigned.

## Filling and publishing

Use only aliases, booleans, counts, exit codes, timestamps, digests of non-secret
artifacts and digests of evidence independently established secret-free. Public
receipts never contain secret-file digests, real addresses/hostnames, numeric
guest ids, token id or public-key fingerprints. Record only whether fingerprints
matched. Secret lengths are also excluded. Non-secret artifact and objective
lengths are counts. Actual platform ids, serials, host keys, task UPIDs, paths,
branch strings and credential values stay private; reference aliases instead.
Do not copy raw command lines into receipts. Exact private command files and
target mapping remain in owner custody. In particular, never hash raw ACL exports
or bindings into L1/rotation receipts; the ACL runbook prohibits that.

Each code block is a complete fill-in record. Fields ending in match/pass/proven
are typed booleans, not descriptions or paths. Leave unmeasured fields blank;
set not_run/blocked as applicable. For a completed stage, pass and fail are
mutually exclusive. No unknown, blocked, skipped, inapplicable or not-run check
is a pass. List inapplicable checks explicitly; they do not count toward required
acceptance. unknown_items lists original operation/evidence aliases; an empty
list and zero count are required for S3 acceptance. Never retry an UNKNOWN.

Public source/recipe/binary/objective/bundle digests are eligible non-secret
artifact digests; secret-bearing config/record files are not. A reference digest
is not a signature or owner authorization. G1 local records are assertions, not
proof of live checks. Store receipts at
`docs/migration/w12-<stage>-receipt-<date>.md`; retain private evidence at the
D11 root-only private custody location outside Git. These templates carry no
real values, digest strings or sign-offs.

## R0 / S0-R

All design section 6 rehearsal cases must have evidence. A G1 exit 2 for observe is an unavailable implementation, not the required target-guard refusal. False/missing stdin, task, H/G, activation or readback acceptance blocks G2. Mark every unperformed live check OPEN in the gate table.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
rehearsal_guest_isolated = <boolean>
candidate_image_match = <boolean>
no_helper_live_effects = <boolean>
guard_CI_refusals_before_events = <boolean>
read_only_observe_guard_refused = <boolean>
G1_not_implemented_is_not_guard_evidence = <boolean>
helper_policy_runtime_pins_match = <boolean>
FH_checks_pass = <boolean>
sudo_single_no_argument_rule = <boolean>
sudo_env_boundary_GO_LD_clean = <boolean>
sudo_effective_env_keep_checked = <boolean>
ops_uid_matches_service = <boolean>
no_new_privileges = <boolean>
capabilities_empty = <boolean>
launcher_all_refusal_cases_pass = <boolean>
sudo_check_refused_before_execution = <boolean>
nonroot_direct_check_refused = <boolean>
root_check_no_exec_or_drop = <boolean>
synthetic_check_token_presence_only = <boolean>
configuration_refusal_exit = <exit-code>
admission_generation_refusal_exit = <exit-code>
synthetic_child_exit = <exit-code>
synthetic_child_build_pin_match = <boolean>
synthetic_child_argv_env_names_match = <boolean>
journal_first_initialized = <boolean>
journal_repeat_exit = <exit-code>
drift_running_values_unchanged = <boolean>
drift_later_launch_accepts_new_values = <boolean>
during_read_replacement_refused = <boolean>
raw_full_tool_name_set_digest = <non-secret-artifact-digest>
raw_tool_name_set_matches_source = <boolean>
synthetic_marker_absent_all_argv = <boolean>
ops_marker_envp_only_final_launcher_hop = <boolean>
worker_marker_envp_only_final_launcher_hop = <boolean>
marker_absent_logs_outputs_sshd_T = <boolean>
stdin_bytes_and_EOF_preserved = <boolean>
PVE_does_not_log_stdin = <boolean>
mid_frame_kill_refused_without_staging = <boolean>
net0_inline_observed = <boolean>
net0_task_observed = <boolean>
task_identity_captured_from_original_call_if_applicable = <boolean>
pvesh_task_semantics_verified = <boolean>
uid_mapping_matches = <boolean>
firewall_enforced = <boolean>
guest_delayed_descendant_reaped_before_ok = <boolean>
guest_deadline_reports_not_exhausted = <boolean>
orphaned_attached_case_held = <boolean>
service_only_success_predicates = <boolean>
socket_enabled_or_active_case_failed = <boolean>
service_start_failure_case_failed = <boolean>
pending_job_case_failed = <boolean>
foreign_listener_case_failed_I7 = <boolean>
listener_matches_service_MainPID = <boolean>
worktree_prepare_check_run_account_success = <boolean>
unknown_mismatched_nonzero_control_frames_refused = <boolean>
root_worktree_prepare_refused_before_write = <boolean>
correct_secret_match = <boolean>
wrong_same_length_mode_secret_mismatch = <boolean>
truncated_expected_frame_refused = <boolean>
missing_wrong_mode_destination_refused = <boolean>
secret_output_has_no_value_digest_or_length = <boolean>
hermetic_H_and_late_lock_cases_pass = <boolean>
hermetic_four_outcome_classes_pass = <boolean>
lost_remote_completion_held = <boolean>
no_sampling_or_lock_as_completion_proof = <boolean>
S0_R_complete_verifier_acceptance = <boolean>
G2_G3_merge_gate_still_blocked = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## L0

Offline ready is consistency only; missing source/artifact/W10/W11 pins block the dependent stage.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
source_commit_digest = <non-secret-artifact-digest>
source_tree_digest = <non-secret-artifact-digest>
review_receipt_digest = <secret-free-receipt-digest>
CI_receipt_digest = <secret-free-receipt-digest>
non_secret_pin_sheet_digest = <non-secret-artifact-digest>
exact_source_review_CI_match = <boolean>
working_tree_clean = <boolean>
W10_offline_ready = <boolean>
W10_installation_evidence_reestablished = <boolean>
launcher_declared_bytes_match = <boolean>
worker_tools_helper_readiness_proven = <boolean>
W11_receipt_or_explicit_residual_accepted = <boolean>
all_required_pins_set = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## L0b

Runtime path/version are compared privately with typed sheet fields. Publish only the runtime alias and comparison booleans. Self-check does not establish target-kernel or S0-R acceptance.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
helper_digest = <non-secret-artifact-digest>
policy_digest = <non-secret-artifact-digest>
runtime_binary_digest = <non-secret-artifact-digest>
runtime_alias = <alias>
runtime_version_pin_matches = <boolean>
runtime_resolved_path_matches = <boolean>
helper_compiled_location_matches = <boolean>
FH_ancestry_and_leaf_checks = <boolean>
root_slots_helper_policy_sheet_lock_modes_match = <boolean>
self_check_exit = <exit-code>
self_check_all_five_matches = <boolean>
runtime_stdlib_reviewed = <boolean>
target_renameat2_acceptance = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## L1

Private L1 notes retain the actual expiry date and each effect identity. Do not hash private ACL exports/bindings into this receipt. Counts from a refusal do not prove absence. A checker pass alone does not prove server authority or no-password login.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
token_alias = PVE-TOKEN-A
census_path_ok = <boolean>
worker_pool_path_ok = <boolean>
standard_template_path_ok = <boolean>
worker_storage_path_ok = <boolean>
other_guests_audit_only = <boolean>
direct_user_token_ACLs_equal_sheet = <boolean>
effective_permissions_equal_sheet = <boolean>
privsep = <boolean>
expiry_within_approved_window = <boolean>
user_enabled_and_expiry_sufficient = <boolean>
no_password_login_independently_proven = <boolean>
actual_no_group_membership_proven = <boolean>
bridge_disabled_in_v1 = <boolean>
conditional_privileges_absent = <boolean>
MAX_LARGE_zero = <boolean>
pool_membership_verified = <boolean>
raw_JSON_and_propagation_semantics_proven = <boolean>
clone_pool_tags_task_visibility_proven = <boolean>
unrelated_users_count = <count>
effective_paths_count = <count>
unrelated_grants_owner_reviewed = <boolean>
checker_exit = <exit-code>
checker_ok = <boolean>
transient_secret_removed_absence_confirmed = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## L1b

Configuration is not enforcement. Rehearsal/E4 must establish that the attached policy is effective.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
firewall_group_alias = <alias>
rules_equal_approved_sheet = <boolean>
SSH_only_from_ops_source = <boolean>
egress_only_approved_provider_endpoints = <boolean>
group_creation_count = <count>
config_readback_matches = <boolean>
host_cluster_enablement_separately_confirmed_if_needed = <boolean>
enforcement_acceptance_still_open = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## L2

Offline sanitation is about supplied immutable files; runtime listener, policy, artifacts and isolation require separate evidence. No backup restoration is implied.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
template_alias = <alias>
occupant_and_provenance_verified = <boolean>
backup_alias = <alias>
backup_verified_before_replacement = <boolean>
backup_kept = <boolean>
config_non_secret_digest = <non-secret-artifact-digest>
artifact_digests_match = <boolean>
sanitation_checker_exit = <exit-code>
sanitation_checker_ok = <boolean>
pinned_run_agent_git_tmux_harness_tools = <boolean>
run_account_shell_home_match = <boolean>
no_host_authorized_keys_credentials_pins = <boolean>
no_sshrc_environment_injection = <boolean>
forced_command_policy_match = <boolean>
ssh_service_masked = <boolean>
ssh_socket_permanently_masked = <boolean>
compiled_authorization_destination_match = <boolean>
runtime_unit_keyword_uid_isolation_acceptance = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## L3

Never digest the SSH private identity. Fresh journal is v3, generation one, zero operations. Partial initialization remains evidence, not a second initialization opportunity.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
issuers_stopped = <boolean>
ops_process_count = <count>
sudo_log_quiescent = <boolean>
compiled_account_and_layout_match = <boolean>
service_no_shell_sudo_supplementary_groups = <boolean>
directory_file_FH_modes_match = <boolean>
non_secret_installed_artifact_digests_match = <boolean>
sudo_rule_exactly_no_arguments = <boolean>
sudo_startup_environment_boundary_proven = <boolean>
identity_present_mode_matches = <boolean>
public_half_only_exported = <boolean>
custody_disjoint_and_private = <boolean>
recommended_free_space_margin_met = <boolean>
margin_sufficiency_still_open = <boolean>
fresh_initializer_exit = <exit-code>
journal_initialized = <boolean>
journal_format_count = <count>
generation_count = <count>
journal_operation_count = <count>
original_lock_witness_continuity = <boolean>
I8_I11_accepted = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## L4

No raw render JSON, serial, host, guest id or public-key fingerprint is recorded. At least one GET and zero mutations required. check-config does not prove writes, free space, SSH authentication or token ACLs.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
slot_alias = <alias>
admin_cluster_census_complete = <boolean>
slot_absent = <boolean>
exact_lowest_bound_allocation_scope = <boolean>
D5_private_address_supplied = <boolean>
issuers_stopped_ops_count_zero = <boolean>
mint_render_exit = <exit-code>
public_bundle_digest = <non-secret-artifact-digest>
public_bundle_compared_privately = <boolean>
ops_env_FH_publication_matches = <boolean>
root_check_exit = <exit-code>
token_presence_only = <boolean>
launcher_keys_match = <boolean>
non_secret_change_sheet_comparison_accepted = <boolean>
secure_check_config_environment_gap_resolved = <boolean>
check_config_exit = <exit-code>
check_config_config_trust_custody_pins_admission = <boolean>
check_config_receipt_digest = <secret-free-receipt-digest>
bind_exit = <exit-code>
bound = <boolean>
token_GET_count = <count>
token_mutation_count = <count>
restricted_census_equals_admin = <boolean>
CA_SAN_match = <boolean>
W12_limits_match = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## L5

Every absence must be verified at capture, with every writer stopped. No secret backup or secret digest; L5 ceases to represent recovery as soon as a worker exists.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
all_writers_stopped = <boolean>
process_census_sudo_log_quiescent = <boolean>
worker_pool_empty = <boolean>
worker_range_absent = <boolean>
worker_count = <count>
journal_operation_count = <count>
native_run_record_count = <count>
worktree_count = <count>
lease_count = <count>
archive_boundary_complete_state_custody_Kanban = <boolean>
secret_and_capability_members_excluded = <boolean>
non_secret_manifest_digest = <non-secret-artifact-digest>
initial_empty_baseline_only = <boolean>
F4_capture_open = <boolean>
F5_restore_blocked = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## S1

Raw tools/list is deliberately full and does not prove resolver filtering. Each model call needs exact authorization; auth/quota/TLS/planner failures stop affected stages.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
scratch_probe_isolated_no_production_credentials = <boolean>
installed_Hermes_pin_match = <boolean>
profile_config_digest = <non-secret-artifact-digest>
resolved_allowlist_digest = <non-secret-artifact-digest>
resolved_names_exact = <boolean>
runner_destroy_snapshot_rollback_absent = <boolean>
protected_profile_empty_not_dispatched = <boolean>
forbidden_toolsets_hooks_plugins_absent = <boolean>
Hermes_ops_environment_names_absent = <boolean>
MCP_protocol_match = <boolean>
interpolation_include_deadlines_pass = <boolean>
pre_dispatch_reconnect_count = <count>
post_submission_replay_count = <count>
allowed_read_call_count = <count>
model_call_count = <count>
planner_runner_catalog_identity_scope_match = <boolean>
credential_helper_success_boolean_only = <boolean>
fallback_count = <count>
synthetic_marker_absent_public_output = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## S2

No scheduler fairness claim beyond tested load. Any missing planner, changed identity, duplicate dispatch or real ops call fails the stage.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
scratch_board_only_inert_capability = <boolean>
schemas_and_profiles_pinned = <boolean>
max_retries_zero = <boolean>
ordinary_first_failure_blocks = <boolean>
exit_75_requeues_same_identity = <boolean>
exit_75_failure_increment_count = <count>
exit_78_sticky_blocks = <boolean>
exit_zero_without_terminal_call_blocks = <boolean>
valid_terminal_call_and_exit_zero_pass = <boolean>
same_card_new_reviewer_run = <boolean>
review_returns_original_implementer = <boolean>
stale_wrong_run_refused = <boolean>
failure_counters_preserved_through_review = <boolean>
review_exit_75_78_cases_pass = <boolean>
planner_available_within_tested_load = <boolean>
concurrency_count = <count>
create_then_sticky_block_proven = <boolean>
runner_launch_count_while_blocked = <count>
unblock_separately_confirmed = <boolean>
redispatch_same_card_and_attempt = <boolean>
production_ops_call_count = <count>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## S0-L

This aggregate does not replace individual owner confirmations or L-step receipts; every live cell starts OPEN.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
L0_L0b_R0_receipts_accepted = <boolean>
L1_L1b_L2_L3_L4_L5_receipts_accepted = <boolean>
ACLs_privsep_expiry_accepted = <boolean>
template_config_artifacts_sanitation_accepted = <boolean>
installation_journal_v3_generation_one = <boolean>
slot_check_check_config_census_accepted = <boolean>
token_GET_count = <count>
token_mutation_count = <count>
empty_baseline_accepted = <boolean>
verifier_private_ACL_recomparison_pass = <boolean>
all_dependent_OPEN_cells_resolved = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## S3-a

Config requires either durable original ack plus exact readback or original vzconfig task plus exact readback. Missing clone/boot identity cannot be inferred from RUNNING or inventory.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
card_alias = <alias>
slot_alias = <alias>
template_alias = <alias>
before_create_attestation_owner_reviewer_accepted = <boolean>
bindings_enforce_exact_allocation = <boolean>
create_submission_count = <count>
clone_count = <count>
config_count = <count>
boot_count = <count>
clone_original_task_alias = <alias>
boot_original_task_alias = <alias>
clone_boot_original_task_validated_stopped_OK = <boolean>
config_ack_received_and_durable = <boolean>
config_original_task_present = <boolean>
config_original_task_alias_if_present = <alias>
config_original_task_validated_stopped_OK_if_present = <boolean>
config_exact_readback_match = <boolean>
node_kind_pool_tags_Key_Binding_match = <boolean>
running = <boolean>
start_count = <count>
D16_W12_residual_acceptance_record_checked = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## S3-b

All launch counts remain zero while held.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
card_alias = <alias>
create_readback_accepted = <boolean>
sticky_blocked = <boolean>
same_attempt = <boolean>
runner_run_count = <count>
start_count = <count>
harness_launch_count = <count>
unblock_not_granted = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## S3-c

This is a checkpoint, not a bulk-effect authorization. Each E/P stage has its own receipt below.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
slot_alias = <alias>
card_sticky_blocked = <boolean>
same_create_slot_boot_binding = <boolean>
G2_G3_merged_after_S0_R = <boolean>
all_E1a_E3a_effects_succeeded = <boolean>
E4_verified = <boolean>
E5_probed = <boolean>
P1_P2_P3_prepared = <boolean>
command_interface_gaps_resolved = <boolean>
start_count = <count>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## E1a

net0 inline/task semantics must be proven at R0. Original delegate identity comes from its own submission, never a task listing.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
effect_alias = <alias>
target_binding_boot_unchanged = <boolean>
intent_durable_before_submit = <boolean>
submission_count = <count>
exit = <exit-code>
H_exhausted_two_ECHILD = <boolean>
inline_completion_observed = <boolean>
delegate_task_applicable = <boolean>
delegate_original_task_alias_if_applicable = <alias>
delegate_terminal_stopped_OK_if_applicable = <boolean>
readback_H_exhausted = <boolean>
net0_exact_key_set_match = <boolean>
name_bridge_hwaddr_type_preserved = <boolean>
only_ip_gw_firewall_delta = <boolean>
pending_net0_change_absent = <boolean>
readback_match = <boolean>
settled_succeeded = <boolean>
slot_held = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## E1b

Exactly one group rule; config presence does not prove enforcement.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
effect_alias = <alias>
prior_E1a_succeeded = <boolean>
target_binding_boot_unchanged = <boolean>
intent_durable_before_submit = <boolean>
submission_count = <count>
exit = <exit-code>
H_exhausted_two_ECHILD = <boolean>
readback_H_exhausted = <boolean>
rule_count = <count>
rule_type_group = <boolean>
rule_action_matches_approved_group = <boolean>
rule_enabled = <boolean>
D_synchronous_config_match = <boolean>
enforcement_still_open = <boolean>
readback_match = <boolean>
settled_succeeded = <boolean>
slot_held = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## E1c

Only the exact guest firewall is enabled; no host/cluster enablement authority follows.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
effect_alias = <alias>
prior_E1b_succeeded = <boolean>
target_binding_boot_unchanged = <boolean>
intent_durable_before_submit = <boolean>
submission_count = <count>
exit = <exit-code>
H_exhausted_two_ECHILD = <boolean>
readback_H_exhausted = <boolean>
firewall_enabled = <boolean>
D_synchronous_config_match = <boolean>
enforcement_still_open = <boolean>
readback_match = <boolean>
settled_succeeded = <boolean>
slot_held = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## E2a

Secret check emits match/mismatch/refusal only. Never record secret length, digest or bytes; metadata evidence is separate from that result. Missing or mismatching evidence holds the slot.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
effect_alias = <alias>
kind_alias = host-key
all_earlier_effects_succeeded = <boolean>
target_binding_boot_unchanged = <boolean>
intent_durable_before_submit = <boolean>
submission_count = <count>
exit = <exit-code>
H_exhausted_two_ECHILD = <boolean>
G_exhausted_two_ECHILD = <boolean>
frame_validated_before_write = <boolean>
FH_destination_type_owner_mode_single_link_ok = <boolean>
readback_after_exited_H_G = <boolean>
readback_H_G_exhausted = <boolean>
secret_expected_bytes_compared_only_in_memory = <boolean>
secret_match = <boolean>
secret_value_digest_length_not_emitted = <boolean>
separate_private_metadata_evidence_accepted = <boolean>
host_private_key_presence_mode_ok = <boolean>
readback_match = <boolean>
settled_succeeded = <boolean>
slot_held = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## E2b

Keep raw metadata and keys private. For key-bearing files record comparison booleans, never public-key fingerprints, including hashes offered as substitute fingerprints.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
effect_alias = <alias>
kind_alias = host-key-pub
all_earlier_effects_succeeded = <boolean>
target_binding_boot_unchanged = <boolean>
intent_durable_before_submit = <boolean>
submission_count = <count>
exit = <exit-code>
H_exhausted_two_ECHILD = <boolean>
G_exhausted_two_ECHILD = <boolean>
frame_validated_before_write = <boolean>
FH_destination_type_owner_mode_single_link_ok = <boolean>
readback_after_exited_H_G = <boolean>
readback_H_G_exhausted = <boolean>
non_secret_readback_match = <boolean>
canonical_public_key_matches_expected = <boolean>
private_three_way_fingerprint_comparison_matches = <boolean>
readback_match = <boolean>
settled_succeeded = <boolean>
slot_held = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## E2c

Keep raw metadata and keys private. For key-bearing files record comparison booleans, never public-key fingerprints, including hashes offered as substitute fingerprints.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
effect_alias = <alias>
kind_alias = authorized-key
all_earlier_effects_succeeded = <boolean>
target_binding_boot_unchanged = <boolean>
intent_durable_before_submit = <boolean>
submission_count = <count>
exit = <exit-code>
H_exhausted_two_ECHILD = <boolean>
G_exhausted_two_ECHILD = <boolean>
frame_validated_before_write = <boolean>
FH_destination_type_owner_mode_single_link_ok = <boolean>
readback_after_exited_H_G = <boolean>
readback_H_G_exhausted = <boolean>
non_secret_readback_match = <boolean>
single_restrict_ops_public_key_matches = <boolean>
readback_match = <boolean>
settled_succeeded = <boolean>
slot_held = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## E2d

Keep raw metadata and keys private. For key-bearing files record comparison booleans, never public-key fingerprints, including hashes offered as substitute fingerprints.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
effect_alias = <alias>
kind_alias = run-agent-pins
all_earlier_effects_succeeded = <boolean>
target_binding_boot_unchanged = <boolean>
intent_durable_before_submit = <boolean>
submission_count = <count>
exit = <exit-code>
H_exhausted_two_ECHILD = <boolean>
G_exhausted_two_ECHILD = <boolean>
frame_validated_before_write = <boolean>
FH_destination_type_owner_mode_single_link_ok = <boolean>
readback_after_exited_H_G = <boolean>
readback_H_G_exhausted = <boolean>
non_secret_readback_match = <boolean>
strict_names_host_and_worker_binding_match = <boolean>
non_secret_file_digest = <non-secret-artifact-digest>
readback_match = <boolean>
settled_succeeded = <boolean>
slot_held = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## E2e

Secret check emits match/mismatch/refusal only. Never record secret length, digest or bytes; metadata evidence is separate from that result. Missing or mismatching evidence holds the slot.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
effect_alias = <alias>
kind_alias = harness-credential
all_earlier_effects_succeeded = <boolean>
target_binding_boot_unchanged = <boolean>
intent_durable_before_submit = <boolean>
submission_count = <count>
exit = <exit-code>
H_exhausted_two_ECHILD = <boolean>
G_exhausted_two_ECHILD = <boolean>
frame_validated_before_write = <boolean>
FH_destination_type_owner_mode_single_link_ok = <boolean>
readback_after_exited_H_G = <boolean>
readback_H_G_exhausted = <boolean>
secret_expected_bytes_compared_only_in_memory = <boolean>
secret_match = <boolean>
secret_value_digest_length_not_emitted = <boolean>
separate_private_metadata_evidence_accepted = <boolean>
D7_worker_tier_credential_ref_alias = <alias>
selected_credential_names_allowlisted = <boolean>
credential_presence_mode_ok = <boolean>
readback_match = <boolean>
settled_succeeded = <boolean>
slot_held = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## E3a

Typed unit predicates are boolean comparisons here. MainPID itself stays private; file metadata does not apply to this control kind. Worker-tools emits no listener boolean: E4/I7 is separate.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
effect_alias = <alias>
all_E2_effects_succeeded = <boolean>
target_binding_boot_unchanged = <boolean>
intent_durable_before_submit = <boolean>
submission_count = <count>
exit = <exit-code>
H_exhausted_two_ECHILD = <boolean>
G_exhausted_two_ECHILD = <boolean>
D_terminal_service_socket_predicates = <boolean>
service_loaded = <boolean>
service_enabled = <boolean>
service_active = <boolean>
service_running = <boolean>
service_result_success = <boolean>
service_Job_empty = <boolean>
service_MainPID_nonzero = <boolean>
socket_masked = <boolean>
socket_inactive = <boolean>
socket_Job_empty = <boolean>
socket_MainPID_not_queried = <boolean>
readback_H_G_exhausted = <boolean>
readback_match = <boolean>
E4_listener_binding_still_open = <boolean>
settled_succeeded = <boolean>
slot_held = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## E4

Three-way means minted/rendered bundle, platform Binding and installed key. Record only match booleans. Unit predicates do not establish listener ownership, loaded configuration, authentication or OS isolation.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
slot_alias = <alias>
enrolled_all_effects_succeeded = <boolean>
verify_exit = <exit-code>
H_G_and_applicable_D_proven = <boolean>
three_way_fingerprint_match = <boolean>
host_key_secret_byte_match = <boolean>
credential_secret_byte_match = <boolean>
secret_metadata_evidence_matches = <boolean>
I7_listener_to_service_MainPID_match = <boolean>
serving_binary_hash_and_argv_binding_match = <boolean>
loaded_config_include_bytes_bound = <boolean>
exact_Match_context_verified = <boolean>
sshd_T_complete_policy_pass = <boolean>
forced_command_only_no_alt_auth_key_source = <boolean>
no_TTY_forwarding_tunnel_env_rc = <boolean>
firewall_enforcement_proven = <boolean>
uid_OS_cgroup_mount_network_isolation_pass = <boolean>
I2_I4_I6_I9_actual_worker_rechecked = <boolean>
verified = <boolean>
slot_held = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## E5

Tail of an unused run must exit 1 without write; other command exits 2. Do not substitute status. PTY/forwarding need actual server-denial evidence, not local suppression by production -T/ClearAllForwardings. Missing diagnostic shapes block these probes.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
slot_alias = <alias>
verified = <boolean>
ops_exact_SSH_options_and_env_pinned = <boolean>
request_producing_PTY_forwarding_shapes_reviewed = <boolean>
tail_unused_submission_count = <count>
tail_unused_exit = <exit-code>
tail_unused_no_write = <boolean>
other_command_submission_count = <count>
other_command_exit = <exit-code>
PTY_submission_count = <count>
PTY_exit = <exit-code>
PTY_refused_by_server = <boolean>
forwarding_submission_count = <count>
forwarding_exit = <exit-code>
forwarding_refused_by_server = <boolean>
private_sshd_log_confirms_denials = <boolean>
harness_launch_count = <count>
all_four_pass = <boolean>
probe_secret_free_receipt_digest = <secret-free-receipt-digest>
record_probe_ok_prefix = <boolean>
record_probe_failed_prefix = <boolean>
record_probe_exit = <exit-code>
probed = <boolean>
slot_held = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## P1

Fixed F1 inbox publication versus P2 effect-named inbox is an unresolved helper integration gate. Never make a manual copy or invent a destination flag.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
effect_alias = <alias>
E5_probed = <boolean>
P1_named_inbox_integration_reviewed = <boolean>
intent_durable_before_submit = <boolean>
submission_count = <count>
exit = <exit-code>
H_G_exhausted = <boolean>
readback_after_H_G_exhausted = <boolean>
readback_H_G_exhausted = <boolean>
non_secret_bundle_digest = <non-secret-artifact-digest>
bundle_byte_count = <count>
file_type_owner_mode_single_link_ok = <boolean>
bundle_header_and_bound_match = <boolean>
readback_match = <boolean>
settled_succeeded = <boolean>
slot_held = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## P2

R5-N1 typed worktree identity: canonical, head_match, branch_match, clean and hooks_absent are booleans. Compare the actual path/ref/HEAD privately; never replace these typed fields with a path, branch or id. The original P1 effect identity must match the worker-tools grammar without truncation or relabeling.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
effect_alias = <alias>
P1_succeeded = <boolean>
original_bundle_effect_identity_validated = <boolean>
effective_run_account_matches = <boolean>
zero_worktree_frame = <boolean>
intent_durable_before_submit = <boolean>
submission_count = <count>
exit = <exit-code>
H_G_exhausted = <boolean>
readback_after_H_G_exhausted = <boolean>
readback_H_G_exhausted = <boolean>
canonical = <boolean>
head_match = <boolean>
branch_match = <boolean>
clean = <boolean>
hooks_absent = <boolean>
repository_linkage_and_top_level_match = <boolean>
core_worktree_unset_or_expected = <boolean>
alternates_absent = <boolean>
Git_fixed_environment_no_background_maintenance = <boolean>
readback_match = <boolean>
settled_succeeded = <boolean>
slot_held = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## P3

Objective is explicitly non-secret. Length/digest are permitted for it; no such fields may be used for a credential. G3 must resolve harness commit and collection treatment.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
effect_alias = <alias>
P2_succeeded = <boolean>
effective_run_account_matches = <boolean>
intent_durable_before_submit = <boolean>
submission_count = <count>
exit = <exit-code>
H_G_exhausted = <boolean>
readback_after_H_G_exhausted = <boolean>
readback_H_G_exhausted = <boolean>
canonical_worktree_linkage_match = <boolean>
objective_nonempty_UTF8_no_NUL = <boolean>
objective_mode_private = <boolean>
objective_length_count = <count>
objective_digest = <non-secret-artifact-digest>
untracked = <boolean>
excluded = <boolean>
clean = <boolean>
harness_collection_objective_policy_reviewed = <boolean>
readback_match = <boolean>
settled_succeeded = <boolean>
slot_prepared = <boolean>
slot_held = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## S3-d

Start readback binds the original operation. UNKNOWN uses original reconcile_run reads, never a second start; after first launch there is no helper/root provisioning.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
card_alias = <alias>
run_alias = <alias>
prepared_receipts_accepted = <boolean>
unblock_exactly_confirmed = <boolean>
same_card_attempt_redispatched = <boolean>
start_submission_count = <count>
harness_launch_count = <count>
request_digest = <non-secret-artifact-digest>
protocol_version_count = <count>
attempt_count = <count>
request_worker_host_base_harness_objective_budget_binding_match = <boolean>
native_sequence_provenance_match = <boolean>
record_consumed_exit = <exit-code>
consumed = <boolean>
post_launch_helper_provisioning_count = <count>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## S3-e

One native collect and one independent publication, under the original collect key. Count actual chunks; collect_run reads custody. No result means held, not an empty substitute receipt.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
card_alias = <alias>
run_alias = <alias>
terminal_confirmed = <boolean>
quiescent = <boolean>
live_process_count = <count>
original_collect_identity_preserved = <boolean>
retain_submission_count = <count>
native_collect_count = <count>
chunk_count = <count>
custody_publication_count = <count>
collect_readback_count = <count>
receipt_binding_all_fields_match = <boolean>
receipt_length_count = <count>
receipt_digest = <non-secret-artifact-digest>
bundle_length_count = <count>
bundle_digest = <non-secret-artifact-digest>
independent_custody_revalidated = <boolean>
reservation_quota_and_margin_accepted = <boolean>
native_lease_still_held = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## S3-f

The worker need only be inaccessible to the verifier; source deletion/destruction is unnecessary and not authorized. A worker-local path or matching hash alone is insufficient.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
run_alias = <alias>
read_only_copy_authorized = <boolean>
worker_inaccessible_to_verifier = <boolean>
empty_private_verification_repository = <boolean>
network_disabled_alternates_hooks_config_absent = <boolean>
bundle_verify_exit = <exit-code>
reviewed_ref_import_count = <count>
base_commit_exists_exit = <exit-code>
result_commit_exists_exit = <exit-code>
base_is_ancestor_exit = <exit-code>
fsck_full_exit = <exit-code>
length_count = <count>
bundle_digest = <non-secret-artifact-digest>
length_digest_equal_original_receipt = <boolean>
independent_base_result_objects_proven = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## S3-g / aggregate S3

S3 receipt wording (R5-N1): P2 readback is typed worktree identity: canonical under the roots, HEAD equals the approved base, symbolic-ref equals the approved branch, clean no-optional-locks status and hooks absent. Record these as P2 boolean fields above, never paths or ids. Require clone/config/boot/start/harness/collect/publication each one, destroy zero, actual N chunks and empty UNKNOWN list.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
card_alias = <alias>
slot_alias = <alias>
run_alias = <alias>
clone_count = <count>
config_count = <count>
boot_count = <count>
start_count = <count>
harness_launch_count = <count>
native_collect_count = <count>
chunk_count = <count>
publication_count = <count>
destroy_count = <count>
original_clone_boot_tasks_validated = <boolean>
config_original_ack_or_task_and_exact_readback_match = <boolean>
all_existing_original_task_logs_checked = <boolean>
no_destroy_task_exists = <boolean>
all_helper_intents_exited_H_G_D_readbacks_settled_succeeded = <boolean>
three_way_fingerprint_match = <boolean>
E5_tail_unused_exit = <exit-code>
E5_other_command_exit = <exit-code>
E5_PTY_refusal = <boolean>
E5_forwarding_refusal = <boolean>
P1_non_secret_bundle_digest = <non-secret-artifact-digest>
P2_canonical = <boolean>
P2_head_match = <boolean>
P2_branch_match = <boolean>
P2_clean = <boolean>
P2_hooks_absent = <boolean>
P3_objective_length_count = <count>
P3_objective_digest = <non-secret-artifact-digest>
P3_untracked_excluded_clean = <boolean>
request_digest = <non-secret-artifact-digest>
receipt_length_count = <count>
receipt_digest = <non-secret-artifact-digest>
retained_bundle_length_count = <count>
retained_bundle_digest = <non-secret-artifact-digest>
independent_import_proof_accepted = <boolean>
no_release_or_attempt_two_or_further_guest_execution = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## Rotation

Use one copy per credential; mark inapplicable checks with an alias in the common list, never as passed. Host keys are never rotated. No rollback is specified; failed/interrupted history preserves its key. Routine rotation must not delay emergency controls.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
credential_alias = <alias>
old_credential_alias = <alias>
new_credential_alias = <alias>
rotation_trigger_expiry_or_policy = <boolean>
all_issuers_stopped = <boolean>
ops_process_count = <count>
sudo_log_quiescent = <boolean>
unknown_count_before_rotation = <count>
open_lifecycle_task_count = <count>
new_token_old_task_visibility_proven_if_needed = <boolean>
root_config_FH_staging_and_stopped_reader_replace = <boolean>
root_check_exit = <exit-code>
secure_check_config_environment_gap_resolved = <boolean>
check_config_exit = <exit-code>
census_read_count = <count>
I3_I4_reaccepted_if_token_rotation = <boolean>
owner_verifier_change_sheet_accepted = <boolean>
old_credential_revocation_confirmed = <boolean>
old_token_log_line_count_after_revocation = <count>
SSH_key_new_slots_only_no_live_holder = <boolean>
CA_out_of_band_fingerprint_match_and_SAN = <boolean>
harness_new_workers_only_E4_presence_mode = <boolean>
host_key_rotation_count = <count>
D12_separate_key_destruction_authorization_if_applicable = <boolean>
D12_all_prior_effects_succeeded_if_applicable = <boolean>
D12_store_absence_readback_if_applicable = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## Emergency controls

No worker firewall/stop recipe is supplied; existing sessions and UNKNOWN effects require a separate reviewed procedure. Each emergency action still requires exact owner confirmation.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
token_alias = PVE-TOKEN-A
credential_alias = <alias>
each_action_exactly_confirmed = <boolean>
PVE_revocation_submissions = <count>
PVE_revocation_original_readback_match = <boolean>
gateway_dispatcher_ops_stopped = <boolean>
issuer_process_count = <count>
provider_revocation_submissions = <count>
provider_revocation_original_readback_match = <boolean>
quiescence_not_used_to_delay_immediate_controls = <boolean>
D16_no_worker_procedure_acknowledged = <boolean>
inflight_outcomes_held_without_replay = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```

## Failure / retained hold

No recovery, helper reconcile, retry, synthetic ack/task/custody, secret restore or reservation escape is authorized. Audit raw logs remain private.

```text
stage_alias = <alias>
operator_role_alias = owner
verifier_role_alias = Antigravity
target_alias = <alias>
credential_reference_aliases = [<alias>]
UTC_start = <timestamp>
UTC_end = <timestamp>
owner_confirmation_reference_alias = <alias>
exact_confirmation_verified = <boolean>
private_identity_mapping_alias = <alias>
intent_reference_alias = <alias>
intent_durable_UTC = <timestamp>
original_platform_or_store_record_aliases = [<alias>]
readback_UTC = <timestamp>
original_effect_alias = <alias>
failure_alias = <alias>
platform_original_identity_readback_available = <boolean>
helper_failed_or_interrupted = <boolean>
slot_held = <boolean>
keys_stages_events_reservations_preserved = <boolean>
retry_count = <count>
relabel_count = <count>
prestart_destroy_count = <count>
old_temporary_files_not_reused = <boolean>
audit_sources_reviewed_without_secret_export = <boolean>
F4_capture_open = <boolean>
F5_restore_blocked = <boolean>
held_slot_recovery_open = <boolean>
pass = <boolean>
fail = <boolean>
blocked = <boolean>
not_run = <boolean>
unknown_items = [<original-operation-or-evidence-alias>]
unknown_count = <count>
inapplicable_check_aliases = [<alias>]
verifier_sign_off_alias = <alias>
verifier_sign_off_UTC = <timestamp>
verifier_accepts_claim_within_scope = <boolean>
not_recorded_here = [secret-values, secret-file-digests, secret-lengths, raw-private-evidence,
  real-addresses-hostnames, numeric-guest-ids, token-id, public-key-fingerprints,
  account-emails, private-paths, raw-commands]
```
