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


def step_by_id(workflow, ident):
    return next(step for step in workflow['jobs']['required']['steps'] if step.get('id') == ident)


class PolicyRegressionTests(unittest.TestCase):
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
        script = step_by_id(workflow, 'openssh')['run']
        seen = set()
        for name, changed in openssh_script_mutations(script):
            self.assertNotIn(name, seen)
            seen.add(name)
            with self.subTest(mutation=name):
                self.assertNotEqual(script.strip(), changed.strip())
                candidate = copy.deepcopy(workflow)
                step_by_id(candidate, 'openssh')['run'] = changed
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
        step_by_id(workflow, 'openssh')['run'] = (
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
        step_by_id(workflow, 'openssh').update({
            'name': 'Install OpenSSH test dependency',
            'shell': POLICY.SHELL, 'run': OLD_OPENSSH_SCRIPT})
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


def evaluate(text, context):
    import re
    text = text.strip()
    if text.startswith('${{'):
        text = text[3:-2].strip()
    pattern = re.compile(r"\s*('(?:[^']|'')*'|[A-Za-z_][A-Za-z0-9_.-]*|&&|\|\||==|!=|[(),])")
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
        with self.assertRaises(POLICY.PolicyError): POLICY.check(workflow)

    def test_native_wrapper_refuses_inherited_shell_environment(self):
        import os
        import subprocess
        import tempfile
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp) / 'unsafe.yml'
            target.write_text(self.source.replace("    if: 'always()'", "    unsafe-if: 'always()'", 1))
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
        guard = step_by_id(self.workflow, 'submitted')['if']
        for expected, overrides in cases:
            with self.subTest(context=overrides):
                self.assertEqual(evaluate(guard, event_context(**overrides)), expected)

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
        for job in ('submitted',):
            for clause in clauses:
                workflow = copy.deepcopy(self.workflow)
                guard = step_by_id(workflow, job)['if']
                self.assertIn(clause, guard)
                step_by_id(workflow, job)['if'] = guard.replace(clause, 'true')
                with self.subTest(job=job, clause=clause):
                    self.reject(workflow)


    def test_divergent_pr_build_and_dependencies_use_the_event_merge(self):
        import os
        import shlex
        import subprocess
        import tempfile

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            workspace = root / 'source'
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

            steps = self.workflow['jobs']['required']['steps']
            boundary = steps.index(step_by_id(self.workflow, 'merge_checkout'))
            jobs = {'light': {'steps': steps[:boundary]}, 'event': {'steps': steps[boundary:-1]}}
            event_steps = jobs['event']['steps']
            build = next(step for step in event_steps if step.get('run') == 'npm run build')
            # Stand in for npm dispatch so the Python suite needs no Node install.
            # The fixture's build links a consumer to a separate shell export.
            npm = root / 'npm'
            npm.write_text('#!/bin/bash\n[ "$*" = "run build" ] || exit 2\n'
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
            (workspace / '.npmrc').write_text('workspaces=true\n')
            ancestor = commit('Common ancestor')
            exports.write_text('renamed_export() { :; }\nexport -f renamed_export\n')
            for path in dependencies:
                (workspace / path).write_text('advanced base\n')
            (workspace / '.npmrc').write_text('workspaces=false\n')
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
            # Model the pinned checkout's ref selection with separate job
            # workspace roots and observe HEAD in the actual step directories.
            def checkout(job, expected_ref, revision):
                steps = jobs[job]['steps']
                checkouts = [step for step in steps
                             if step.get('uses', '').startswith('actions/checkout@')]
                self.assertEqual(checkouts, steps[:1])
                options = checkouts[0]['with']
                self.assertEqual(options.get('ref'), expected_ref)
                self.assertNotIn('path', options)
                job_root = root / job
                git('clone', '-q', str(workspace), str(job_root))
                git('checkout', '-q', '--detach', revision, cwd=job_root)
                return job_root

            light_root = checkout('light', '${{ github.event.pull_request.head.sha || github.sha }}', head)
            event_root = checkout('event', None, merge)
            self.assertEqual((light_root / '.npmrc').read_text(), 'workspaces=true\n')
            self.assertEqual((event_root / '.npmrc').read_text(), 'workspaces=false\n')
            for step in jobs['light']['steps'][1:]:
                cwd = light_root / step.get('working-directory', '.')
                self.assertEqual(git('rev-parse', 'HEAD', cwd=cwd), head)
            for step in event_steps[1:]:
                with self.subTest(step=step.get('name', step.get('run', step.get('uses')))):
                    cwd = event_root / step.get('working-directory', '.')
                    self.assertEqual(git('rev-parse', 'HEAD', cwd=cwd), merge)
            result = run_build(event_root / build['working-directory'])
            self.assertEqual(result.returncode, 127, result.stderr)
            self.assertIn('previous_export: command not found', result.stderr)
            for path in dependencies[1:]:
                self.assertEqual((event_root / path).read_text(), 'advanced base\n')
            node = next(step for step in event_steps if step.get('id') == 'ui_node')
            lockfile = event_root / node['with']['cache-dependency-path']
            self.assertEqual(lockfile, event_root / 'ui/package-lock.json')
            self.assertEqual(lockfile.read_text(), 'advanced base\n')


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
        guard = step_by_id(self.workflow, 'submitted')['if']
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
        guard = POLICY.expression(step_by_id(original, 'submitted')['if'])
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
                {'if': step_by_id(parse((ROOT / '.github/workflows/ci.yml').read_text()), 'submitted')['if']})),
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
            step_by_id(candidate, 'submitted').pop('if')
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




