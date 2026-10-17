"""WP-9 acceptance: explicit supported scope and required offline gates."""
import copy
from pathlib import Path
import subprocess
import tempfile
import unittest

from test_workflow_policy import POLICY, ROOT, parse
from mutation_sweep import yaml


PACKAGES = ('./internal/opsmcp', './cmd/homelab-ops-mcp',
            './internal/responsesbridge', './cmd/responses-bridge',
            './internal/evalscore', './cmd/homelab-eval-score')
RACE = 'go test -race ' + ' '.join(PACKAGES) + ' -count=1 -timeout=10m'
ORDINARY = 'go test ' + ' '.join(PACKAGES) + ' -count=1 -timeout=10m'


class ActiveGates(unittest.TestCase):
    def setUp(self):
        self.workflow = parse((ROOT / '.github/workflows/ci.yml').read_text())

    def test_openssh_presence_check_with_isolated_path(self):
        step = self.workflow['jobs']['go']['steps'][2]
        self.assertEqual(step['name'], 'Check OpenSSH test dependencies')
        self.assertEqual(step['shell'], '/bin/bash --noprofile --norc -p -e -o pipefail {0}')
        self.assertEqual(self.workflow['jobs']['go']['timeout-minutes'], '20')
        # Only synthetic executables are visible. They fail if invoked: this
        # must check presence, never execute a tool, install or access a network.
        for available in ((), ('ssh',), ('ssh-keygen',), ('ssh', 'ssh-keygen')):
            with self.subTest(available=available), tempfile.TemporaryDirectory() as tmp:
                marker = Path(tmp) / 'executed'
                for tool in available:
                    executable = Path(tmp) / tool
                    executable.write_text('#!/bin/bash\nprintf invoked > "' + str(marker) + '"\nexit 99\n')
                    executable.chmod(0o755)
                process = subprocess.run(
                    ['/bin/bash', '--noprofile', '--norc', '-p', '-e', '-o', 'pipefail', '-c', step['run']],
                    env={'PATH': tmp}, capture_output=True, text=True, timeout=5)
                missing = [tool for tool in ('ssh', 'ssh-keygen') if tool not in available]
                self.assertEqual(process.returncode, 1 if missing else 0)
                if missing:
                    self.assertIn(missing[0], process.stderr)
                    self.assertIn('PATH', process.stderr)
                    self.assertIn('runner image must provide openssh-client', process.stderr)
                else:
                    self.assertEqual(process.stderr, '')
                self.assertFalse(marker.exists())

    def test_openssh_step_name_and_script_are_pinned(self):
        step = self.workflow['jobs']['go']['steps'][2]
        for key, value in (('name', 'Install OpenSSH test dependency'),
                           ('run', 'true'), ('run', step['run'].replace('ssh-keygen', 'ssh'))):
            with self.subTest(key=key, value=value):
                candidate = copy.deepcopy(self.workflow)
                candidate['jobs']['go']['steps'][2][key] = value
                with self.assertRaises(POLICY.PolicyError):
                    POLICY.check(candidate)

    def test_race_summary_names_its_executed_scope(self):
        jobs = self.workflow['jobs']
        self.assertEqual(jobs['race']['name'],
                         'Go race detector (ops, bridge and scorer packages)')
        self.assertEqual(jobs['race']['needs'], 'race-packages')
        self.assertEqual(jobs['race-packages']['strategy']['matrix']['include'],
                         [{'scope': 'supported ops, bridge and scorer'}])
        self.assertIn(RACE, [s.get('run', '').strip()
                             for s in jobs['race-packages']['steps']])

    def test_exact_active_package_inventory_exists(self):
        # Do not glob packages into a command: an absent package must fail.
        for package in PACKAGES:
            with self.subTest(package=package):
                directory = ROOT / package
                self.assertTrue(directory.is_dir())
                self.assertTrue(list(directory.glob('*.go')))
                self.assertTrue(list(directory.glob('*_test.go')))
        steps = self.workflow['jobs']['race-packages']['steps']
        self.assertIn(RACE, [s.get('run', '').strip() for s in steps])

    def test_both_umasks_and_full_compatibility_gates(self):
        jobs = self.workflow['jobs']
        self.assertEqual(jobs['umask']['strategy'], {
            'fail-fast': 'false', 'matrix': {'umask': ['022', '077']}})
        self.assertIn("umask '${{ matrix.umask }}'\n" + ORDINARY,
                      [s.get('run', '').strip() for s in jobs['umask']['steps']])
        for command in ('go build ./...', 'go vet ./...', 'go test ./... -count=1'):
            self.assertIn(command, [s.get('run') for s in jobs['go']['steps']])

    def test_all_python_suites_and_dual_site_preflight_are_required(self):
        jobs = self.workflow['jobs']
        scripts = '\n'.join(s.get('run', '') for s in jobs['python-contracts']['steps'])
        for suite in ('ci', 'profiles', 'provisioning', 'contracts'):
            self.assertIn('-m unittest discover -s tests/' + suite, scripts)
        self.assertIn('tests/profiles/validate_templates.py',
                      '\n'.join(s.get('run', '') for s in jobs['profiles']['steps']))
        for site in ('a', 'b'):
            self.assertIn('tools/provisioning/preflight.py --offline --manifest '
                          'tests/provisioning/fixtures/site-' + site + '.json --artifact-dir '
                          'tests/provisioning/fixtures/artifacts-' + site, scripts)

    def test_new_jobs_cannot_lose_trust_or_required_results(self):
        for job in ('profiles', 'python-contracts', 'umask'):
            self.assertIn(job, self.workflow['jobs'])
            for mutation in ('guard', 'needs', 'step'):
                with self.subTest(job=job, mutation=mutation), tempfile.TemporaryDirectory() as tmp:
                    candidate = copy.deepcopy(self.workflow)
                    if mutation == 'guard':
                        del candidate['jobs'][job]['if']
                    elif mutation == 'needs':
                        candidate['jobs']['required']['needs'].remove(job)
                    else:
                        candidate['jobs'][job]['steps'][-1]['if'] = 'false'
                    path = Path(tmp) / 'workflow.yml'
                    path.write_text(yaml(candidate))
                    with self.assertRaises(POLICY.PolicyError):
                        POLICY.check_path(path)

    def test_parser_dependency_is_exactly_pinned(self):
        POLICY.check_requirements(ROOT / 'tests/requirements.txt')
        for text in ('PyYAML\n', 'PyYAML>=6.0.3\n', 'PyYAML==6.0.2\n',
                     'PyYAML==6.0.3\nother==1.0.0\n', '-r other.txt\n', ''):
            with self.subTest(text=text), tempfile.TemporaryDirectory() as tmp:
                path = Path(tmp) / 'requirements.txt'
                path.write_text(text)
                with self.assertRaises(POLICY.PolicyError):
                    POLICY.check_requirements(path)
