"""WP-9 acceptance: explicit supported scope and required offline gates."""
import copy
import os
from pathlib import Path
import shlex
import subprocess
import tempfile
import unittest

from test_workflow_policy import POLICY, ROOT, parse, step_by_id
from mutation_sweep import yaml


PACKAGES = ('./internal/opsmcp', './cmd/homelab-ops-mcp',
            './internal/responsesbridge', './cmd/responses-bridge',
            './internal/evalscore', './cmd/homelab-eval-score')
RACE = POLICY.RACE_SCRIPT
ORDINARY = 'go test ' + ' '.join(PACKAGES) + ' -count=1 -timeout=10m'


class ActiveGates(unittest.TestCase):
    def setUp(self):
        self.workflow = parse((ROOT / '.github/workflows/verify.yml').read_text())

    def run_openssh_check(self, root, trusted, workspace, path, resolver=None):
        step = step_by_id(self.workflow, 'openssh')
        self.assertEqual(step['name'], 'Verify system OpenSSH')
        self.assertEqual(step['shell'], '/bin/bash --noprofile --norc -p -e -o pipefail {0}')
        self.assertEqual(self.workflow['jobs']['go-build']['timeout-minutes'], '45')
        # Render only the fixed tool directory; the absolute system resolver
        # stays unchanged. Use the exact fresh shell entry, with a script file.
        script = root / 'presence.sh'
        body = step['run'].replace('/usr/bin/$tool', str(trusted) + '/$tool')
        if resolver is not None:
            # Explicit resolver-failure variant; ordinary runtime cases keep
            # the real absolute resolver and exercise actual filesystem paths.
            body = body.replace('/usr/bin/readlink', shlex.quote(str(resolver)))
        script.write_text(body)
        env = {'PATH': path}
        if workspace is not None:
            env['GITHUB_WORKSPACE'] = str(workspace)
        process = subprocess.run(
            shlex.split(step['shell'])[:-1] + [str(script)],
            cwd=root / 'checkout [synthetic]', env=env,
            capture_output=True, text=True, timeout=5)
        self.assertFalse((root / 'executed').exists(), 'must not execute any synthetic tool')
        self.assertEqual(process.stdout, '')
        return process

    def synthetic_tool(self, root, target):
        target.write_text('#!/bin/bash\nprintf invoked > ' +
                          shlex.quote(str(root / 'executed')) + '\nexit 99\n')
        target.chmod(0o755)

    def openssh_layout(self, root):
        workspace = root / 'checkout [synthetic]'
        trusted = root / 'trusted bin'
        empty = root / 'empty'
        for directory in (workspace, workspace / 'bin', trusted, empty):
            directory.mkdir()
        # Poison both current-directory and bin lookups, including resolver
        # names: an unqualified helper must not be trusted either.
        for directory in (workspace, workspace / 'bin'):
            for tool in ('ssh', 'ssh-keygen', 'readlink', 'realpath'):
                self.synthetic_tool(root, directory / tool)
        paths = ('', '.', ':' + str(empty), str(empty) + ':',
                 str(empty) + '::' + str(empty), 'bin', './bin',
                 'bin:' + str(empty), './bin:' + str(empty),
                 str(workspace / 'bin'), str(workspace / 'bin') + ':' + str(empty),
                 str(workspace / 'bin') + ':' + str(trusted), str(empty), str(trusted))
        return workspace, trusted, paths

    def test_openssh_ignores_hostile_path_and_requires_executable_regular_files(self):
        states = ('executable', 'missing', 'nonexecutable', 'directory', 'workspace-link')
        # Test either tool independently and both together, with checkout,
        # empty and trusted-only PATHs. Only two valid trusted tools may pass.
        for states_pair in ((a, b) for a in states for b in states):
            with self.subTest(states=states_pair), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                workspace, trusted, paths = self.openssh_layout(root)
                invalid = []
                for tool, state in zip(('ssh', 'ssh-keygen'), states_pair):
                    target = trusted / tool
                    if state in ('executable', 'nonexecutable'):
                        self.synthetic_tool(root, target)
                        if state == 'nonexecutable':
                            target.chmod(0o644)
                    elif state == 'directory':
                        target.mkdir()
                    elif state == 'workspace-link':
                        target.symlink_to(workspace / 'bin' / tool)
                    if state != 'executable':
                        invalid.append(tool)
                for path in paths:
                    with self.subTest(path=path):
                        process = self.run_openssh_check(root, trusted, workspace, path)
                        self.assertEqual(process.returncode, 1 if invalid else 0, process.stderr)
                        if invalid:
                            self.assertIn(invalid[0], process.stderr)
                            self.assertIn('runner image must provide openssh-client', process.stderr)
                        else:
                            self.assertEqual(process.stderr, '')

    def test_openssh_resolves_tool_and_workspace_symlinks(self):
        for kind in ('outside-link', 'relative-outside-link', 'workspace-link',
                     'relative-workspace-link', 'chain-to-workspace', 'directory-link',
                     'broken-link', 'trusted-directory-in-workspace'):
            for tool in ('ssh', 'ssh-keygen'):
                with self.subTest(kind=kind, tool=tool), tempfile.TemporaryDirectory() as tmp:
                    root = Path(tmp)
                    workspace, trusted, _ = self.openssh_layout(root)
                    # Resolve the workspace too; lexical comparisons of its
                    # symlink spelling would miss the checkout target.
                    alias = root / 'workspace-alias'
                    alias.symlink_to(workspace, target_is_directory=True)
                    outside = root / (workspace.name + '-outside')
                    outside.mkdir()
                    self.synthetic_tool(root, outside / tool)
                    if kind == 'trusted-directory-in-workspace':
                        trusted = root / 'trusted-alias'
                        trusted.symlink_to(workspace / 'bin', target_is_directory=True)
                    else:
                        other = 'ssh-keygen' if tool == 'ssh' else 'ssh'
                        self.synthetic_tool(root, trusted / other)
                        destinations = {
                            'outside-link': outside / tool,
                            'relative-outside-link': Path('..') / outside.name / tool,
                            'workspace-link': workspace / 'bin' / tool,
                            'relative-workspace-link': Path('..') / workspace.name / 'bin' / tool,
                            'chain-to-workspace': alias / 'bin' / tool,
                            'directory-link': outside,
                            'broken-link': root / 'missing',
                        }
                        (trusted / tool).symlink_to(destinations[kind])
                    process = self.run_openssh_check(root, trusted, alias, str(trusted))
                    allowed = kind in ('outside-link', 'relative-outside-link')
                    self.assertEqual(process.returncode, 0 if allowed else 1, process.stderr)
                    if not allowed:
                        self.assertIn(tool if kind != 'trusted-directory-in-workspace' else 'ssh',
                                      process.stderr)
                        self.assertIn('runner image must provide openssh-client', process.stderr)

    def test_openssh_workspace_must_resolve_to_an_absolute_directory(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            workspace, trusted, _ = self.openssh_layout(root)
            for tool in ('ssh', 'ssh-keygen'):
                self.synthetic_tool(root, trusted / tool)
            for value in (None, '', '.', 'bin', root / 'absent', trusted / 'ssh', '/'):
                with self.subTest(workspace=value):
                    process = self.run_openssh_check(root, trusted, value, str(trusted))
                    self.assertEqual(process.returncode, 1, process.stderr)
                    self.assertIn('GITHUB_WORKSPACE', process.stderr)
            # Trailing slash and dot components must not weaken containment.
            process = self.run_openssh_check(root, workspace / 'bin',
                                            str(workspace) + '/./', '')
            self.assertEqual(process.returncode, 1, process.stderr)
            self.assertIn('GITHUB_WORKSPACE', process.stderr)

    def test_openssh_r1_newline_workspace_cannot_hide_checkout_tools(self):
        # All six observed R1 survivors: each tool, each raw/aliased workspace.
        for kind in ('single-newline', 'double-newline', 'alias'):
            for tool in ('ssh', 'ssh-keygen'):
                with self.subTest(kind=kind, tool=tool), tempfile.TemporaryDirectory() as tmp:
                    root = Path(tmp)
                    _, trusted, _ = self.openssh_layout(root)
                    (root / 'ws').mkdir()  # Stripped sibling must exist.
                    real = root / ('ws\n\n' if kind == 'double-newline' else 'ws\n')
                    real.mkdir()
                    workspace = real
                    if kind == 'alias':
                        workspace = root / 'alias'
                        workspace.symlink_to(real, target_is_directory=True)
                    self.synthetic_tool(root, real / tool)
                    (trusted / tool).symlink_to(real / tool)
                    other = 'ssh-keygen' if tool == 'ssh' else 'ssh'
                    self.synthetic_tool(root, trusted / other)
                    process = self.run_openssh_check(root, trusted, workspace, '')
                    self.assertNotEqual(process.returncode, 0, process.stderr)
                    self.assertIn('GITHUB_WORKSPACE', process.stderr)
                    self.assertIn('newline or carriage return', process.stderr)

    def test_openssh_r2_newline_tool_cannot_borrow_sibling_file_checks(self):
        # All eight observed R2 survivors. Never open/execute the FIFO targets.
        for kind in ('nonexecutable', 'directory', 'fifo-0644', 'fifo-0755'):
            for tool in ('ssh', 'ssh-keygen'):
                with self.subTest(kind=kind, tool=tool), tempfile.TemporaryDirectory() as tmp:
                    root = Path(tmp)
                    workspace, trusted, _ = self.openssh_layout(root)
                    external = root / 'external'
                    external.mkdir()
                    self.synthetic_tool(root, external / tool)
                    target = external / (tool + '\n')
                    if kind == 'nonexecutable':
                        self.synthetic_tool(root, target)
                        target.chmod(0o644)
                    elif kind == 'directory':
                        target.mkdir()
                    else:
                        os.mkfifo(target)
                        target.chmod(0o644 if kind == 'fifo-0644' else 0o755)
                    (trusted / tool).symlink_to(target)
                    other = 'ssh-keygen' if tool == 'ssh' else 'ssh'
                    self.synthetic_tool(root, trusted / other)
                    process = self.run_openssh_check(root, trusted, workspace, '')
                    self.assertNotEqual(process.returncode, 0, process.stderr)
                    self.assertIn(tool, process.stderr)
                    self.assertIn('newline or carriage return', process.stderr)

    def test_openssh_normal_external_prefix_sibling_and_trailing_slash_pass(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _, trusted, _ = self.openssh_layout(root)
            workspace = root / 'ws'
            workspace.mkdir()
            sibling = root / 'ws2'
            sibling.mkdir()
            for tool in ('ssh', 'ssh-keygen'):
                self.synthetic_tool(root, sibling / tool)
                (trusted / tool).symlink_to(sibling / tool)
            for value in (str(workspace), str(workspace) + '/'):
                with self.subTest(workspace=value):
                    process = self.run_openssh_check(root, trusted, value, '')
                    self.assertEqual(process.returncode, 0, process.stderr)
                    self.assertEqual(process.stderr, '')

    def test_openssh_refuses_line_breaks_at_each_path_boundary(self):
        for suffix in ('\n', '\n\n', '\ninside', '\r', '\rinside', '\r\n'):
            for boundary in ('raw-workspace', 'resolved-workspace', 'ssh', 'ssh-keygen'):
                with self.subTest(suffix=suffix, boundary=boundary), tempfile.TemporaryDirectory() as tmp:
                    root = Path(tmp)
                    workspace, trusted, _ = self.openssh_layout(root)
                    for tool in ('ssh', 'ssh-keygen'):
                        self.synthetic_tool(root, trusted / tool)
                    if boundary == 'raw-workspace':
                        # Only the raw spelling is invalid; the target is normal.
                        alias = root / ('alias' + suffix)
                        alias.symlink_to(workspace, target_is_directory=True)
                        workspace = alias
                    elif boundary == 'resolved-workspace':
                        (root / 'ws').mkdir()
                        real = root / ('ws' + suffix)
                        real.mkdir()
                        workspace = root / 'alias'
                        workspace.symlink_to(real, target_is_directory=True)
                    else:
                        external = root / 'external'
                        external.mkdir()
                        self.synthetic_tool(root, external / boundary)
                        target = external / (boundary + suffix)
                        self.synthetic_tool(root, target)
                        (trusted / boundary).unlink()
                        (trusted / boundary).symlink_to(target)
                    process = self.run_openssh_check(root, trusted, workspace, '')
                    self.assertNotEqual(process.returncode, 0, process.stderr)
                    self.assertIn('newline or carriage return', process.stderr)
                    self.assertIn('GITHUB_WORKSPACE' if boundary.endswith('workspace') else boundary,
                                  process.stderr)

    def test_openssh_resolver_failure_with_valid_output_is_not_masked(self):
        for boundary in ('workspace', 'ssh', 'ssh-keygen'):
            with self.subTest(boundary=boundary), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                workspace, trusted, _ = self.openssh_layout(root)
                for tool in ('ssh', 'ssh-keygen'):
                    self.synthetic_tool(root, trusted / tool)
                target = workspace if boundary == 'workspace' else trusted / boundary
                resolver = root / 'failing-resolver'
                resolver.write_text(
                    '#!/bin/bash\nfor last; do :; done\n'
                    'if [ "$last" = ' + shlex.quote(str(target)) + ' ]; then\n'
                    '  printf %s ' + shlex.quote(str(target)) + '\n'
                    '  exit 37\nfi\nexec /usr/bin/readlink "$@"\n')
                resolver.chmod(0o755)
                process = self.run_openssh_check(root, trusted, workspace, '', resolver=resolver)
                self.assertNotEqual(process.returncode, 0, process.stderr)
                self.assertIn('GITHUB_WORKSPACE' if boundary == 'workspace' else boundary,
                              process.stderr)

    def test_openssh_step_name_and_script_are_pinned(self):
        step = step_by_id(self.workflow, 'openssh')
        for key, value in (('name', 'Install OpenSSH test dependency'),
                           ('run', 'true'), ('run', step['run'].replace('ssh-keygen', 'ssh'))):
            with self.subTest(key=key, value=value):
                candidate = copy.deepcopy(self.workflow)
                step_by_id(candidate, 'openssh')[key] = value
                with self.assertRaises(POLICY.PolicyError):
                    POLICY.check(candidate)

    def test_race_names_its_executed_scope(self):
        self.assertEqual(step_by_id(self.workflow, 'race')['name'], 'Run Go race shard')
        self.assertEqual(step_by_id(self.workflow, 'race')['run'].strip(), RACE)
        for package in PACKAGES:
            self.assertIn(package, RACE)

    def test_exact_active_package_inventory_exists(self):
        for package in PACKAGES:
            directory = ROOT / package
            self.assertTrue(directory.is_dir())
            self.assertTrue(list(directory.glob('*_test.go')))
        self.assertEqual(step_by_id(self.workflow, 'race')['run'].strip(), RACE)
        for package in PACKAGES:
            self.assertIn(package, RACE)

    def test_both_umasks_and_full_compatibility_gates(self):
        steps = [s for job in self.workflow['jobs'].values() for s in job['steps']]
        self.assertEqual(step_by_id(self.workflow, 'go_umask')['run'].strip(), 'umask 077\n' + ORDINARY)
        for command in ('go build ./...', 'go vet ./...'):
            self.assertIn(command, [s.get('run', '').strip() for s in steps])
        self.assertTrue(step_by_id(self.workflow, 'go_test')['run'].startswith('umask 022\n'))

    # Shard selection and umask 022 are executed in test_workflow_policy
    # (HostedWorkflow.test_go_shards_partition_every_package_with_umask_022).

    def test_full_go_test_step_without_package_limit_is_rejected(self):
        step_by_id(self.workflow, 'go_test')['run'] = 'umask 022\ngo test ./... -count=1 -timeout=25m'
        with self.assertRaisesRegex(POLICY.PolicyError, 'contract'):
            POLICY.check(self.workflow)

    def test_all_python_suites_and_dual_site_preflight_are_required(self):
        from test_python_contracts import runner
        jobs = self.workflow['jobs']
        self.assertEqual(step_by_id(self.workflow, 'python_contracts')['run'].strip(),
                         '"$RUNNER_TEMP/wp9-python/bin/python" scripts/run-python-contracts.py --group "$GROUP"')
        run = runner()
        tasks = {name: command[1:] for name, command, _ in run.contract_tasks()}
        expected_ci = sum(run.CI_SHARD_PARTS.get(i + 1, 1) for i in range(len(run.CI_SHARDS)))
        expected_prov = sum(run.PROVISIONING_SHARD_PARTS.get(i + 1, 1) for i in range(len(run.PROVISIONING_SHARDS)))
        self.assertEqual(len(tasks), expected_ci + expected_prov + 4)
        for label, directory in (('profiles', 'profiles'), ('recovery', 'contracts')):
            self.assertEqual(tasks['Test ' + label + ' contracts'],
                             ['-B', str(ROOT / 'scripts/run-python-contracts.py'), '--suite', directory])
        for index in range(len(run.PROVISIONING_SHARDS)):
            parts = run.PROVISIONING_SHARD_PARTS.get(index + 1, 1)
            if parts == 1:
                command = tasks[f'Test provisioning contracts (shard {index + 1})']
                self.assertEqual(command, ['-B', str(ROOT / 'scripts/run-python-contracts.py'),
                                           '--provisioning-shard', str(index + 1)])
            else:
                for p in range(1, parts + 1):
                    command = tasks[f'Test provisioning contracts (shard {index + 1}, part {p}/{parts})']
                    self.assertEqual(command, ['-B', str(ROOT / 'scripts/run-python-contracts.py'),
                                               '--provisioning-shard', str(index + 1), '--part', f'{p}/{parts}'])
        self.assertIn('tests/profiles/validate_templates.py',
                      '\n'.join(s.get('run', '') for job in jobs.values() for s in job['steps']))
        for site in ('a', 'b'):
            self.assertEqual(tasks['Offline synthetic site ' + site],
                             ['-B', 'tools/provisioning/preflight.py', '--offline', '--manifest',
                              'tests/provisioning/fixtures/site-' + site + '.json', '--artifact-dir',
                              'tests/provisioning/fixtures/artifacts-' + site])
        for index in range(len(run.CI_SHARDS)):
            parts = run.CI_SHARD_PARTS.get(index + 1, 1)
            if parts == 1:
                command = tasks[f'Test ci contracts (shard {index + 1})']
                self.assertEqual(command, ['-B', str(ROOT / 'scripts/run-python-contracts.py'),
                                           '--ci-shard', str(index + 1)])
            else:
                for p in range(1, parts + 1):
                    command = tasks[f'Test ci contracts (shard {index + 1}, part {p}/{parts})']
                    self.assertEqual(command, ['-B', str(ROOT / 'scripts/run-python-contracts.py'),
                                               '--ci-shard', str(index + 1), '--part', f'{p}/{parts}'])

    def test_every_checkout_is_followed_by_the_policy_check(self):
        for name, job in self.workflow['jobs'].items():
            self.assertEqual(job['runs-on'], 'ubuntu-24.04')
            steps = job['steps']
            for index, step in enumerate(steps):
                if step.get('uses', '').startswith('actions/checkout@'):
                    with self.subTest(job=name):
                        self.assertEqual(index, 0)
                        self.assertIn('check-ci-runner-policy.sh', steps[index + 1]['run'])
                        # Default success(): nothing runs after a failed checkout.
                        self.assertNotIn('if', step)
                        self.assertNotIn('if', steps[index + 1])

    def test_ui_working_directory_does_not_apply_to_policy_check(self):
        steps = self.workflow['jobs']['web-ui']['steps']
        self.assertNotIn('working-directory', steps[1])
        self.assertEqual([s['working-directory'] for s in steps if s.get('run', '').startswith('npm ')], ['ui'] * 3)
        for directory in ('.', 'ui', '/tmp'):
            candidate = copy.deepcopy(self.workflow)
            candidate['jobs']['web-ui']['steps'][1]['working-directory'] = directory
            with self.assertRaises(POLICY.PolicyError): POLICY.check(candidate)

    def test_jobs_cannot_lose_guards_needs_or_required_results(self):
        for job, fields in self.workflow['jobs'].items():
            for key in ('if', 'needs'):
                if key in fields:
                    candidate = copy.deepcopy(self.workflow)
                    candidate['jobs'][job].pop(key)
                    with self.subTest(job=job, key=key), self.assertRaises(POLICY.PolicyError):
                        POLICY.check(candidate)
            for index, step in enumerate(fields['steps']):
                if 'if' in step:
                    candidate = copy.deepcopy(self.workflow)
                    candidate['jobs'][job]['steps'][index].pop('if')
                    with self.subTest(job=job, step=step['id']), self.assertRaises(POLICY.PolicyError):
                        POLICY.check(candidate)
        candidate = copy.deepcopy(self.workflow)
        candidate['jobs']['merge-gate']['needs'].remove('go-race')
        with self.assertRaises(POLICY.PolicyError):
            POLICY.check(candidate)

    def test_parser_dependency_is_exactly_pinned(self):
        POLICY.check_requirements(ROOT / 'tests/requirements.txt')
        pinned = POLICY.REQUIREMENTS
        for text in ('PyYAML\n', 'PyYAML>=6.0.3\n', 'PyYAML==6.0.2\n', 'PyYAML==6.0.3\n',
                     pinned + '\nother==1.0.0\n', '-r other.txt\n', '',
                     pinned.rsplit(' --hash', 1)[0] + '\n',
                     pinned.replace('sha256:ba1c', 'sha256:ba1d') + '\n'):
            with self.subTest(text=text), tempfile.TemporaryDirectory() as tmp:
                path = Path(tmp) / 'requirements.txt'
                path.write_text(text)
                with self.assertRaises(POLICY.PolicyError):
                    POLICY.check_requirements(path)
