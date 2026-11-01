"""Exercise the shipped offline preflight CLI with two synthetic artifact sites."""
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
FIXTURES = Path(__file__).resolve().parent / 'fixtures'


class DualSiteCLI(unittest.TestCase):
    def probe(self, site, artifacts):
        result = subprocess.run([sys.executable, str(ROOT / 'tools/provisioning/preflight.py'),
            '--offline', '--manifest', str(FIXTURES / ('site-' + site + '.json')),
            '--artifact-dir', str(artifacts)], capture_output=True, text=True, timeout=20)
        self.assertEqual(result.stderr, '')
        return result.returncode, json.loads(result.stdout)

    def test_both_sites_exact_bytes_and_cross_site_substitution(self):
        for site, other in (('a', 'b'), ('b', 'a')):
            with self.subTest(site=site):
                first = self.probe(site, FIXTURES / ('artifacts-' + site))
                self.assertEqual(first[0], 0)
                self.assertEqual(first[1]['status'], 'ready')
                self.assertIn({'location': '/artifacts/4', 'consumer': 'homelab-ops-launch',
                               'status': 'verified'}, first[1]['plan'])
                self.assertEqual(first, self.probe(site, FIXTURES / ('artifacts-' + site)))
                code, result = self.probe(site, FIXTURES / ('artifacts-' + other))
                self.assertEqual(code, 3)
                self.assertEqual(result['status'], 'blocked')

    def test_each_site_rejects_only_the_other_sites_launcher(self):
        for site, other in (('a', 'b'), ('b', 'a')):
            with self.subTest(site=site), tempfile.TemporaryDirectory() as tmp:
                artifacts = Path(tmp) / 'artifacts'
                shutil.copytree(FIXTURES / ('artifacts-' + site), artifacts)
                filename = 'homelab-ops-launch.txt'
                shutil.copyfile(FIXTURES / ('artifacts-' + other) / filename, artifacts / filename)
                code, result = self.probe(site, artifacts)
                self.assertEqual(code, 3)
                self.assertEqual(result['diagnostics'], [
                    {'location': '/artifacts/4', 'category': 'digest_mismatch'}])

    def test_each_site_rejects_every_corrupt_or_missing_artifact(self):
        for site in ('a', 'b'):
            with tempfile.TemporaryDirectory() as tmp:
                artifacts = Path(tmp) / 'artifacts'
                shutil.copytree(FIXTURES / ('artifacts-' + site), artifacts)
                for path in sorted(artifacts.iterdir()):
                    original = path.read_bytes()
                    for mutation in ('corrupt', 'missing'):
                        with self.subTest(site=site, file=path.name, mutation=mutation):
                            if mutation == 'corrupt':
                                path.write_bytes(b'synthetic corruption')
                            else:
                                path.unlink()
                            code, result = self.probe(site, artifacts)
                            self.assertEqual(code, 3)
                            self.assertEqual(result['status'], 'blocked')
                            self.assertIn('digest_mismatch' if mutation == 'corrupt' else 'artifact_missing',
                                          [d['category'] for d in result['diagnostics']])
                            path.write_bytes(original)
