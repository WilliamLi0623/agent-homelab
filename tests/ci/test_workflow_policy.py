"""Offline regression and mutation tests for the shared CI policy checker."""
import importlib.util
from pathlib import Path
import sys
import unittest

ROOT = Path(__file__).resolve().parents[2]
sys.dont_write_bytecode = True
SPEC = importlib.util.spec_from_file_location("ci_policy", ROOT / "scripts/check-ci-runner-policy.py")
POLICY = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(POLICY)


def parse(text):
    reader = POLICY.BlockYAML(text)
    result = reader.block()
    if reader.peek() is not None:
        raise POLICY.PolicyError("trailing YAML")
    return result


class PolicyRegressionTests(unittest.TestCase):
    def test_five_job_inventory_and_no_legacy_race_shapes(self):
        import copy
        workflow = parse((ROOT / '.github/workflows/ci.yml').read_text())
        self.assertEqual(set(workflow['jobs']),
                         {'light', 'go', 'race', 'python-contracts', 'required'})
        POLICY.check(workflow)
        matrix = copy.deepcopy(workflow)
        matrix['jobs']['race']['strategy'] = {
            'fail-fast': 'false',
            'matrix': {'include': [{'scope': 'supported ops, bridge and scorer'}]},
        }
        aggregator = copy.deepcopy(workflow)
        aggregator['jobs']['race']['steps'] = [{
            'name': 'Require supported ops, bridge and scorer race suites to succeed',
            'env': {'RACE_RESULT': '${{ needs.race-packages.result }}'},
            'shell': POLICY.SHELL,
            'run': 'test "$RACE_RESULT" = success',
        }]
        for label, candidate in (('matrix', matrix), ('aggregator', aggregator)):
            with self.subTest(shape=label), self.assertRaises(POLICY.PolicyError):
                POLICY.check(candidate)

    def test_python_sharding_timeout_and_failure_bypasses_are_rejected(self):
        import copy
        workflow = parse((ROOT / '.github/workflows/ci.yml').read_text())
        job = workflow['jobs']['python-contracts']
        self.assertEqual(job['timeout-minutes'], '25')
        self.assertEqual(job['steps'][-1]['name'], 'Test ci contracts')
        self.assertEqual(job['steps'][-1]['run'].strip(),
                         '\"$RUNNER_TEMP/wp9-python/bin/python\" scripts/run-python-contracts.py')
        for timeout in ('20', '9', '0', '${{ 25 }}', None):
            candidate = copy.deepcopy(workflow)
            fields = candidate['jobs']['python-contracts']
            if timeout is None:
                del fields['timeout-minutes']
            else:
                fields['timeout-minutes'] = timeout
            with self.subTest(timeout=timeout), self.assertRaises(POLICY.PolicyError):
                POLICY.check(candidate)
        for suffix in (' || true', ' &\nwait', '\nexit 0'):
            candidate = copy.deepcopy(workflow)
            candidate['jobs']['python-contracts']['steps'][-1]['run'] += suffix
            with self.subTest(suffix=suffix), self.assertRaises(POLICY.PolicyError):
                POLICY.check(candidate)

    def test_python_helper_mutants_and_unassigned_modules_are_rejected(self):
        from mutation_sweep import python_contract_results
        results = python_contract_results()
        cases = {result['case'] for result in results}
        for name in ('remove-subreaper', 'kill-only-process-group', 'swallow-interrupted-spawn',
                     'drop-post-exit-descendant-sweep', 'skip-nested-inventory', 'skip-one-suite-inventory',
                     'signal-non-direct-child', 'skip-child-verification', 'skip-start-time-verification',
                     'skip-ppid-verification', 'drop-loop-until-echild', 'no-cleanup-deadline',
                     'no-cleanup-pass-limit', 'restore-proc-join'):
            self.assertIn('python-contracts/helper/' + name, cases)
        for suite in ('ci', 'profiles', 'provisioning', 'contracts'):
            self.assertIn('python-contracts/unassigned-module/' + suite + '/nested/test_unassigned.py', cases)
        self.assertTrue(all(result['rejected'] for result in results), results)

    def test_openssh_script_mutations_are_effective_and_rejected(self):
        import copy
        from mutation_sweep import openssh_script_mutations, yaml
        workflow = parse((ROOT / '.github/workflows/ci.yml').read_text())
        script = workflow['jobs']['go']['steps'][3]['run']
        seen = set()
        for name, changed in openssh_script_mutations(script):
            self.assertNotIn(name, seen)
            seen.add(name)
            with self.subTest(mutation=name):
                self.assertNotEqual(script.strip(), changed.strip())
                candidate = copy.deepcopy(workflow)
                candidate['jobs']['go']['steps'][3]['run'] = changed
                with self.assertRaises(POLICY.PolicyError):
                    POLICY.check(parse(yaml(candidate)))
        # Prevent accidental loss of the R1/R2 mutation families even when the
        # baseline script and its exact contract are updated together.
        required = {
            f'capture/{variable}/{change}'
            for variable in ('workspace', 'resolved')
            for change in ('delimiter', 'sentinel-append', 'sentinel-change',
                           'sentinel-strip', 'sentinel-strip-wrong',
                           'resolver-status', 'failure-test')
        } | {
            f'line-break/{boundary}/{change}'
            for boundary in ('raw-workspace', 'resolved-workspace', 'resolved-tool')
            for change in ('newline', 'carriage-return', 'branch', 'failure')
        } | {'file/remove', 'executable/remove', 'workspace/remove-directory-test'}
        self.assertTrue(required <= seen, required - seen)

    def test_path_based_openssh_check_is_rejected(self):
        workflow = parse((ROOT / '.github/workflows/ci.yml').read_text())
        workflow['jobs']['go']['steps'][3]['run'] = (
            'for tool in ssh ssh-keygen; do\n'
            '  if ! command -v "$tool" >/dev/null 2>&1; then\n'
            "    printf 'Missing required test dependency: %s is not in PATH; "
            'runner image must provide openssh-client.\\n\' "$tool" >&2\n'
            '    exit 1\n'
            '  fi\n'
            'done')
        with self.assertRaisesRegex(POLICY.PolicyError, 'contract'):
            POLICY.check(workflow)

    def test_old_openssh_installation_is_rejected(self):
        from mutation_sweep import OLD_OPENSSH_SCRIPT
        workflow = parse((ROOT / '.github/workflows/ci.yml').read_text())
        workflow['jobs']['go']['steps'][3] = {
            'name': 'Install OpenSSH test dependency',
            'shell': POLICY.SHELL, 'run': OLD_OPENSSH_SCRIPT}
        with self.assertRaisesRegex(POLICY.PolicyError, 'privilege escalation or system package'):
            POLICY.check(workflow)

    def test_privileged_scripts_in_every_job_are_rejected(self):
        import copy
        import tempfile
        from mutation_sweep import PRIVILEGED_SCRIPTS, INDIRECT_PRIVILEGED_SCRIPTS, yaml
        for source in (ROOT / '.github/workflows/ci.yml', ROOT / 'tests/ci/fixtures/safe.yml'):
            baseline = parse(source.read_text())
            with tempfile.TemporaryDirectory() as tmp:
                path = Path(tmp) / 'workflow.yml'
                for job, fields in baseline['jobs'].items():
                    for index, step in enumerate(fields['steps']):
                        if 'run' not in step:
                            continue
                        for script in PRIVILEGED_SCRIPTS + INDIRECT_PRIVILEGED_SCRIPTS:
                            with self.subTest(source=source.name, job=job, step=index, script=script):
                                candidate = copy.deepcopy(baseline)
                                candidate['jobs'][job]['steps'][index]['run'] = script
                                path.write_text(yaml(candidate))
                                diagnostic = ('privilege escalation or system package'
                                              if script in PRIVILEGED_SCRIPTS else
                                              'privilege escalation or system package|contract|pinned')
                                with self.assertRaisesRegex(POLICY.PolicyError, diagnostic):
                                    POLICY.check_path(path)

    def test_privileged_scripts_in_other_workflows_are_rejected(self):
        import tempfile
        from mutation_sweep import PRIVILEGED_SCRIPTS, yaml
        baseline = (ROOT / '.github/workflows/ci.yml').read_text()
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp) / '.github/workflows'
            directory.mkdir(parents=True)
            main = directory / 'ci.yml'
            main.write_text(baseline)
            for suffix in ('.yml', '.yaml'):
                other = directory / ('other' + suffix)
                for script in PRIVILEGED_SCRIPTS:
                    with self.subTest(suffix=suffix, script=script):
                        other.write_text(yaml({'jobs': {'other': {'steps': [{'run': script}]}}}))
                        with self.assertRaisesRegex(POLICY.PolicyError, 'unreviewed workflow'):
                            POLICY.check_path(main)
                        with self.assertRaisesRegex(POLICY.PolicyError, 'privilege escalation or system package'):
                            POLICY.check_path(other)
                other.unlink()

    def test_command_rule_uses_whole_words(self):
        # Exercise the token rule separately from exact script pinning, which
        # still refuses these unreviewed commands in an actual workflow.
        POLICY.check_run_scripts({'jobs': {'synthetic': {'steps': [{
            'run': 'echo sudokus sudoers pseudo_sudo aptitude dpkg_query suit'}]}}})

    def test_all_forbidden_spellings_before_contract_comparison(self):
        # These are policy inputs only. Never execute the synthetic commands.
        for command in ('sudo', 'apt', 'apt-get', 'dpkg', 'snap', 'doas', 'su', 'pkexec'):
            for spelling in (command, command.upper(), '/usr/bin/' + command,
                             command[:1] + "''" + command[1:],
                             command[:1] + '\\\n' + command[1:],
                             '\\'.join(command)):
                with self.subTest(spelling=spelling), self.assertRaisesRegex(
                        POLICY.PolicyError, 'privilege escalation or system package'):
                    POLICY.check_run_scripts({'run': spelling + ' -c true'})

    def test_fork_guard_alone_is_not_trust(self):
        text = """on: pull_request
permissions:
  contents: read
jobs:
  go:
    if: github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository
    runs-on: [self-hosted, Linux, X64]
    steps:
      - run: echo synthetic
"""
        with self.assertRaises(POLICY.PolicyError):
            POLICY.check(parse(text))

    def test_baseline_security_mutations_are_rejected(self):
        baseline = (ROOT / ".github/workflows/ci.yml").read_text()
        mutations = {
            "missing permissions": baseline.replace("permissions:\n  contents: read\n", ""),
            "write permission": baseline.replace("contents: read", "contents: write"),
            "persist credentials": baseline.replace("persist-credentials: false", "persist-credentials: true"),
            "unpinned action": baseline.replace("actions/checkout@11d5960a326750d5838078e36cf38b85af677262", "actions/checkout@v4"),
            "unknown action": baseline.replace("actions/checkout@", "synthetic/unchecked@"),
            "secret context": baseline.replace("GOFLAGS: -mod=readonly", "GOFLAGS: ${{ secrets.SYNTHETIC }}"),
            "new job": baseline + "\n  surprise:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo synthetic\n",
        }
        for name, text in mutations.items():
            with self.subTest(name=name), self.assertRaises(POLICY.PolicyError):
                POLICY.check(parse(text))