class CIConsolidation(unittest.TestCase):
    def test_one_acquisition_and_no_cross_run_cancellation(self):
        workflow = parse((ROOT / '.github/workflows/ci.yml').read_text())
        self.assertEqual(set(workflow['jobs']), {'required'})
        self.assertEqual(workflow['jobs']['required']['name'], 'CI required result')
        self.assertEqual(workflow['concurrency'], {
            'group': 'ci-${{ github.workflow }}-${{ github.run_id }}',
            'cancel-in-progress': 'false'})

    def test_toolchain_cache_is_required_before_setup(self):
        workflow = parse((ROOT / '.github/workflows/ci.yml').read_text())
        steps = workflow['jobs']['required']['steps']
        ids = [step.get('id') for step in steps]
        self.assertIn('toolchain', ids)
        self.assertLess(ids.index('toolchain'), ids.index('scanner_go'))

    def test_native_results_fail_closed_for_every_outcome(self):
        import os
        import shlex
        import subprocess
        workflow = parse((ROOT / '.github/workflows/ci.yml').read_text())
        step = step_by_id(workflow, 'result')
        identifiers = {s['id'].upper() for s in workflow['jobs']['required']['steps'] if s['id'] != 'result'}
        self.assertEqual(set(step['env']), identifiers | {'FULL', 'EVENT_NAME'})
        for name in identifiers:
            self.assertEqual(step['env'][name], '${{ steps.' + name.lower() + '.outcome }}')
        heavy = {'PYTHON_CONTRACTS','OPENSSH','GO_BUILD','GO_VET','GO_TEST','GO_UMASK','RACE'}
        def run(env):
            return subprocess.run(shlex.split(step['shell'])[:-1] + ['-c', step['run']],
                                  env={'PATH':os.defpath, **env}, text=True, capture_output=True, timeout=5)
        for event in ('pull_request','push','workflow_dispatch'):
            for full in ('true','false'):
                baseline = dict.fromkeys(identifiers,'success') | {'FULL':full,'EVENT_NAME':event}
                self.assertEqual(run(baseline).returncode, 0)
                for name in identifiers:
                    for outcome in ('failure','cancelled','skipped','','unknown','$(exit 0)'):
                        optional = (name in heavy and full == 'false') or (name == 'IDENTITY' and event != 'pull_request')
                        result = run(baseline | {name:outcome})
                        self.assertEqual(result.returncode == 0, outcome == 'skipped' and optional, (name,outcome,event,full))
                        if outcome == 'failure': self.assertIn('failed',result.stderr)
                        if outcome == 'cancelled': self.assertIn('cancelled after job acquisition',result.stderr)
                    missing = dict(baseline); del missing[name]
                    self.assertNotEqual(run(missing).returncode, 0)
                skipped = baseline | {name:'skipped' for name in heavy}
                self.assertEqual(run(skipped).returncode == 0, full == 'false')
                self.assertNotEqual(run(skipped | {'TRUST':'skipped'}).returncode, 0)
        for key,value in (('FULL',''),('FULL','FALSE'),('FULL','unknown'),('EVENT_NAME','unknown')):
            self.assertNotEqual(run(baseline | {key:value}).returncode, 0)

    def test_independent_prerequisites_and_full_scope(self):
        workflow = parse((ROOT / '.github/workflows/ci.yml').read_text())
        steps = workflow['jobs']['required']['steps']
        identifiers = [s['id'] for s in steps]
        self.assertLess(identifiers.index('python_contracts'), identifiers.index('go_test'))
        dependencies = {
            'trust':('submitted',), 'decide':('trust',), 'toolchain':('trust',),
            'scanner_go':('toolchain',), 'scanner_install':('scanner_go',), 'scan':('scanner_install',),
            'hygiene':('trust',), 'identity':('trust',), 'merge_checkout':('trust',),
            'merge_trust':('merge_checkout',), 'profile_parser':('merge_trust',),
            'profile':('profile_parser',), 'python_contracts':('profile_parser',),
            'openssh':('merge_trust','scanner_go'),
            **dict.fromkeys(('go_build','go_vet','go_test','go_umask','race'), ('merge_trust','scanner_go','openssh')),
            'ui_node':('merge_trust',), 'ui_dependencies':('ui_node',),
            'ui_test':('ui_dependencies',), 'ui_build':('ui_dependencies',)}
        heavy = {'python_contracts','openssh','go_build','go_vet','go_test','go_umask','race'}
        for ident, deps in dependencies.items():
            guard = step_by_id(workflow,ident)['if']
            for full in ('true','false','','unknown'):
                for outcome in ('success','failure','cancelled','skipped',''):
                    for dep in deps:
                        context = dict.fromkeys(('steps.'+key+'.outcome' for key in identifiers), 'failure')
                        context.update({'steps.'+key+'.outcome':'success' for key in deps})
                        context.update({'steps.'+dep+'.outcome':outcome, 'steps.decide.outputs.full':full,
                                        'github.event_name':'pull_request'})
                        expected = outcome == 'success' and not (ident in heavy and full == 'false')
                        self.assertEqual(evaluate(guard,context), expected,(ident,dep,full,outcome))
        self.assertEqual(step_by_id(workflow,'result')['if'],'always()')

    def test_toolchain_absence_and_wrong_version_cannot_trigger_download(self):
        import os
        import subprocess
        import tempfile
        step = step_by_id(parse((ROOT / '.github/workflows/ci.yml').read_text()), 'toolchain')
        with tempfile.TemporaryDirectory() as tmp:
            cache = Path(tmp)
            env = {'PATH':os.defpath,'RUNNER_TOOL_CACHE':str(cache)}
            def run():
                return subprocess.run(['bash','-e','-u','-o','pipefail','-c',step['run']],env=env,capture_output=True)
            self.assertNotEqual(run().returncode,0)
            directory=cache/'go/1.24.11/x64/bin'; directory.mkdir(parents=True)
            marker=cache/'go/1.24.11/x64.complete'; marker.touch()
            go=directory/'go'; go.write_text('#!/bin/sh\necho "go version go1.24.10 linux/amd64"\n'); go.chmod(0o755)
            self.assertNotEqual(run().returncode,0)
            go.write_text('#!/bin/sh\necho "go version go1.24.11 linux/amd64"\n')
            self.assertEqual(run().returncode,0)
            marker.unlink()
            self.assertNotEqual(run().returncode,0)

    def test_each_field_and_security_mutation_is_effective_and_rejected(self):
        from mutation_sweep import cases, parseable_equal
        baseline=parse((ROOT / '.github/workflows/ci.yml').read_text())
        seen=set()
        for name,text in cases(baseline):
            self.assertNotIn(name,seen); seen.add(name)
            self.assertFalse(parseable_equal(text,baseline),name)
            with self.subTest(mutation=name), self.assertRaises(POLICY.PolicyError):
                POLICY.check(parse(text))
        self.assertGreater(len(seen),1000)

    def test_job_budget_exceeds_sum_of_bounded_steps(self):
        workflow=parse((ROOT / '.github/workflows/ci.yml').read_text())
        job=workflow['jobs']['required']
        self.assertLess(sum(int(step['timeout-minutes']) for step in job['steps']),int(job['timeout-minutes']))
        self.assertEqual((ROOT/'tests/ci/fixtures/safe.yml').read_bytes(),(ROOT/'.github/workflows/ci.yml').read_bytes())


if __name__ == "__main__":
    unittest.main()