# Independent small expression interpreter for behavioral tests of the ACTUAL
# job expressions. Never eval() workflow text or derive expected results from the
# policy guard constant. Only the expression subset used here is implemented.
def evaluate(text, context):
    import re
    text = text.strip()
    if text.startswith('${{'):
        text = text[3:-2].strip()
    pattern = re.compile(r"\s*('(?:[^']|'')*'|[A-Za-z_][A-Za-z0-9_.-]*|&&|\|\||==|!=|[!(),])")
    tokens = []
    while text:
        match = pattern.match(text)
        if match is None:
            raise AssertionError('unsupported test expression')
        tokens.append(match[1])
        text = text[match.end():].lstrip()
    position = 0

    def atom():
        nonlocal position
        token = tokens[position]
        position += 1
        if token == '!':
            return not atom()
        if token == '(':
            result = logical_or()
            assert tokens[position] == ')'
            position += 1
            return result
        if token.startswith("'"):
            return token[1:-1].replace("''", "'")
        if token in ('true', 'false'):
            return token == 'true'
        if position < len(tokens) and tokens[position] == '(':
            position += 1
            args = []
            if tokens[position] != ')':
                args.append(logical_or())
                while tokens[position] == ',':
                    position += 1
                    args.append(logical_or())
            assert tokens[position] == ')'
            position += 1
            if token == 'contains':
                return str(args[1]).lower() in str(args[0]).lower()
            if token == 'format':
                return args[0].format(*args[1:])
            if token == 'always':
                return True
            if token == 'cancelled':
                return context.get('workflow.cancelled', False)
            raise AssertionError('unknown function')
        return context.get(token, '')

    def equality():
        nonlocal position
        result = atom()
        while position < len(tokens) and tokens[position] in ('==', '!='):
            operator = tokens[position]
            position += 1
            other = atom()
            result = (str(result).lower() == str(other).lower()) == (operator == '==')
        return result

    def logical_and():
        nonlocal position
        result = equality()
        while position < len(tokens) and tokens[position] == '&&':
            position += 1
            other = equality()
            result = bool(result) and bool(other)
        return result

    def logical_or():
        nonlocal position
        result = logical_and()
        while position < len(tokens) and tokens[position] == '||':
            position += 1
            other = logical_and()
            result = bool(result) or bool(other)
        return result

    result = logical_or()
    assert position == len(tokens)
    return bool(result)


def event_context(**overrides):
    context = {
        'vars.CI_TRUSTED_ACTORS': 'synthetic-owner,synthetic-second',
        'github.actor': 'synthetic-owner',
        'github.triggering_actor': 'synthetic-owner',
        'github.event_name': 'pull_request',
        'github.repository': 'synthetic/project',
        'github.event.pull_request.head.repo.full_name': 'synthetic/project',
        'github.event.pull_request.base.repo.full_name': 'synthetic/project',
        'github.event.pull_request.author_association': 'OWNER',
        'github.ref': 'refs/pull/1/merge',
    }
    context.update(overrides)
    return context


class WorkflowPolicyTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.source = (ROOT / '.github/workflows/ci.yml').read_text()

    def setUp(self):
        self.workflow = parse(self.source)

    def reject(self, workflow):
        with self.assertRaises(POLICY.PolicyError):
            POLICY.check(workflow)


    def test_all_eight_review_survivors(self):
        import copy
        mutations = {}
        for job in ('go', 'light', 'race'):
            def dependency(w, job=job):
                w['jobs'][job]['needs'] = 'race'
            def noexec(w, job=job):
                w['jobs'][job].setdefault('env', {})['SHELLOPTS'] = 'noexec'
            mutations['needs_skipped_' + job] = dependency
            mutations['noexec_job_' + job] = noexec
        for key, value in (('SHELLOPTS', 'noexec'), ('BASH_ENV', './synthetic-skip.sh')):
            def environment(w, key=key, value=value):
                step = next(s for s in w['jobs']['go']['steps']
                            if 'check-ci-runner-policy.sh' in s.get('run', ''))
                step.setdefault('env', {})[key] = value
            mutations['policy_step_' + ('shellopts' if key == 'SHELLOPTS' else 'bash_env')] = environment
        self.assertEqual(len(mutations), 8)
        for name, mutate in mutations.items():
            with self.subTest(name=name):
                w = copy.deepcopy(self.workflow)
                mutate(w)
                self.reject(w)

    def test_required_aggregate_contract_and_native_results(self):
        import itertools
        import os
        import shlex
        import subprocess
        jobs = self.workflow['jobs']
        aggregate = jobs['required']
        self.assertEqual(aggregate['name'], 'CI required result')
        self.assertEqual(set(aggregate['needs']), set(jobs) - {'required'})
        self.assertEqual(aggregate['if'], 'always()')
        self.assertEqual(aggregate['permissions'], {'contents': 'none'})
        self.assertEqual(aggregate['runs-on'], ['self-hosted', 'Linux', 'X64'])
        self.assertEqual(len(aggregate['steps']), 1)
        step = aggregate['steps'][0]
        self.assertEqual(step['env'], {
            'LIGHT_RESULT': '${{ needs.light.result }}',
            'FULL': '${{ needs.light.outputs.full }}',
            'GO': '${{ needs.go.result }}',
            'RACE': '${{ needs.race.result }}',
            'PYTHON': '${{ needs.python-contracts.result }}',
        })
        self.assertNotIn('${{', step['run'])
        heavy = ('GO', 'RACE', 'PYTHON')
        expected = dict.fromkeys(('LIGHT_RESULT', *heavy), 'success')

        def execute(results):
            return subprocess.run(shlex.split(step['shell'])[:-1] + ['-c', step['run']],
                                  env={'PATH': os.defpath, **results},
                                  capture_output=True, timeout=5).returncode

        for full in ('true', 'false'):
            baseline = dict(expected, FULL=full)
            self.assertEqual(execute(baseline), 0)
            for job in expected:
                for result in ('success', 'skipped', 'failure', 'cancelled', '', 'unknown',
                               "success'; exit 0 #", '$(exit 0)'):
                    accepted = result == 'success' or (job in heavy and full == 'false' and result == 'skipped')
                    with self.subTest(full=full, job=job, result=result):
                        self.assertEqual(execute(dict(baseline, **{job: result})) == 0, accepted)
                missing = dict(baseline)
                del missing[job]
                self.assertNotEqual(execute(missing), 0)
            # Every combination of heavy success/skip, plus a bad light/scope
            # result while *all* heavy workers were skipped.
            for skipped in itertools.product(('success', 'skipped'), repeat=len(heavy)):
                results = dict(baseline, **dict(zip(heavy, skipped)))
                self.assertEqual(execute(results) == 0, full == 'false' or 'skipped' not in skipped)
            self.assertNotEqual(execute(dict(baseline, **dict.fromkeys(heavy, 'skipped'),
                                             LIGHT_RESULT='skipped')), 0)
        for full in ('', 'garbage', 'FALSE', 'True', 'false\n', '0', 'true; exit 0'):
            with self.subTest(full=full):
                self.assertNotEqual(execute(dict(expected, FULL=full)), 0)
        self.assertNotEqual(execute(expected), 0)

    def test_every_worker_has_pinned_dag_and_status_condition(self):
        import copy
        heavy = ('go', 'race', 'python-contracts')
        expected = {'light': [], **dict.fromkeys(heavy, 'light')}
        for job, needs in expected.items():
            fields = self.workflow['jobs'][job]
            self.assertEqual(fields.get('needs', []), needs)
            self.assertIn('always()', fields['if'])
            for full in ('true', 'false', '', 'unknown'):
                for dependency_result in ('success', 'failure', 'cancelled', 'skipped', ''):
                    with self.subTest(job=job, full=full, dependency_result=dependency_result):
                        self.assertEqual(evaluate(fields['if'], event_context(**{
                            'needs.light.outputs.full': full,
                            'needs.light.result': dependency_result})),
                            not (job in heavy and full == 'false'))
            for dependency in self.workflow['jobs']:
                if dependency == needs:
                    continue
                w = copy.deepcopy(self.workflow)
                w['jobs'][job]['needs'] = dependency
                with self.subTest(job=job, dependency=dependency):
                    self.reject(w)

    def test_scope_contract_and_scope_only_keys(self):
        import copy
        scope = self.workflow['jobs']['light']
        self.assertEqual(scope['name'], 'CI scope and light checks')
        self.assertEqual(scope['runs-on'], ['self-hosted', 'Linux', 'X64'])
        self.assertEqual(scope['permissions'], {'contents': 'read'})
        self.assertEqual(scope['timeout-minutes'], '45')
        self.assertEqual(scope['outputs'], {'full': '${{ steps.decide.outputs.full }}'})
        self.assertEqual(scope['steps'][0]['with'], {
            'ref': '${{ github.event.pull_request.head.sha || github.sha }}',
            'fetch-depth': '0', 'persist-credentials': 'false'})
        self.assertEqual(scope['steps'][2]['id'], 'decide')
        self.assertEqual(scope['steps'][2]['env'], {
            'EVENT_NAME': '${{ github.event_name }}', 'BASE_REF': '${{ github.base_ref }}'})
        for job in self.workflow['jobs']:
            for key, value in (('outputs', {'full': 'false'}),
                               ('outputs', {'full': '${{ steps.decide.outputs.full }}', 'extra': 'true'})):
                w = copy.deepcopy(self.workflow)
                w['jobs'][job][key] = value
                with self.subTest(job=job, key=key):
                    self.reject(w)
            for i in range(len(self.workflow['jobs'][job]['steps'])):
                w = copy.deepcopy(self.workflow)
                w['jobs'][job]['steps'][i]['id'] = 'unreviewed'
                with self.subTest(job=job, step=i):
                    self.reject(w)
        for key, values in (('outputs', ({}, {'full': 'false'}, None)),
                            ('runs-on', ('ubuntu-latest', 'ubuntu-24.04',
                                         '${{ matrix.runner }}')),
                            ('permissions', ({'contents': 'none'},)),
                            ('timeout-minutes', ('2', '10'))):
            for value in values:
                w = copy.deepcopy(self.workflow)
                w['jobs']['light'][key] = value
                self.reject(w)
        self.assertEqual((ROOT / 'tests/ci/fixtures/safe.yml').read_bytes(),
                         (ROOT / '.github/workflows/ci.yml').read_bytes())

    def test_policy_first_validation_unconditional_and_shell_pinned(self):
        import copy
        steps = self.workflow['jobs']['go']['steps']
        self.assertTrue(steps[0]['uses'].startswith('actions/checkout@'))
        self.assertIn('check-ci-runner-policy.sh', steps[1].get('run', ''))
        self.assertNotIn('if', steps[1])
        self.assertIn(' -p ', steps[1]['shell'])
        for condition in ('always()', 'false', 'true'):
            w = copy.deepcopy(self.workflow)
            w['jobs']['go']['steps'][1]['if'] = condition
            self.reject(w)

    def test_native_wrapper_refuses_inherited_shell_environment(self):
        import os
        import subprocess
        import tempfile
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp) / 'unsafe.yml'
            target.write_text(self.source.replace('    if: >-', '    unsafe-if: >-', 1))
            startup = Path(tmp) / 'synthetic-startup.sh'
            marker = Path(tmp) / 'startup-ran'
            startup.write_text('touch "' + str(marker) + '"\nexit 0\n')
            wrapper = ROOT / 'scripts/check-ci-runner-policy.sh'
            for invocation in ([str(wrapper)], ['/bin/bash', '-p', str(wrapper)]):
                for values in ({}, {'SHELLOPTS': 'noexec'}, {'BASH_ENV': str(startup)},
                               {'SHELLOPTS': 'noexec', 'BASH_ENV': str(startup)}):
                    with self.subTest(invocation=invocation, environment=list(values)):
                        process = subprocess.run(invocation + [str(target)],
                            env={'PATH': os.defpath, **values}, capture_output=True, text=True)
                        self.assertNotEqual(process.returncode, 0)
                        self.assertIn('FAIL:', process.stderr)
                        self.assertFalse(marker.exists())
                        if values:
                            self.assertIn('unsafe inherited environment', process.stderr)
                            safe = subprocess.run(invocation + [str(ROOT / '.github/workflows/ci.yml')],
                                env={'PATH': os.defpath, **values}, capture_output=True, text=True)
                            self.assertNotEqual(safe.returncode, 0)
                            self.assertIn('unsafe inherited environment', safe.stderr)

    def test_actual_workflow_and_on_key(self):
        self.assertIn('on', self.workflow)
        self.assertNotIn(True, self.workflow)
        POLICY.check_path(ROOT / '.github/workflows/ci.yml')

    def test_every_job_declares_a_bounded_literal_timeout(self):
        for job, fields in self.workflow['jobs'].items():
            with self.subTest(job=job):
                timeout = fields['timeout-minutes']
                self.assertRegex(timeout, r'^[1-9][0-9]*$')
                self.assertLessEqual(int(timeout), {'light': 45, 'go': 35, 'race': 40, 'python-contracts': 25, 'required': 2}[job])
                if job == 'python-contracts':
                    # The previous ten-minute limit expired during provisioning.
                    self.assertGreaterEqual(int(timeout), 15)

    def test_missing_job_timeouts_are_rejected(self):
        import copy
        for job in self.workflow['jobs']:
            with self.subTest(job=job):
                candidate = copy.deepcopy(self.workflow)
                del candidate['jobs'][job]['timeout-minutes']
                self.reject(candidate)

    def test_python_contracts_timeout_regressions_are_rejected(self):
        import copy
        for timeout in ('10', '14', '26', '1.5', 'true', '${{ 20 }}', None):
            with self.subTest(timeout=timeout):
                candidate = copy.deepcopy(self.workflow)
                candidate['jobs']['python-contracts']['timeout-minutes'] = timeout
                self.reject(candidate)

    def test_race_timeout_budget_has_headroom_and_upper_bounds(self):
        import shlex
        for source in (ROOT / '.github/workflows/ci.yml', ROOT / 'tests/ci/fixtures/safe.yml'):
            with self.subTest(source=source):
                job = parse(source.read_text())['jobs']['race']
                flags = [arg for arg in shlex.split(job['steps'][-1]['run'])
                         if arg.startswith('-timeout=')]
                self.assertEqual(len(flags), 1)
                self.assertRegex(flags[0], r'^-timeout=[1-9][0-9]*m$')
                test_minutes = int(flags[0].removeprefix('-timeout=')[:-1])
                # The supplied CI evidence hit 600 seconds; require at least
                # 100% headroom and retain a finite, reviewed upper bound.
                self.assertGreaterEqual(test_minutes, 20)
                self.assertLessEqual(test_minutes, 30)
                self.assertRegex(job['timeout-minutes'], r'^[1-9][0-9]*$')
                job_minutes = int(job['timeout-minutes'])
                self.assertGreaterEqual(job_minutes, test_minutes + 5)
                self.assertLessEqual(job_minutes, 40)

    def test_race_job_timeout_regressions_are_rejected(self):
        import copy
        for timeout in ('15', '24', '25', '29', '41', '1.5', 'true', '${{ 35 }}', None):
            with self.subTest(timeout=timeout):
                candidate = copy.deepcopy(self.workflow)
                candidate['jobs']['race']['timeout-minutes'] = timeout
                self.reject(candidate)

    def test_race_test_timeout_regressions_are_rejected(self):
        import copy
        import re
        for timeout in ('10m', '19m', '31m', '0', '-1m', '24h', '${{ 25 }}', None):
            with self.subTest(timeout=timeout):
                candidate = copy.deepcopy(self.workflow)
                step = candidate['jobs']['race']['steps'][-1]
                replacement = '' if timeout is None else ' -timeout=' + timeout
                step['run'] = re.sub(r' -timeout=\S+', replacement, step['run'])
                self.reject(candidate)

    def test_retired_race_scope_names_are_rejected(self):
        import copy
        import tempfile
        from mutation_sweep import yaml
        # No executed race command covers the retired scope. Names must not
        # claim it at any job or step, even with changed
        # case/spacing. Exercise the actual checker on serialized workflow bytes.
        names = (
            'Go race detector (store and session runtime)',
            'Go race detector (StOrE   AnD  SeSsIoN runtime)',
            'Go race detector (STOREANDSESSION runtime)',
            'Supported packages plus store and session runtime race coverage',
        )
        fixture = parse((ROOT / 'tests/ci/fixtures/safe.yml').read_text())
        for origin, source in (('real', self.workflow), ('fixture', fixture)):
            POLICY.check(source)
            locations = [(job, ['jobs', job], 'name') for job in source['jobs']]
            for job, fields in source['jobs'].items():
                locations.extend((f'{job}/step/{i}', ['jobs', job, 'steps', i], 'name')
                                 for i in range(len(fields['steps'])))
            with tempfile.TemporaryDirectory() as tmp:
                path = Path(tmp) / 'workflow.yml'
                for location, segments, key in locations:
                    for name in names:
                        with self.subTest(origin=origin, location=location, name=name):
                            candidate = copy.deepcopy(source)
                            target = candidate
                            for segment in segments:
                                target = target[segment]
                            target[key] = name
                            path.write_text(yaml(candidate))
                            with self.assertRaises(POLICY.PolicyError):
                                POLICY.check_path(path)

    def test_event_authorization(self):
        cases = [
            (True, {}),
            (True, {'github.actor': 'synthetic-second'}),
            (True, {'github.actor': 'SYNTHETIC-OWNER'}),
            (False, {'vars.CI_TRUSTED_ACTORS': ''}),
            (False, {'vars.CI_TRUSTED_ACTORS': 'synthetic-owner-other'}),
            (False, {'vars.CI_TRUSTED_ACTORS': 'prefix-synthetic-owner'}),
            (False, {'vars.CI_TRUSTED_ACTORS': ' synthetic-owner '}),
            (False, {'github.actor': 'untrusted'}),
            (False, {'github.triggering_actor': 'untrusted'}),
            (False, {'github.event.pull_request.author_association': 'MEMBER'}),
            (False, {'github.event.pull_request.author_association': 'COLLABORATOR'}),
            (False, {'github.event.pull_request.author_association': 'CONTRIBUTOR'}),
            (False, {'github.event.pull_request.author_association': ''}),
            (False, {'github.event.pull_request.head.repo.full_name': 'fork/project'}),
            (False, {'github.event.pull_request.base.repo.full_name': 'other/project'}),
            (False, {'github.repository': 'other/project'}),
        ]
        for event in ('push', 'workflow_dispatch'):
            cases.extend([
                (True, {'github.event_name': event, 'github.ref': 'refs/heads/main'}),
                (event == 'workflow_dispatch', {'github.event_name': event, 'github.ref': 'refs/heads/main-lookalike'}),
                (event == 'workflow_dispatch', {'github.event_name': event, 'github.ref': 'refs/tags/main'}),
                (False, {'github.event_name': event, 'github.ref': 'refs/heads/main', 'github.actor': 'untrusted'}),
            ])
        for event in ('pull_request_target', 'workflow_run', 'workflow_call', 'schedule', ''):
            cases.append((False, {'github.event_name': event, 'github.ref': 'refs/heads/main'}))
        # Branch names never grant authority to a fork, even on a trusted actor rerun.
        for ref in ('refs/heads/main', 'main', 'refs/pull/1/merge'):
            cases.append((False, {'github.ref': ref, 'github.event.pull_request.head.repo.full_name': 'fork/project'}))
        for job, fields in self.workflow['jobs'].items():
            if job not in POLICY.WORKERS:
                continue
            for expected, overrides in cases:
                with self.subTest(job=job, context=overrides):
                    actual = evaluate(fields['if'], event_context(**overrides))
                    self.assertEqual(actual, expected)

    def test_drop_each_real_job_guard_in_temp_file(self):
        import re
        import tempfile
        for job in self.workflow['jobs']:
            text, count = re.subn(r'(^  ' + re.escape(job) + r':\n)(.*?)(?=^  [a-z][a-z-]*:|\Z)',
                lambda m: m[1] + re.sub(r'^    if:.*\n(?:^      .*\n)*', '', m[2], count=1, flags=re.M),
                self.source, count=1, flags=re.M | re.S)
            self.assertEqual(count, 1)
            self.assertNotIn('if', parse(text)['jobs'][job])
            with self.subTest(job=job), tempfile.TemporaryDirectory() as tmp:
                path = Path(tmp) / 'workflow.yml'
                path.write_text(text)
                with self.assertRaises(POLICY.PolicyError):
                    POLICY.check_path(path)

    def test_each_trust_clause_is_required(self):
        import copy
        clauses = [
            "contains(format(',{0},', vars.CI_TRUSTED_ACTORS), format(',{0},', github.actor))",
            "contains(format(',{0},', vars.CI_TRUSTED_ACTORS), format(',{0},', github.triggering_actor))",
            "github.event_name == 'pull_request'",
            'github.event.pull_request.head.repo.full_name == github.event.pull_request.base.repo.full_name',
            'github.event.pull_request.base.repo.full_name == github.repository',
            "github.event.pull_request.author_association == 'OWNER'",
            "github.ref == 'refs/heads/main'",
        ]
        for job in POLICY.WORKERS:
            for clause in clauses:
                workflow = copy.deepcopy(self.workflow)
                guard = workflow['jobs'][job]['if']
                self.assertIn(clause, guard)
                workflow['jobs'][job]['if'] = guard.replace(clause, 'true')
                with self.subTest(job=job, clause=clause):
                    self.reject(workflow)

    def test_mutations_of_safe_workflow(self):
        import copy
        mutations = [
            ('race missing dependency', lambda w: w['jobs']['race'].pop('needs')),
            ('aggregate admits skip', lambda w: w['jobs']['required']['steps'][0].update(run='test "$LIGHT_RESULT" != failure')),
            ('aggregate forced success', lambda w: w['jobs']['required']['steps'][0].update(env={'LIGHT_RESULT': 'success'})),
            ('shell before checkout', lambda w: w['jobs']['light']['steps'].insert(0, w['jobs']['light']['steps'].pop())),
            ('missing permissions', lambda w: w.pop('permissions')),
            ('write permissions', lambda w: w['permissions'].update(contents='write')),
            ('extra permission', lambda w: w['permissions'].update({'actions': 'write'})),
            ('missing trigger', lambda w: w.pop('on')),
            ('target trigger', lambda w: w['on'].update(pull_request_target=None)),
            ('chaining', lambda w: w['on'].update(workflow_run=None)),
            ('workflow_call', lambda w: w['on'].update(workflow_call=None)),
            ('path skip', lambda w: w['on'].update(pull_request={'paths': ['docs/**']})),
            ('path ignore', lambda w: w['on'].update(pull_request={'paths-ignore': ['docs/**']})),
            ('push path skip', lambda w: w['on']['push'].update(paths=['docs/**'])),
            ('push path ignore', lambda w: w['on']['push'].update({'paths-ignore': ['docs/**']})),
            ('schedule', lambda w: w['on'].update(schedule=[{'cron': '0 0 * * *'}])),
            ('new job', lambda w: w['jobs'].update(extra=copy.deepcopy(w['jobs']['go']))),
            ('missing job', lambda w: w['jobs'].pop('light')),
            ('job write permission', lambda w: w['jobs']['go'].update(permissions={'contents': 'write'})),
            ('job secret', lambda w: w['jobs']['go'].update(env={'SYNTHETIC': '${{ secrets.SYNTHETIC }}'})),
            ('bracket secret', lambda w: w['jobs']['go'].update(env={'SYNTHETIC': "${{ secrets['SYNTHETIC'] }}"})),
            ('quoted closing marker', lambda w: w['jobs']['go'].update(env={'SYNTHETIC': "${{ format('}}', secrets.SYNTHETIC) }}"})),
            ('spaced token', lambda w: w['jobs']['go'].update(env={'SYNTHETIC': '${{ github . token }}'})),
            ('token context', lambda w: w['jobs']['go'].update(env={'SYNTHETIC': '${{ github.token }}'})),
            ('parenthesized context dump', lambda w: w['jobs']['go'].update(env={'SYNTHETIC': '${{ toJSON((github)) }}'})),
            ('inherited shell', lambda w: w['jobs']['go'].update(defaults={'run': {'shell': 'python'}})),
            ('removed policy', lambda w: w['jobs']['go'].update(steps=[step for step in w['jobs']['go']['steps'] if 'check-ci-runner-policy.sh' not in step.get('run', '')])),
            ('context dump', lambda w: w['jobs']['go'].update(env={'SYNTHETIC': '${{ toJSON(github) }}'})),
            ('environment secrets', lambda w: w['jobs']['go'].update(environment='synthetic')),
            ('reusable local', lambda w: w['jobs']['go'].update(uses='./.github/workflows/worker.yml')),
            ('reusable remote', lambda w: w['jobs']['go'].update(uses='synthetic/action/.github/workflows/ci.yml@' + 'a' * 40)),
            ('container', lambda w: w['jobs']['go'].update(container='synthetic')),
            ('services', lambda w: w['jobs']['go'].update(services={'db': {'image': 'synthetic'}})),
            ('job continue', lambda w: w['jobs']['go'].update({'continue-on-error': 'true'})),
            ('step continue', lambda w: w['jobs']['go']['steps'][0].update({'continue-on-error': 'true'})),
            ('step skip', lambda w: w['jobs']['go']['steps'][-1].update({'if': 'false'})),
            ('script injection', lambda w: w['jobs']['go']['steps'][-1].update(run='echo ${{ github.head_ref }}')),
            ('unpinned', lambda w: w['jobs']['go']['steps'][0].update(uses='actions/checkout@v4')),
            ('wrong sha', lambda w: w['jobs']['go']['steps'][0].update(uses='actions/checkout@' + 'a' * 40)),
            ('nonallowlisted', lambda w: w['jobs']['go']['steps'][0].update(uses='synthetic/action@' + 'a' * 40)),
            ('composite local', lambda w: w['jobs']['go']['steps'][0].update(uses='./.github/actions/nested')),
            ('local traversal', lambda w: w['jobs']['go']['steps'][0].update(uses='./../action')),
            ('docker action', lambda w: w['jobs']['go']['steps'][0].update(uses='docker://synthetic')),
            ('credentials', lambda w: w['jobs']['go']['steps'][0]['with'].update({'persist-credentials': 'true'})),
            ('missing credentials flag', lambda w: w['jobs']['go']['steps'][0]['with'].pop('persist-credentials')),
            ('checkout token', lambda w: w['jobs']['go']['steps'][0]['with'].update(token='synthetic')),
            ('checkout repository', lambda w: w['jobs']['go']['steps'][0]['with'].update(repository='synthetic/other')),
            ('checkout ref', lambda w: w['jobs']['go']['steps'][0]['with'].update(ref='refs/heads/main')),
        ]
        fixture = parse((ROOT / 'tests/ci/fixtures/safe.yml').read_text())
        POLICY.check(fixture)
        for origin, source in (('real', self.workflow), ('fixture', fixture)):
            for name, mutate in mutations:
                with self.subTest(origin=origin, name=name):
                    workflow = copy.deepcopy(source)
                    mutate(workflow)
                    self.reject(workflow)

    def test_runner_matrix_routing_is_refused(self):
        import copy
        for rows in [
            {'runner': [['self-hosted', 'Linux', 'X64'], ['self-hosted', 'homelab-selfhosted']]},
            {'include': [{'runner': ['self-hosted', 'Linux', 'X64']}, {'runner': ['self-hosted', 'homelab-selfhosted']}]},
        ]:
            workflow = copy.deepcopy(self.workflow)
            go = workflow['jobs']['go']
            go['runs-on'] = '${{ matrix.runner }}'
            go['strategy'] = {'fail-fast': 'false', 'matrix': rows}
            self.reject(workflow)
            for bad in ('ubuntu-latest', ['self-hosted', 'unreviewed'], '${{ inputs.runner }}'):
                if 'include' in rows:
                    rows['include'][-1]['runner'] = bad
                else:
                    rows['runner'][-1] = bad
                self.reject(workflow)

    def test_all_jobs_match_self_hosted_route(self):
        jobs = self.workflow['jobs']
        for job, fields in jobs.items():
            with self.subTest(job=job):
                self.assertEqual(fields['runs-on'], ['self-hosted', 'Linux', 'X64'])
                if job == 'required':
                    continue
                self.assertEqual(fields.get('permissions', self.workflow['permissions']),
                                 {'contents': 'read'})
                self.assertNotIn('environment', fields)
                self.assertEqual(fields['steps'][1]['run'],
                                 '/bin/bash -p scripts/check-ci-runner-policy.sh')
                self.assertEqual(fields['steps'][0]['with']['persist-credentials'], 'false')
                for step in fields['steps']:
                    if 'uses' in step:
                        self.assertRegex(step['uses'], r'^actions/[a-z-]+@[0-9a-f]{40}$')
        POLICY.check(self.workflow)

    def test_light_checks_have_independent_failure_paths_and_fail_closed(self):
        steps = self.workflow['jobs']['light']['steps']
        self.assertNotIn('if', steps[2])
        for step, dependency in zip(steps[3:], (
                'trust', 'scanner_go', 'scanner_install', 'trust', 'trust',
                'submitted_checkout', 'event_reserve', 'event_checkout',
                'event_trust', 'profile_parser', 'event_trust', 'ui_node',
                'ui_dependencies', 'ui_dependencies'), strict=True):
            name = step.get('name', step.get('run', step.get('uses')))
            for status in ('success', 'failure', 'skipped', 'cancelled', ''):
                for event in ('pull_request', 'push', 'workflow_dispatch'):
                    with self.subTest(step=name, status=status, event=event):
                        guard = step['if']
                        self.assertIn('!cancelled()' if step.get('id') in ('event_reserve', 'event_checkout')
                                      else 'always()', guard)
                        context = {'github.event_name': event, 'steps.decide.outcome': 'failure',
                                   f'steps.{dependency}.outcome': status}
                        pr_only = name == 'Check pull request commit identity'
                        self.assertEqual(evaluate(guard, context),
                                         status == 'success'
                                         and (event == 'pull_request' or not pr_only))

    def test_event_fetch_skips_workflow_cancellation_but_runs_after_head_check_failure(self):
        steps = {step['id']: step for step in self.workflow['jobs']['light']['steps'] if 'id' in step}
        for step, prerequisite in (('event_reserve', 'submitted_checkout'),
                                   ('event_checkout', 'event_reserve')):
            with self.subTest(step=step):
                self.assertIn(step, steps)
                guard = steps[step]['if']
                context = {'steps.decide.outcome': 'failure', f'steps.{prerequisite}.outcome': 'success'}
                self.assertTrue(evaluate(guard, context))
                self.assertFalse(evaluate(guard, {**context, 'workflow.cancelled': True}))
                self.assertFalse(evaluate(guard, {**context, f'steps.{prerequisite}.outcome': 'failure'}))

    def test_event_destination_reservation_fails_closed_before_checkout(self):
        import os
        import shlex
        import subprocess
        import tempfile

        steps = self.workflow['jobs']['light']['steps']
        checkout = next(step for step in steps if step.get('id') == 'event_checkout')
        reservation = next((step for step in steps if step.get('id') == 'event_reserve'), None)
        self.assertIsNotNone(reservation)
        self.assertEqual(steps.index(reservation) + 1, steps.index(checkout))
        for existing in ('fresh', 'directory', 'file', 'symlink', 'dangling', 'tracked', 'tracked child',
                         'tracked with alternate Git', 'fresh with alternate Git', 'mismatched HEAD'):
            with self.subTest(existing=existing), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                workspace = root / 'work space'
                workspace.mkdir()
                alias = root / 'workspace-alias'
                alias.symlink_to(workspace, target_is_directory=True)
                outside = root / 'outside'
                outside.mkdir()
                sentinel = outside / 'sentinel'
                sentinel.write_text('preserve\n')
                destination = workspace / checkout['with']['path']
                env = {'PATH': os.defpath, 'GIT_CONFIG_NOSYSTEM': '1',
                       'GIT_CONFIG_GLOBAL': '/dev/null', 'GITHUB_WORKSPACE': str(alias)}

                def git(*args):
                    return subprocess.run(['git', *args], cwd=workspace, env=env, text=True,
                                          check=True, capture_output=True, timeout=10).stdout.strip()

                git('init', '-q')
                identity = ('-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.invalid',
                            '-c', 'commit.gpgsign=false')
                alternate = root / 'alternate'
                if existing.endswith('with alternate Git') or existing == 'mismatched HEAD':
                    git(*identity, 'commit', '-qm', 'Earlier head', '--allow-empty')
                    earlier = git('rev-parse', 'HEAD')
                    if existing.endswith('with alternate Git'):
                        git('clone', '-q', '.', str(alternate))
                if existing in ('tracked', 'tracked with alternate Git'):
                    destination.write_text('tracked\n')
                elif existing == 'tracked child':
                    destination.mkdir()
                    (destination / 'child').write_text('tracked\n')
                git('add', '.')
                git(*identity, 'commit', '-qm', 'Submitted head', '--allow-empty')
                submitted = git('rev-parse', 'HEAD')
                if existing == 'directory':
                    destination.mkdir()
                elif existing == 'file':
                    destination.write_text('occupied\n')
                elif existing == 'symlink':
                    destination.symlink_to(outside, target_is_directory=True)
                elif existing == 'dangling':
                    destination.symlink_to(root / 'missing', target_is_directory=True)
                elif existing in ('tracked', 'tracked with alternate Git'):
                    destination.unlink()
                elif existing == 'tracked child':
                    (destination / 'child').unlink()
                    destination.rmdir()

                env['SUBMITTED_SHA'] = earlier if existing == 'mismatched HEAD' else submitted
                if existing.endswith('with alternate Git'):
                    env.update(GIT_DIR=str(alternate / '.git'), GIT_WORK_TREE=str(workspace))

                result = subprocess.run(shlex.split(reservation['shell'])[:-1] + ['-c', reservation['run']],
                                        cwd=root, env=env, capture_output=True, text=True, timeout=10)
                expected = existing in ('fresh', 'fresh with alternate Git')
                self.assertEqual(result.returncode == 0, expected, result.stderr)
                outcome = 'success' if result.returncode == 0 else 'failure'
                self.assertEqual(evaluate(checkout['if'], {'steps.event_reserve.outcome': outcome}), expected)
                self.assertEqual(sentinel.read_text(), 'preserve\n')
                if expected:
                    self.assertFalse(destination.is_symlink())
                    self.assertEqual(destination.resolve(strict=True), destination)
                    self.assertEqual(list(destination.iterdir()), [])
                elif existing in ('tracked with alternate Git', 'mismatched HEAD'):
                    self.assertFalse(destination.exists())

    def test_checkout_and_timeout_mutations_are_rejected(self):
        from mutation_sweep import checkout_and_timeout_cases, yaml

        POLICY.check(self.workflow)
        cases = dict(checkout_and_timeout_cases(self.workflow))
        self.assertTrue(cases)
        for name, workflow in cases.items():
            with self.subTest(mutation=name):
                candidate = parse(yaml(workflow))
                self.assertNotEqual(candidate, self.workflow)
                self.reject(candidate)

    def test_long_steps_leave_time_under_job_backstops(self):
        from mutation_sweep import bounded_steps

        for job, steps in bounded_steps(self.workflow):
            with self.subTest(job=job):
                self.assertEqual(len(steps), {'light': 11, 'go': 2}[job])
                total = 0
                for step in steps:
                    timeout = step.get('timeout-minutes', '')
                    self.assertRegex(timeout, r'^[1-9][0-9]*$')
                    total += int(timeout)
                self.assertLess(total, int(self.workflow['jobs'][job]['timeout-minutes']))

    def test_native_npm_install_uses_event_ui_inside_head_workspace(self):
        import json
        import os
        import shlex
        import shutil
        import subprocess
        import tempfile

        npm = shutil.which('npm')
        if npm is None:
            self.skipTest('npm is unavailable for the native install')
        steps = self.workflow['jobs']['light']['steps']
        install = next(step for step in steps if step.get('id') == 'ui_dependencies')
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            workspace = root / 'submitted tree'
            event_ui = workspace / 'event-tree/ui'
            event_ui.mkdir(parents=True)
            (workspace / 'package.json').write_text(json.dumps({
                'name': 'submitted-head', 'private': True, 'workspaces': ['*/*'],
            }))
            manifest = {'name': 'event-ui', 'version': '1.0.0'}
            (event_ui / 'package.json').write_text(json.dumps(manifest))
            (event_ui / 'package-lock.json').write_text(json.dumps({
                **manifest, 'lockfileVersion': 3, 'packages': {'': manifest},
            }))
            env = {'PATH': os.environ['PATH'], 'HOME': str(root),
                   'npm_config_userconfig': str(root / 'user.npmrc'),
                   'npm_config_globalconfig': str(root / 'global.npmrc'),
                   'npm_config_offline': 'true', 'npm_config_update_notifier': 'false'}
            env.update({
                key: value.replace('${{ runner.temp }}', str(root))
                for key, value in install['env'].items()
            })
            cwd = workspace / install['working-directory']
            shell = shlex.split(install['shell'])[:-1] + ['-c']
            prefix = install['run'].removesuffix(' ci --no-audit --no-fund') + ' prefix'
            with self.subTest(command='npm prefix'):
                result = subprocess.run(shell + [prefix], cwd=cwd, env=env, capture_output=True,
                                        text=True, timeout=15)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout.strip(), str(event_ui))
            with self.subTest(command=install['run']):
                result = subprocess.run(shell + [install['run']],
                                        cwd=cwd, env=env, capture_output=True, text=True, timeout=15)
                self.assertEqual(result.returncode, 0, result.stderr)

    def test_divergent_pr_build_and_dependencies_use_the_event_merge(self):
        import os
        import shlex
        import shutil
        import subprocess
        import tempfile

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            workspace = root / 'workspace'
            workspace.mkdir()
            env = {'PATH': os.defpath, 'GIT_CONFIG_NOSYSTEM': '1', 'GIT_CONFIG_GLOBAL': '/dev/null',
                   'GIT_AUTHOR_NAME': 'Fixture', 'GIT_COMMITTER_NAME': 'Fixture',
                   'GIT_AUTHOR_EMAIL': 'fixture@example.invalid',
                   'GIT_COMMITTER_EMAIL': 'fixture@example.invalid'}

            def git(*args, cwd=workspace):
                return subprocess.check_output(['git', *args], cwd=cwd, env=env, text=True,
                                               stderr=subprocess.PIPE, timeout=10).strip()

            def commit(message):
                git('add', '.')
                git('commit', '-qm', message)
                return git('rev-parse', 'HEAD')

            steps = self.workflow['jobs']['light']['steps']
            build = next(step for step in steps if step.get('run') == 'npm --prefix "$PWD" run build')
            # Stand in for npm dispatch so the Python suite needs no Node install.
            # The fixture's build links a consumer to a separate shell export.
            npm = root / 'npm'
            npm.write_text('#!/bin/bash\n[ "$*" = "--prefix $PWD run build" ] || exit 2\n'
                           'exec /bin/bash -e build.sh\n')
            npm.chmod(0o755)

            def run_build(cwd):
                return subprocess.run(shlex.split(build['shell'])[:-1] + ['-c', build['run']],
                                      cwd=cwd, env=dict(env, PATH=f'{root}:{os.defpath}'),
                                      capture_output=True, text=True, timeout=10)

            git('init', '-q')
            for directory in ('ui', 'scripts', 'tests/profiles', 'deploy/hermes'):
                (workspace / directory).mkdir(parents=True, exist_ok=True)
            exports = workspace / 'ui/exports.sh'
            consumer = workspace / 'ui/build.sh'
            exports.write_text('previous_export() { :; }\nexport -f previous_export\n')
            consumer.write_text('source ./exports.sh\n')
            dependencies = ('ui/package-lock.json', 'tests/requirements.txt',
                            'tests/profiles/validate_templates.py', 'deploy/hermes/template',
                            'scripts/check-ci-runner-policy.sh')
            for path in dependencies:
                (workspace / path).write_text('ancestor\n')
            (workspace / '.npmrc').write_text('cache=${FIXTURE_ROOT}/head-cache\n')
            ancestor = commit('Common ancestor')
            exports.write_text('renamed_export() { :; }\nexport -f renamed_export\n')
            for path in dependencies:
                (workspace / path).write_text('advanced base\n')
            (workspace / '.npmrc').write_text('cache=${FIXTURE_ROOT}/event-cache\n')
            base = commit('Rename export on base')
            result = run_build(workspace / 'ui')
            self.assertEqual(result.returncode, 0, result.stderr)

            git('checkout', '-q', '--detach', ancestor)
            consumer.write_text('source ./exports.sh\nprevious_export\n')
            head = commit('Use original export on PR head')
            result = run_build(workspace / 'ui')
            self.assertEqual(result.returncode, 0, result.stderr)
            git('checkout', '-q', '--detach', base)
            git('merge', '-q', '--no-ff', '-m', 'Synthetic event merge', head)
            merge = git('rev-parse', 'HEAD')
            self.assertEqual(git('show', '-s', '--format=%P', merge).split(), [base, head])
            git('checkout', '-q', '--detach', head)

            # Model checkout's default event SHA and the explicit submitted-head
            # expression with local Git. Observe HEAD in the actual step paths.
            for step in steps:
                if not step.get('uses', '').startswith('actions/checkout@'):
                    continue
                options = step['with']
                ref = options.get('ref')
                if ref == '${{ github.event.pull_request.head.sha || github.sha }}':
                    ref = head
                elif ref is None:
                    ref = merge
                cwd = workspace / options.get('path', '.')
                if cwd != workspace:
                    git('clone', '-q', str(workspace), str(cwd))
                git('checkout', '-q', '--detach', ref, cwd=cwd)

            by_id = {step['id']: step for step in steps if 'id' in step}
            by_name = {step['name']: step for step in steps if 'name' in step}
            by_run = {step['run']: step for step in steps if 'run' in step}
            for step in (by_id['decide'], by_name['Scan submitted commit range'],
                         by_name['Check pull request commit identity']):
                cwd = workspace / step.get('working-directory', '.')
                self.assertEqual(git('rev-parse', 'HEAD', cwd=cwd), head)
            for step in (by_id['profile_parser'],
                         by_name['Validate Hermes template structure and synthetic artifacts'],
                         by_id['ui_dependencies'], by_run['npm --prefix "$PWD" test -- --run'], build):
                with self.subTest(step=step.get('name', step['run'])):
                    cwd = workspace / step.get('working-directory', '.')
                    self.assertEqual(git('rev-parse', 'HEAD', cwd=cwd), merge)
            with self.subTest(step='UI build result'):
                result = run_build(workspace / build.get('working-directory', '.'))
                self.assertEqual(result.returncode, 127, result.stderr)
                self.assertIn('previous_export: command not found', result.stderr)
            with self.subTest(step='event trust'):
                self.assertIn('event_trust', by_id)
                event_root = workspace / by_id['event_trust']['working-directory']
                self.assertEqual(git('rev-parse', 'HEAD', cwd=event_root), merge)
                for path in dependencies[1:]:
                    self.assertEqual((event_root / path).read_text(), 'advanced base\n')
            with self.subTest(step='Node cache'):
                lockfile = workspace / by_id['ui_node']['with']['cache-dependency-path']
                self.assertEqual(git('rev-parse', 'HEAD', cwd=lockfile.parent), merge)
                self.assertEqual(lockfile.read_text(), 'advanced base\n')

            with self.subTest(step='effective npm cache'):
                npm_cli = shutil.which('npm')
                if npm_cli is None:
                    self.skipTest('npm is unavailable for the native config lookup')
                runner_temp = root / 'runner temp'
                runner_temp.mkdir()
                npm_env = {'PATH': os.environ['PATH'], 'HOME': str(root), 'FIXTURE_ROOT': str(root),
                           'npm_config_userconfig': str(root / 'user.npmrc'),
                           'npm_config_globalconfig': str(root / 'global.npmrc'),
                           'npm_config_offline': 'true', 'npm_config_update_notifier': 'false'}

                def npm_cache(cwd, step_env=None):
                    config = {key: value.replace('${{ runner.temp }}', str(runner_temp))
                              for key, value in (step_env or {}).items()}
                    return Path(subprocess.check_output([npm_cli, 'config', 'get', 'cache'], cwd=cwd,
                                                       env=dict(npm_env, **config), text=True,
                                                       stderr=subprocess.PIPE, timeout=10).strip())

                self.assertEqual(npm_cache(workspace), root / 'head-cache')
                self.assertEqual(npm_cache(event_root), root / 'event-cache')
                cache = npm_cache(workspace, by_id['ui_node'].get('env'))
                self.assertEqual(cache, runner_temp / 'ci-event-npm-cache')
                for step in (by_id['ui_dependencies'], by_run['npm --prefix "$PWD" test -- --run'], build):
                    with self.subTest(run=step['run']):
                        self.assertEqual(npm_cache(workspace / step['working-directory'], step.get('env')), cache)

    def test_runner_policy_mutations_are_effective_and_rejected(self):
        from mutation_sweep import runner_policy_cases, yaml
        fixture = parse((ROOT / 'tests/ci/fixtures/safe.yml').read_text())
        for source in (self.workflow, fixture):
            POLICY.check(source)
            seen = set()
            for name, workflow in runner_policy_cases(source):
                with self.subTest(mutation=name):
                    self.assertNotIn(name, seen)
                    seen.add(name)
                    candidate = parse(yaml(workflow))
                    self.assertNotEqual(candidate, source)
                    self.reject(candidate)
            self.assertGreaterEqual(len(seen), 80)

    def test_speedup_mutations_are_effective_and_rejected(self):
        from mutation_sweep import speedup_cases, yaml
        for name, workflow in speedup_cases(self.workflow):
            with self.subTest(mutation=name):
                candidate = parse(yaml(workflow))
                self.assertNotEqual(candidate, self.workflow)
                self.reject(candidate)

    def test_yaml_matrix_and_each_routing_branch(self):
        import tempfile
        replacement = """    runs-on: ${{ matrix.runner }}
    strategy:
      fail-fast: false
      matrix:
        runner:
          - [self-hosted, Linux, X64]
          - [self-hosted, homelab-selfhosted]"""
        text = self.source.replace('    runs-on: [self-hosted, Linux, X64]', replacement, 1)
        self.reject(parse(text))
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'workflow.yml'
            for runner in ('ubuntu-latest', 'self-hosted', '${{ inputs.runner }}'):
                path.write_text(text.replace('- [self-hosted, homelab-selfhosted]', '- ' + runner, 1))
                with self.subTest(runner=runner), self.assertRaises(POLICY.PolicyError):
                    POLICY.check_path(path)

    def test_only_literal_self_hosted_selectors_are_admitted(self):
        import copy
        sources = (self.workflow, parse((ROOT / '.github/workflows/runner-reset-acceptance.yml').read_text()))
        for source in sources:
            POLICY.check(source)
            for job in source['jobs']:
                for labels in (['self-hosted', 'Linux', 'X64'], ['self-hosted', 'homelab-selfhosted']):
                    candidate = copy.deepcopy(source)
                    candidate['jobs'][job]['runs-on'] = labels
                    with self.subTest(job=job, labels=labels):
                        POLICY.check(candidate)
                for runner in ('ubuntu-24.04', 'ubuntu-latest', 'ubuntu-22.04',
                               'windows-latest', 'windows-2025', 'macos-latest', 'macos-15',
                               'self-hosted', '${{ matrix.runner }}', '${{ github.ref }}',
                               ['ubuntu-latest'], ['self-hosted', 'Linux', 'X64', 'ubuntu-latest'],
                               ['self-hosted', 'homelab-selfhosted', 'windows-latest']):
                    candidate = copy.deepcopy(source)
                    candidate['jobs'][job]['runs-on'] = runner
                    with self.subTest(job=job, runner=runner):
                        self.reject(candidate)

    def test_formerly_hosted_jobs_cannot_return_to_hosted(self):
        import copy
        for job in ('light', 'race', 'required'):
            for runner in ('ubuntu-24.04', 'ubuntu-latest'):
                candidate = copy.deepcopy(self.workflow)
                candidate['jobs'][job]['runs-on'] = runner
                with self.subTest(job=job, runner=runner):
                    self.reject(candidate)

    def test_checkout_jobs_require_trust_immediately_after_checkout(self):
        import copy
        for job, fields in self.workflow['jobs'].items():
            if job == 'required':
                continue
            self.assertEqual(fields['steps'][1]['name'], 'Check self-hosted runner trust policy')
            for mutation in ('missing', 'before-checkout', 'late'):
                candidate = copy.deepcopy(self.workflow)
                steps = candidate['jobs'][job]['steps']
                trust = steps.pop(1)
                if mutation != 'missing':
                    steps.insert(0 if mutation == 'before-checkout' else 2, trust)
                with self.subTest(job=job, mutation=mutation):
                    self.reject(candidate)

    def test_required_job_cannot_gain_checkout_actions_or_permissions(self):
        import copy
        job = 'required'
        for action in ('actions/checkout@11d5960a326750d5838078e36cf38b85af677262',
                       'actions/setup-go@40f1582b2485089dde7abd97c1529aa768e1baff'):
            candidate = copy.deepcopy(self.workflow)
            candidate['jobs'][job]['steps'].insert(0, {'uses': action})
            with self.subTest(job=job, action=action):
                self.reject(candidate)
        for permissions in ({'contents': 'read'}, {'contents': 'write'},
                            {'contents': 'none', 'checks': 'read'},
                            {'contents': 'none', 'id-token': 'write'}, None):
            candidate = copy.deepcopy(self.workflow)
            if permissions is None:
                del candidate['jobs'][job]['permissions']
            else:
                candidate['jobs'][job]['permissions'] = permissions
            with self.subTest(job=job, permissions=permissions):
                self.reject(candidate)

    def test_unknown_routing_fails_closed(self):
        import copy
        for runner in ('ubuntu-latest', 'self-hosted', ['ubuntu-latest'], ['self-hosted'],
                       '${{ inputs.runner }}', '${{ matrix.unknown }}',
                       {'group': 'synthetic', 'labels': 'ubuntu-latest'}, [], None):
            workflow = copy.deepcopy(self.workflow)
            workflow['jobs']['go']['runs-on'] = runner
            with self.subTest(runner=runner):
                self.reject(workflow)

    def test_parser_ambiguous_yaml_and_hidden_jobs(self):
        documents = [
            'on: push\non: workflow_run', 'jobs:\n  go:\n    if: false\n    if: true',
            'jobs: {go: {runs-on: self-hosted}}', 'jobs: &jobs\n  go: self-hosted',
            'jobs: *jobs', 'jobs:\n  <<: *jobs', '"on": pull_request_target',
            'on: !!str pull_request', 'on: ["pull_request_\\u0074arget"]',
            'jobs:\n  "go":\n    runs-on: self-hosted',
            'jobs:\n  go:\n    "runs-on": self-hosted',
            'jobs:\n  go:\n    runs-on: ["self-\\u0068osted"]',
            'on: push\n---\non: workflow_run',
            'on: push\n# decoy\u0085on: workflow_run',
            'jobs:\n  go:\n    steps:\n      - run: |\n          echo synthetic\u2028    uses: ./action',
            'jobs:\n  go:\n    runs-on: ubuntu-latest\n      self-hosted',
        ]
        for text in documents:
            with self.subTest(text=text), self.assertRaises(POLICY.PolicyError):
                parse(text)

    def test_parser_blocks_quotes_and_crlf(self):
        self.assertEqual(parse(self.source), parse(self.source.replace('\n', '\r\n')))
        result = parse("on: push\nsteps:\n  - run: |\n      jobs:\n        unsafe:\n          uses: ./decoy\n")
        self.assertEqual(set(result), {'on', 'steps'})
        guard = self.workflow['jobs']['go']['if']
        # Wrapping a folded guard in a quoted scalar keeps expression semantics.
        self.assertEqual(evaluate(guard, event_context()), True)
        self.assertFalse(evaluate(guard.replace("'pull_request'", "'pull_ request'"), event_context()))

    def test_unreviewed_workflow_and_symlink(self):
        import tempfile
        with tempfile.TemporaryDirectory() as tmp:
            workflows = Path(tmp) / '.github/workflows'
            workflows.mkdir(parents=True)
            path = workflows / 'ci.yml'
            path.write_text(self.source)
            # A valid inventory now includes the separately guarded manual job.
            (workflows / 'runner-reset-acceptance.yml').write_text(
                (ROOT / '.github/workflows/runner-reset-acceptance.yml').read_text())
            POLICY.check_path(path)
            other = workflows / 'bypass.yaml'
            other.write_text('on: pull_request_target\n')
            with self.assertRaises(POLICY.PolicyError):
                POLICY.check_path(path)
            other.unlink()
            path.unlink()
            path.symlink_to(ROOT / '.github/workflows/ci.yml')
            with self.assertRaises(POLICY.PolicyError):
                POLICY.check_path(path)


class ResetAcceptanceTests(unittest.TestCase):
    """Exercise the shipped policy and inline script with synthetic directories."""

    def setUp(self):
        import json
        self.path = ROOT / '.github/workflows/runner-reset-acceptance.yml'
        self.workflow = parse(self.path.read_text())
        self.fixture = json.loads((ROOT / 'tests/ci/fixtures/reset-acceptance.json').read_text())

    def test_policy_accepts_only_reviewed_manual_workflow(self):
        POLICY.check(self.workflow)
        POLICY.check_path(self.path)
        POLICY.check_path(ROOT / '.github/workflows/ci.yml')

    def test_workflow_shape_and_preserved_guard(self):
        self.assertEqual(set(self.workflow['on']), {'workflow_dispatch'})
        job = self.workflow['jobs']['acceptance']
        self.assertEqual(job['runs-on'], ['self-hosted', 'Linux', 'X64'])
        self.assertEqual(job['timeout-minutes'], '15')
        self.assertTrue(all('uses' not in step for step in job['steps']))
        # Keep exactly the existing trust condition, with additional manual/ref
        # restrictions; never silently relax CI's actor or rerun-actor checks.
        original = parse((ROOT / '.github/workflows/ci.yml').read_text())
        guard = POLICY.expression(original['jobs']['light']['if'])
        self.assertEqual(POLICY.expression(job['if'])[:len(guard)], guard)

    def test_manual_authorization(self):
        guard = self.workflow['jobs']['acceptance']['if']
        base = event_context(**{'github.event_name': 'workflow_dispatch',
                                'github.ref': 'refs/heads/main',
                                'github.event.repository.default_branch': 'main'})
        cases = [(True, {}),
                 (True, {'github.actor': 'synthetic-second'}),
                 (True, {'github.event.repository.default_branch': 'trunk',
                         'github.ref': 'refs/heads/trunk'}),
                 (False, {'vars.CI_TRUSTED_ACTORS': ''}),
                 (False, {'vars.CI_TRUSTED_ACTORS': 'synthetic-owner-other'}),
                 (False, {'github.actor': 'untrusted'}),
                 (False, {'github.triggering_actor': 'untrusted'}),
                 (False, {'github.event.repository.default_branch': ''})]
        cases.extend((False, {'github.event_name': event}) for event in
                     ('pull_request', 'push', 'pull_request_target', 'workflow_call', 'schedule', ''))
        cases.extend((False, {'github.ref': ref}) for ref in
                     ('refs/heads/topic', 'refs/heads/main-other', 'refs/tags/main', 'refs/pull/1/head'))
        for expected, overrides in cases:
            with self.subTest(overrides=overrides):
                self.assertEqual(evaluate(guard, dict(base, **overrides)), expected)

    def test_security_mutations_rejected_directly_and_in_inventory(self):
        import copy
        import tempfile
        from mutation_sweep import PRIVILEGED_SCRIPTS, INDIRECT_PRIVILEGED_SCRIPTS, yaml
        mutations = [
            ('pull_request', lambda w: w['on'].update(pull_request=None)),
            ('push', lambda w: w['on'].update(push=None)),
            ('schedule', lambda w: w['on'].update(schedule=[{'cron': '* * * * *'}])),
            ('pull_request_target', lambda w: w['on'].update(pull_request_target=None)),
            ('workflow_run', lambda w: w['on'].update(workflow_run=None)),
            ('workflow_call', lambda w: w['on'].update(workflow_call=None)),
            ('issue_comment', lambda w: w['on'].update(issue_comment=None)),
            ('missing dispatch', lambda w: w.pop('on')),
            ('renamed workflow', lambda w: w.update(name='Synthetic replacement')),
            ('unguarded', lambda w: w['jobs']['acceptance'].pop('if')),
            ('CI guard only', lambda w: w['jobs']['acceptance'].update(
                {'if': parse((ROOT / '.github/workflows/ci.yml').read_text())['jobs']['go']['if']})),
            ('drop dispatch restriction', lambda w: w['jobs']['acceptance'].update(
                {'if': w['jobs']['acceptance']['if'].replace(
                    "&&\ngithub.event_name == 'workflow_dispatch' &&", '&&')})),
            ('drop default branch', lambda w: w['jobs']['acceptance'].update(
                {'if': w['jobs']['acceptance']['if'].replace(
                    "&&\ngithub.ref == format('refs/heads/{0}', github.event.repository.default_branch)", '')})),
            ('untrusted checkout', lambda w: w['jobs']['acceptance']['steps'].insert(0, {
                'uses': 'actions/checkout@11d5960a326750d5838078e36cf38b85af677262',
                'with': {'persist-credentials': 'false', 'ref': '${{ github.event.pull_request.head.sha }}'}})),
            ('permissions', lambda w: w['permissions'].update(contents='write')),
            ('extra permission', lambda w: w['permissions'].update(actions='write')),
            ('missing permissions', lambda w: w.pop('permissions')),
            ('job permissions', lambda w: w['jobs']['acceptance'].update(permissions={'contents': 'write'})),
            ('second job', lambda w: w['jobs'].update(second=copy.deepcopy(w['jobs']['acceptance']))),
            ('renamed job', lambda w: w['jobs'].update(other=w['jobs'].pop('acceptance'))),
            ('reusable workflow', lambda w: w['jobs']['acceptance'].update(uses='./synthetic.yml')),
            ('environment', lambda w: w['jobs']['acceptance'].update(environment='synthetic')),
            ('container', lambda w: w['jobs']['acceptance'].update(container='synthetic')),
            ('matrix', lambda w: w['jobs']['acceptance'].update(strategy={'matrix': {'extra': ['one', 'two']}})),
            ('runner', lambda w: w['jobs']['acceptance'].update({'runs-on': 'ubuntu-latest'})),
            ('timeout', lambda w: w['jobs']['acceptance'].update({'timeout-minutes': '60'})),
            ('secret', lambda w: w['jobs']['acceptance']['steps'][0]['env'].update(
                EXTRA='${{ secrets.SYNTHETIC }}')),
            ('skip', lambda w: w['jobs']['acceptance']['steps'][0].update({'if': 'false'})),
            ('ignore failure', lambda w: w['jobs']['acceptance'].update({'continue-on-error': 'true'})),
            ('unreviewed input', lambda w: w['on']['workflow_dispatch']['inputs'].update(extra={'type': 'string'})),
            ('phase default', lambda w: w['on']['workflow_dispatch']['inputs']['phase'].update(default='second')),
            ('inherited environment', lambda w: w.update(env={'BASH_ENV': 'synthetic.sh'})),
        ]
        for action in ('actions/checkout@v4', 'synthetic/action@' + 'a' * 40,
                       './synthetic-action', 'docker://synthetic'):
            mutations.append(('action ' + action, lambda w, action=action:
                w['jobs']['acceptance']['steps'].append({'uses': action})))
        for reference in ('secrets.SYNTHETIC', "secrets['SYNTHETIC']", 'github.token',
                          'github.head_ref', 'github.event.pull_request.head.sha',
                          'github.event.pull_request.head.repo.full_name', 'toJSON(github)'):
            mutations.append(('reference ' + reference, lambda w, reference=reference:
                w['jobs']['acceptance']['steps'][0]['env'].update(RESET_PHASE='${{ ' + reference + ' }}')))
        for clause in (
            "contains(format(',{0},', vars.CI_TRUSTED_ACTORS), format(',{0},', github.actor))",
            "contains(format(',{0},', vars.CI_TRUSTED_ACTORS), format(',{0},', github.triggering_actor))",
            "github.ref == format('refs/heads/{0}', github.event.repository.default_branch)",
        ):
            def remove_clause(w, clause=clause):
                job = w['jobs']['acceptance']
                self.assertIn(clause, job['if'])
                job['if'] = job['if'].replace(clause, 'true')
            mutations.append((clause, remove_clause))
        for script in PRIVILEGED_SCRIPTS + INDIRECT_PRIVILEGED_SCRIPTS + (
                'snap install synthetic', 'doas true', 'pkexec true', 'exit 0'):
            def replace_script(w, script=script):
                w['jobs']['acceptance']['steps'][0]['run'] = script
            mutations.append(('script: ' + script, replace_script))
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp) / 'workflows'
            directory.mkdir()
            main = directory / 'ci.yml'
            main.write_text((ROOT / '.github/workflows/ci.yml').read_text())
            target = directory / self.path.name
            target.write_text(self.path.read_text())
            POLICY.check_path(main)
            for name, mutate in mutations:
                with self.subTest(mutation=name):
                    candidate = copy.deepcopy(self.workflow)
                    mutate(candidate)
                    self.assertNotEqual(candidate, self.workflow)
                    with self.assertRaises(POLICY.PolicyError):
                        POLICY.check(candidate)
                    target.write_text(yaml(candidate))
                    for path in (target, main):
                        with self.assertRaises(POLICY.PolicyError):
                            POLICY.check_path(path)
            target.unlink()
            target.symlink_to(self.path)
            with self.assertRaises(POLICY.PolicyError):
                POLICY.check_path(main)

    def test_manual_runner_and_timeout_bounds(self):
        import copy
        POLICY.check(self.workflow)
        for labels in (['self-hosted', 'Linux', 'X64'], ['self-hosted', 'homelab-selfhosted']):
            candidate = copy.deepcopy(self.workflow)
            candidate['jobs']['acceptance']['runs-on'] = labels
            POLICY.check(candidate)
        for timeout in ('1', '10', '15'):
            candidate = copy.deepcopy(self.workflow)
            candidate['jobs']['acceptance']['timeout-minutes'] = timeout
            POLICY.check(candidate)
        for runner in ('ubuntu-latest', 'ubuntu-24.04', ['ubuntu-latest'],
                       ['self-hosted'], ['self-hosted', 'unreviewed'],
                       '${{ inputs.runner }}', {'group': 'synthetic'}):
            candidate = copy.deepcopy(self.workflow)
            candidate['jobs']['acceptance']['runs-on'] = runner
            with self.subTest(runner=runner), self.assertRaises(POLICY.PolicyError):
                POLICY.check(candidate)
        for timeout in ('0', '-1', '16', '1.5', '15.0', 'true', '${{ inputs.timeout }}', None, [], {}):
            candidate = copy.deepcopy(self.workflow)
            candidate['jobs']['acceptance']['timeout-minutes'] = timeout
            with self.subTest(timeout=timeout), self.assertRaises(POLICY.PolicyError):
                POLICY.check(candidate)

    def test_manual_on_key_is_not_a_yaml_boolean(self):
        import copy
        self.assertIn('on', self.workflow)
        self.assertNotIn(True, self.workflow)
        POLICY.check(self.workflow)
        for key in ('true', True):
            candidate = copy.deepcopy(self.workflow)
            candidate[key] = candidate.pop('on')
            with self.subTest(key=key), self.assertRaises(POLICY.PolicyError):
                POLICY.check(candidate)

    def test_cli_inventory_and_fixture_selection(self):
        import os
        import shutil
        import subprocess
        import tempfile
        from mutation_sweep import yaml
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name in ('scripts/check-ci-runner-policy.sh', 'scripts/check-ci-runner-policy.py',
                         'scripts/run-python-contracts.py', 'tests/requirements.txt', '.github/workflows/ci.yml',
                         '.github/workflows/runner-reset-acceptance.yml'):
                target = root / name
                target.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(ROOT / name, target)
            for suite in ('ci', 'profiles', 'provisioning', 'contracts'):
                directory = root / 'tests' / suite
                directory.mkdir(parents=True)
                for module in (ROOT / 'tests' / suite).rglob('test*.py'):
                    target = directory / module.relative_to(ROOT / 'tests' / suite)
                    target.parent.mkdir(parents=True, exist_ok=True)
                    target.touch()
            wrapper = root / 'scripts/check-ci-runner-policy.sh'
            workflows = root / '.github/workflows'
            main, manual = workflows / 'ci.yml', workflows / self.path.name

            def cli(*args, accepted):
                result = subprocess.run(['bash', str(wrapper), *map(str, args)],
                    cwd=root, env={'PATH': os.defpath}, capture_output=True, text=True, timeout=10)
                self.assertEqual(result.returncode == 0, accepted, result.stderr)
                self.assertEqual('CI runner policy: OK' in result.stdout, accepted)

            cli(accepted=True)
            cli(main, accepted=True)
            cli(manual, accepted=True)
            fixture = root / 'fixture.yml'
            fixture.write_text(main.read_text())
            cli(fixture, accepted=True)  # Existing arbitrary CI fixture names work.
            fixture.write_text(manual.read_text())
            cli(fixture, accepted=False)  # Manual contract selected by exact filename.
            fixture = root / self.path.name
            fixture.write_text(manual.read_text())
            cli(fixture, accepted=True)
            fixture.write_text(main.read_text())
            cli(fixture, accepted=False)

            original = manual.read_text()
            for text in (original.replace('workflow_dispatch:', 'push:', 1),
                         original.replace('contents: read', 'contents: write'),
                         original.replace('    if: >-', '    dropped-if: >-', 1),
                         original.replace('[self-hosted, Linux, X64]', 'ubuntu-latest'),
                         original.replace('python3 -I -', 'sudo python3 -I -')):
                with self.subTest(mutation=text[:40]):
                    manual.write_text(text)
                    cli(accepted=False)
            manual.write_text(original)
            metadata = workflows / '.gitleaksignore'
            metadata.write_text('# Synthetic scanner metadata, never a workflow.\n')
            cli(accepted=True)
            metadata.unlink()
            for kind in ('link', 'directory', 'fifo'):
                if kind == 'link':
                    metadata.symlink_to(main)
                elif kind == 'directory':
                    metadata.mkdir()
                else:
                    os.mkfifo(metadata)
                with self.subTest(metadata=kind):
                    cli(accepted=False)
                if kind == 'directory':
                    metadata.rmdir()
                else:
                    metadata.unlink()
            for name in ('third.yml', 'third.yaml', 'third.YML', 'ci.yaml', 'notes.txt', '.hidden'):
                extra = workflows / name
                extra.write_text('synthetic')
                with self.subTest(extra=name):
                    cli(accepted=False)
                extra.unlink()
            for path in (main, manual):
                content = path.read_text()
                path.unlink()
                cli(accepted=False)
                path.mkdir()
                cli(accepted=False)
                path.rmdir()
                os.mkfifo(path)
                cli(accepted=False)  # Must reject before opening/blocking on FIFO.
                path.unlink()
                path.symlink_to(ROOT / '.github/workflows' / path.name)
                cli(accepted=False)
                path.unlink()
                path.symlink_to(root / 'absent')
                cli(accepted=False)
                path.unlink()
                path.write_text(content)
                renamed = path.with_suffix('.yaml')
                path.rename(renamed)
                cli(accepted=False)
                renamed.rename(path)
            # Filename/name swaps cannot select the wrong workflow contract.
            content = main.read_text()
            main.write_text(original)
            manual.write_text(content)
            cli(accepted=False)
            main.write_text(content)
            manual.write_text(original)
            candidate = parse(content)
            candidate['jobs']['go'].pop('if')
            main.write_text(yaml(candidate))
            cli(manual, accepted=False)  # Either entry validates its sibling.
            main.write_text(content)
            cli(accepted=True)

    def execute(self, workspace, cache, summary, phase='first', markers='', background=False, **overrides):
        import os
        import subprocess
        script = self.workflow['jobs']['acceptance']['steps'][0]['run']
        self.assertNotIn('${{', script)  # Inputs must be data, never shell source.
        env = {'PATH': os.defpath, 'GITHUB_WORKSPACE': str(workspace),
               'RUNNER_TOOL_CACHE': str(cache), 'GITHUB_STEP_SUMMARY': str(summary),
               'GITHUB_RUN_ID': '123', 'GITHUB_RUN_ATTEMPT': '2',
               'RESET_PHASE': phase, 'RESET_MARKERS': markers, **overrides}
        command = ['/bin/bash', '--noprofile', '--norc', '-p', '-e', '-o', 'pipefail', '-c', script]
        if background:
            return subprocess.Popen(command, env=env, cwd=workspace, start_new_session=True,
                                    stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        return subprocess.run(command, env=env,
                              cwd=workspace, capture_output=True, text=True, timeout=5)

    def test_green_second_is_absence_only_without_any_first_run(self):
        """A green second job alone is not proof of reset or a prior first run."""
        import tempfile
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            workspace, cache, summary = root / 'workspace', root / 'cache', root / 'summary'
            workspace.mkdir()
            cache.mkdir()
            result = self.execute(workspace, cache, summary, 'second', self.fixture['markers'])
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn('Host reset evidence is still required.', result.stdout)
            self.assertEqual(list(workspace.iterdir()), [])
            self.assertEqual(list(cache.iterdir()), [])
            self.assertFalse(summary.exists())

    def test_green_second_is_absence_only_with_different_pair_and_original_cache_marker(self):
        """A different valid pair passes after partial removal, without a reset."""
        import tempfile
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            workspace, cache, summary = root / 'workspace', root / 'cache', root / 'summary'
            workspace.mkdir()
            cache.mkdir()
            first = self.execute(workspace, cache, summary)
            self.assertEqual(first.returncode, 0, first.stderr)
            self.assertIn(self.fixture['markers'], summary.read_text())
            name = '.runner-reset-123-2'
            for directory in (workspace, cache):
                self.assertEqual((directory / name).read_text(), 'synthetic reset marker\n')
            original_summary = summary.read_text()
            (workspace / name).unlink()
            # The correct pair still catches the original cache marker.
            retained = self.execute(workspace, cache, summary, 'second', self.fixture['markers'])
            self.assertEqual(retained.returncode, 1, retained.stderr)
            different_pair = 'workspace/.runner-reset-456-3,tool-cache/.runner-reset-456-3'
            result = self.execute(workspace, cache, summary, 'second', different_pair)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn('Host reset evidence is still required.', result.stdout)
            self.assertEqual(list(workspace.iterdir()), [])
            self.assertEqual(list(cache.iterdir()), [cache / name])
            self.assertEqual((cache / name).read_text(), 'synthetic reset marker\n')
            self.assertEqual(summary.read_text(), original_summary)

    def test_second_absence_only_rejects_either_supplied_marker(self):
        """Either supplied marker alone fails the absence check, without cleanup."""
        import tempfile
        for location in ('workspace', 'cache'):
            with self.subTest(location=location), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                workspace, cache, summary = root / 'workspace', root / 'cache', root / 'summary'
                workspace.mkdir()
                cache.mkdir()
                marker = root / location / '.runner-reset-123-2'
                marker.write_text('retained synthetic marker\n')
                result = self.execute(workspace, cache, summary, 'second', self.fixture['markers'])
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn('reset marker still present', result.stderr)
                self.assertEqual(marker.read_text(), 'retained synthetic marker\n')
                self.assertFalse(summary.exists())

    def test_second_absence_only_rejects_workspace_leftover_entries(self):
        """Absent supplied markers do not excuse unrelated workspace entries."""
        import tempfile
        for kind in ('file', 'directory'):
            with self.subTest(kind=kind), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                workspace, cache, summary = root / 'workspace', root / 'cache', root / 'summary'
                workspace.mkdir()
                cache.mkdir()
                leftover = workspace / '.unrelated-leftover'
                if kind == 'file':
                    leftover.write_text('synthetic workspace content')
                else:
                    leftover.mkdir()
                result = self.execute(workspace, cache, summary, 'second', self.fixture['markers'])
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn('workspace contains leftover entries', result.stderr)
                self.assertTrue(leftover.exists())
                self.assertEqual(list(cache.iterdir()), [])
                self.assertFalse(summary.exists())

    def test_second_absence_only_rejects_malformed_marker_pairs(self):
        """Even empty roots require a well-formed pair with equal marker names."""
        import tempfile
        for markers in self.fixture['invalid_markers']:
            with self.subTest(markers=markers), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                workspace, cache, summary = root / 'workspace', root / 'cache', root / 'summary'
                workspace.mkdir()
                cache.mkdir()
                result = self.execute(workspace, cache, summary, 'second', markers)
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn('markers must be the exact pair', result.stderr)
                self.assertEqual(list(workspace.iterdir()), [])
                self.assertEqual(list(cache.iterdir()), [])
                self.assertFalse(summary.exists())

    def test_first_rejects_either_existing_marker_before_absence_only_second(self):
        """First refuses an existing marker in either root and preserves it."""
        import tempfile
        for location in ('workspace', 'cache'):
            with self.subTest(location=location), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                workspace, cache, summary = root / 'workspace', root / 'cache', root / 'summary'
                workspace.mkdir()
                cache.mkdir()
                marker = root / location / '.runner-reset-123-2'
                marker.write_text('existing synthetic evidence')
                result = self.execute(workspace, cache, summary)
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn('reset marker still present', result.stderr)
                self.assertEqual(marker.read_text(), 'existing synthetic evidence')
                other = cache if location == 'workspace' else workspace
                self.assertEqual(list(other.iterdir()), [])
                self.assertFalse(summary.exists())

    def test_markers_survive_success_and_failure_until_reset(self):
        import tempfile
        for phase, code in (('first', 0), ('failed-first', 1)):
            with self.subTest(phase=phase), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                workspace, cache, summary = root / 'workspace', root / 'cache', root / 'summary'
                workspace.mkdir()
                cache.mkdir()
                (cache / 'installed-tool').write_text('synthetic cache content')
                result = self.execute(workspace, cache, summary, phase=phase)
                self.assertEqual(result.returncode, code, result.stderr)
                self.assertIn(self.fixture['markers'], summary.read_text())
                self.assertNotIn(str(root), result.stdout + result.stderr + summary.read_text())
                for directory in (workspace, cache):
                    self.assertEqual((directory / '.runner-reset-123-2').read_text(), 'synthetic reset marker\n')
                # Both retained markers, then a cache-only remnant, must fail.
                result = self.execute(workspace, cache, summary, 'second', self.fixture['markers'])
                self.assertNotEqual(result.returncode, 0)
                (workspace / '.runner-reset-123-2').unlink()
                result = self.execute(workspace, cache, summary, 'second', self.fixture['markers'])
                self.assertNotEqual(result.returncode, 0)
                (cache / '.runner-reset-123-2').unlink()
                result = self.execute(workspace, cache, summary, 'second', self.fixture['markers'])
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual((cache / 'installed-tool').read_text(), 'synthetic cache content')

    def test_second_rejects_leftovers_and_dangling_links(self):
        import tempfile
        for kind in ('file', 'hidden directory', 'dangling workspace link', 'dangling cache marker'):
            with self.subTest(kind=kind), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                workspace, cache = root / 'workspace', root / 'cache'
                workspace.mkdir()
                cache.mkdir()
                target = workspace / '.leftover'
                if kind == 'file':
                    target.write_text('synthetic')
                elif kind == 'hidden directory':
                    target.mkdir()
                elif kind == 'dangling workspace link':
                    target.symlink_to(root / 'absent')
                else:
                    (cache / '.runner-reset-123-2').symlink_to(root / 'absent')
                result = self.execute(workspace, cache, root / 'summary', 'second', self.fixture['markers'])
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('FAIL:', result.stderr)

    def test_bad_inputs_fail_without_writes(self):
        import tempfile
        cases = [('second', marker, {}) for marker in self.fixture['invalid_markers']]
        cases += [('unknown', '', {}), ('first', self.fixture['markers'], {}),
                  ('first', '', {'GITHUB_RUN_ID': '../escape'}),
                  ('first', '', {'GITHUB_RUN_ATTEMPT': '0'})]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            workspace, cache, summary = root / 'workspace', root / 'cache', root / 'summary'
            workspace.mkdir()
            cache.mkdir()
            for phase, markers, overrides in cases:
                with self.subTest(phase=phase, markers=markers, overrides=overrides):
                    result = self.execute(workspace, cache, summary, phase, markers, **overrides)
                    self.assertNotEqual(result.returncode, 0)
                    self.assertEqual(list(workspace.iterdir()), [])
                    self.assertEqual(list(cache.iterdir()), [])
                    self.assertFalse(summary.exists())

    def test_cancellation_leaves_both_markers(self):
        import os
        import signal
        import subprocess
        import tempfile
        import time
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            workspace, cache, summary = root / 'workspace', root / 'cache', root / 'summary'
            workspace.mkdir()
            cache.mkdir()
            process = self.execute(workspace, cache, summary, 'cancel-first', background=True)
            try:
                deadline = time.monotonic() + 5
                while not summary.exists() and process.poll() is None and time.monotonic() < deadline:
                    time.sleep(0.01)
                self.assertTrue(summary.exists(), 'cancel-first did not publish its markers')
                # Exercise the actual wait, without waiting ten minutes or
                # claiming that a local signal proves GitHub cancellation.
                with self.assertRaises(subprocess.TimeoutExpired):
                    process.communicate(timeout=0.1)
            finally:
                if process.poll() is None:
                    os.killpg(process.pid, signal.SIGTERM)
                process.communicate(timeout=5)
            self.assertNotEqual(process.returncode, 0)
            self.assertIn(self.fixture['markers'], summary.read_text())
            for directory in (workspace, cache):
                self.assertTrue((directory / '.runner-reset-123-2').is_file())
            result = self.execute(workspace, cache, summary, 'second', self.fixture['markers'])
            self.assertNotEqual(result.returncode, 0)

    def test_unavailable_or_unsafe_cache_is_not_created_or_followed(self):
        import tempfile
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            workspace, cache, summary = root / 'workspace', root / 'cache', root / 'summary'
            workspace.mkdir()
            cache.mkdir()
            alias = root / 'alias'
            alias.symlink_to(cache, target_is_directory=True)
            nested = workspace / 'nested'
            nested.mkdir()
            for candidate in (root / 'absent', alias, workspace, nested, root, Path('/'), Path('relative')):
                with self.subTest(cache=candidate):
                    result = self.execute(workspace, candidate, summary)
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn('FAIL:', result.stderr)
                    self.assertNotIn(str(root), result.stderr)
                    self.assertEqual(list(cache.iterdir()), [])
                    self.assertEqual(list(nested.iterdir()), [])
                    self.assertFalse(summary.exists())
            self.assertFalse((root / 'absent').exists())

    def test_cache_collision_is_not_overwritten(self):
        import tempfile
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            workspace, cache, summary = root / 'workspace', root / 'cache', root / 'summary'
            workspace.mkdir()
            cache.mkdir()
            marker = cache / '.runner-reset-123-2'
            marker.write_text('existing synthetic evidence')
            result = self.execute(workspace, cache, summary)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(marker.read_text(), 'existing synthetic evidence')
            self.assertEqual(list(workspace.iterdir()), [])
            self.assertFalse(summary.exists())


if __name__ == "__main__":
    unittest.main()
