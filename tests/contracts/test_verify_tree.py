"""Offline tests for the pre-publication tree scanner (tools/publish/verify_tree.py).

Every planted value is assembled at runtime from fragments, so this file holds
no secret-shaped or private-topology literal for gitleaks or the hygiene check
to find. Trees and Git repositories are temporary; nothing touches the network.
"""
import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
SPEC = importlib.util.spec_from_file_location('verify_tree', ROOT / 'tools/publish/verify_tree.py')
verify_tree = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(verify_tree)


def join(*parts):
    return ''.join(parts)


def dotted(*octets):
    return '.'.join(str(o) for o in octets)


# Positive fixtures: one line per class, each value built from fragments.
PLANTED = {
    'private-key': join('-----BEGIN ', 'OPENSSH PRIVATE', ' KEY-----'),
    'token': join('gh', 'p_', 'Q' * 36),
    'jwt': join('ey', 'J', 'a' * 12, '.ey', 'J', 'b' * 12, '.', 'c' * 12),
    'bearer': join('Authorization: Bear', 'er ', 'Z' * 24),
    'basic-auth-url': join('https://', 'alice', ':', 'hunter2', '@', 'host.example.invalid/x'),
    'private-ipv4': join('addr ', dotted(10, 20, 30, 40)),
    'ula-ipv6': join('addr f', 'd12:3456::1'),
    'mac': join('hw ', ':'.join(['bc', '24', '11', '00', '00', '01'])),
    'email': join('mail ', 'someone', '@', 'mail', '.', 'example-provider', '.', 'org'),
    'cloudflare-access-team': join('see acme', '.cloudflare', 'access', '.com/cdn-cgi'),
    'uuid': join('id ', '3f2a9c1e', '-4b7d-4e2a-9f10-', '8c3d2e1f0a9b'),
    'upid': join('UP', 'ID:', 'node7:0001E240:00A1B2C3:6553F100:vzdump:101:root@pam:'),
    'home-path': join('/ho', 'me/', 'jdoe', '/.config/tool'),
    'session-link': join('see claude', '.ai/code/', 'session_', 'abc123'),
}

# Documentation values and placeholders that must never be findings.
# Further spellings that earlier versions missed; each must still be found.
VARIANTS = [
    ('private-ipv4', join('The host is ', dotted(192, 168, 7, 9), '.')),
    ('private-ipv4', join('see host.', dotted(172, 20, 0, 4), ' now')),
    ('ula-ipv6', join('prefix f', 'd3c:1a2b:99ff::/48 routed')),
    ('ula-ipv6', join('net f', 'c00:abcd:1234:: only')),
    ('home-path', join('cd /ho', 'me/', 'jdoe')),
    ('home-path', join('owner `/ho', 'me/', 'jdoe`.')),
    ('private-key', join('-----BEGIN ', 'PGP PRIVATE', ' KEY BLOCK-----')),
    ('token', join('ts', 'key-', 'auth-', 'k' * 24)),
    ('bearer', join('authorization: bear', 'er ', 'y' * 24)),
]

NEGATIVE = [
    join('addr ', dotted(192, 0, 2, 10), ' and ', dotted(203, 0, 113, 5), ' and ', dotted(127, 0, 0, 1)),
    join('addr 2001:db8::1'),
    join('mail ', 'bot', '@', 'users.noreply', '.github', '.com', ' and ', 'a', '@', 'example.invalid'),
    join('mail ', 'noreply', '@', 'anthropic', '.com', ' clone git', '@', 'github', '.com:org/repo'),
    join('hw ', ':'.join(['02', '00', '00', '00', '00', '01']), ' ', ':'.join(['ff'] * 6)),
    join('id ', '00000000-0000-4000-8000-000000000001'),
    join('/ho', 'me/<user>/x', ' /ho', 'me/user/x', ' /ho', 'me/.ssh/x'),
    join('https://', '<user>:<password>', '@', 'host.example.invalid'),
    join('https://', '$USER:$PASS', '@', 'host.example.invalid'),
    join('see example', '.cloudflare', 'access', '.com'),
    join('version ', dotted(1, 2, 3, 4, 5)),
]


def write(root, relative, text):
    path = Path(root) / relative
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)


def classes(report):
    return {f['class'] for f in report['findings']}


class RegexClasses(unittest.TestCase):
    def test_each_planted_class_is_found_without_its_value(self):
        for cls, line in PLANTED.items():
            with self.subTest(cls=cls), tempfile.TemporaryDirectory() as tmp:
                write(tmp, 'src/sample.txt', 'header\n' + line + '\n')
                report = verify_tree.scan(tmp)
                self.assertIn(cls, classes(report))
                self.assertFalse(report['ok'])
                hit = next(f for f in report['findings'] if f['class'] == cls)
                self.assertEqual((hit['path'], hit['line']), ('src/sample.txt', 2))
                rendered = json.dumps(report) + verify_tree.summary(report)
                for fragment in (line.split()[-1], line):
                    self.assertNotIn(fragment, rendered)

    def test_previously_missed_spellings_are_found(self):
        for cls, line in VARIANTS:
            with self.subTest(cls=cls, line=line), tempfile.TemporaryDirectory() as tmp:
                write(tmp, 'notes.txt', line + '\n')
                report = verify_tree.scan(tmp)
                self.assertEqual(sorted(classes(report)), [cls])
                rendered = json.dumps(report) + verify_tree.summary(report)
                self.assertNotIn(line, rendered)

    def test_class_inventory_is_exercised(self):
        planted = set(PLANTED) | {'unpublished-commit', 'dangling-link', 'symlink'}
        self.assertEqual(planted, set(verify_tree.CLASSES))

    def test_documentation_values_and_placeholders_are_not_findings(self):
        with tempfile.TemporaryDirectory() as tmp:
            write(tmp, 'notes.txt', '\n'.join(NEGATIVE) + '\n')
            report = verify_tree.scan(tmp)
            self.assertEqual(report['findings'], [], report['findings'])
            self.assertTrue(report['ok'])

    def test_synthetic_marker_exempts_private_ipv4_in_go_tests_only(self):
        address = dotted(10, 1, 2, 3)
        marked = f'x := "{address}" // hygiene:allow-synthetic: synthetic fixture address\n'
        with tempfile.TemporaryDirectory() as tmp:
            write(tmp, 'pkg/a_test.go', marked)
            write(tmp, 'pkg/a.go', marked)
            write(tmp, 'pkg/b_test.go', f'x := "{address}" // hygiene:allow-synthetic: short\n')
            report = verify_tree.scan(tmp)
            self.assertEqual(sorted(f['path'] for f in report['findings']), ['pkg/a.go', 'pkg/b_test.go'])

    def test_vcs_and_dependency_directories_are_skipped(self):
        with tempfile.TemporaryDirectory() as tmp:
            for skipped in ('.git/config', 'ui/node_modules/x/y.txt', 'a/__pycache__/m.txt'):
                write(tmp, skipped, PLANTED['token'] + '\n')
            self.assertTrue(verify_tree.scan(tmp)['ok'])


class Links(unittest.TestCase):
    def test_relative_links_must_resolve_inside_the_tree(self):
        with tempfile.TemporaryDirectory() as tmp:
            write(tmp, 'guide/target.md', '# Target\n')
            write(tmp, 'guide/dir/keep.txt', 'x\n')
            write(tmp, 'guide/page.md', '\n'.join([
                '[ok](target.md#section) [dir](dir/) [up](../guide/target.md)',   # 1 resolves
                '[missing](gone.md)',                                              # 2 dangling
                '[escape](../../outside.md)',                                      # 3 dangling
                '[web](https://example.invalid/x) [mail](mailto:a@example.invalid) [anchor](#top)',
                '```',
                '[in code](nowhere.md)',
                '```',
                'Inline `[code](nowhere.md)` is ignored.',
                '[ref]: missing-ref.md',                                           # 9 dangling
                '[root](/guide/target.md) [encoded](target%2Emd) ![img](pic.png)',  # 10 img dangling
            ]) + '\n')
            report = verify_tree.scan(tmp)
            got = [(f['path'], f['line']) for f in report['findings'] if f['class'] == 'dangling-link']
            self.assertEqual(got, [('guide/page.md', 2), ('guide/page.md', 3), ('guide/page.md', 9),
                                   ('guide/page.md', 10)])

    def test_links_are_checked_in_markdown_files_only(self):
        with tempfile.TemporaryDirectory() as tmp:
            write(tmp, 'code.go', '// see [x](missing.md)\n')
            self.assertTrue(verify_tree.scan(tmp)['ok'])


class Allowlist(unittest.TestCase):
    def allowlist(self, tmp, body):
        path = Path(tmp) / 'allow.toml'
        path.write_text('schema = 1\n' + body)
        return path

    def test_entries_cover_by_class_and_glob_with_reason_and_count(self):
        with tempfile.TemporaryDirectory() as tmp:
            tree = Path(tmp) / 'tree'
            write(tree, 'pkg/a_test.go', PLANTED['bearer'] + '\n' + PLANTED['bearer'] + '\n')
            write(tree, 'pkg/b.go', PLANTED['bearer'] + '\n')
            entry = ('[[allow]]\nclass = "bearer"\npath = "*_test.go"\n'
                     'reason = "synthetic test credential"\n')
            report = verify_tree.scan(tree, self.allowlist(tmp, entry + 'count = 2\n'))
            self.assertEqual([f['path'] for f in report['findings']], ['pkg/b.go'])
            self.assertEqual(report['allowed_counts'], {'bearer': 2})
            report = verify_tree.scan(tree, self.allowlist(tmp, entry + 'count = 1\n'))
            self.assertEqual(len(report['findings']), 3)
            self.assertIn('count mismatch', report['allowlist_problems'][0]['problem'])

    def test_a_new_value_in_an_allowlisted_file_fails_the_count(self):
        with tempfile.TemporaryDirectory() as tmp:
            tree = Path(tmp) / 'tree'
            write(tree, 'pkg/a_test.go', PLANTED['bearer'] + '\n')
            entry = ('[[allow]]\nclass = "bearer"\npath = "pkg/a_test.go"\ncount = 1\n'
                     'reason = "synthetic test credential"\n')
            allow = self.allowlist(tmp, entry)
            self.assertTrue(verify_tree.scan(tree, allow)['ok'])
            write(tree, 'pkg/a_test.go', PLANTED['bearer'] + '\n' + PLANTED['bearer'] + '\n')
            report = verify_tree.scan(tree, allow)
            self.assertFalse(report['ok'])
            self.assertEqual(len(report['findings']), 2)

    def test_stale_entries_fail(self):
        with tempfile.TemporaryDirectory() as tmp:
            tree = Path(tmp) / 'tree'
            write(tree, 'clean.txt', 'nothing here\n')
            entry = '[[allow]]\nclass = "jwt"\npath = "*.txt"\ncount = 1\nreason = "no longer present here"\n'
            report = verify_tree.scan(tree, self.allowlist(tmp, entry))
            self.assertFalse(report['ok'])
            self.assertIn('stale', report['allowlist_problems'][0]['problem'])

    def test_malformed_entries_are_refused(self):
        bad = [
            '[[allow]]\nclass = "jwt"\npath = "*"\n',
            '[[allow]]\nclass = "jwt"\npath = "*"\nreason = "short"\n',
            '[[allow]]\nclass = "nope"\npath = "*"\nreason = "unknown class here"\n',
            '[[allow]]\nclass = "jwt"\npath = "*"\nreason = "has a value hash"\nvalue = "x"\n',
            '[[allow]]\nclass = "jwt"\npath = "*"\nreason = "negative count here"\ncount = 0\n',
            '[[allow]]\nclass = "jwt"\npath = "*"\nreason = "count is missing here"\n',
            '[[allow]]\nclass = "jwt"\npath = "*"\nreason = "boolean count here"\ncount = true\n',
        ]
        for body in bad:
            with self.subTest(body=body), tempfile.TemporaryDirectory() as tmp:
                write(Path(tmp) / 'tree', 'a.txt', 'x\n')
                with self.assertRaises(verify_tree.ScanError):
                    verify_tree.scan(Path(tmp) / 'tree', self.allowlist(tmp, body))
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'allow.toml'
            path.write_text('schema = 2\n')
            with self.assertRaises(verify_tree.ScanError):
                verify_tree.load_allowlist(path)


class UnpublishedCommits(unittest.TestCase):
    def git(self, repo, *args):
        env = {k: v for k, v in os.environ.items() if not k.startswith('GIT_')}
        env.update(GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL=os.devnull)
        identity = ['-c', 'user.name=fixture', '-c', 'user.email=fixture@example.invalid',
                    '-c', 'commit.gpgsign=false', '-c', 'init.defaultBranch=pub']
        return subprocess.run(['git', *identity, '-C', str(repo), *args], check=True,
                              capture_output=True, text=True, env=env).stdout.strip()

    def test_only_local_commits_outside_published_history_are_reported(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp) / 'repo'
            repo.mkdir()
            self.git(repo, 'init', '--quiet', '--template=')
            self.git(repo, 'commit', '--quiet', '--allow-empty', '-m', 'published')
            published = self.git(repo, 'rev-parse', 'HEAD')
            self.git(repo, 'checkout', '--quiet', '-b', 'private')
            self.git(repo, 'commit', '--quiet', '--allow-empty', '-m', 'unpublished')
            private = self.git(repo, 'rev-parse', 'HEAD')
            tree = Path(tmp) / 'tree'
            write(tree, 'notes.md', '\n'.join([
                f'published {published[:7]} and {published}',
                f'private {private[:10]}',
                'unrelated deadbeefcafe and 1234567',
                f'private again {private}',
            ]) + '\n')
            report = verify_tree.scan(tree, repo=repo, published=['pub'])
            got = [(f['class'], f['line']) for f in report['findings']]
            self.assertEqual(got, [('unpublished-commit', 2), ('unpublished-commit', 4)])
            self.assertNotIn(private[:7], json.dumps(report) + verify_tree.summary(report))
            report = verify_tree.scan(tree, repo=repo, published=['pub', 'private'])
            self.assertTrue(report['ok'])
            self.assertFalse(verify_tree.scan(tree)['commit_check'])


class Cli(unittest.TestCase):
    def run_main(self, *args):
        out = io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(io.StringIO()):
            code = verify_tree.main(list(args))
        return code, out.getvalue()

    def test_exit_codes_and_report(self):
        with tempfile.TemporaryDirectory() as tmp:
            tree = Path(tmp) / 'tree'
            write(tree, 'a.txt', 'clean\n')
            code, text = self.run_main('--root', str(tree))
            self.assertEqual(code, 0)
            self.assertTrue(text.rstrip().endswith('PASS'))
            write(tree, 'b.txt', PLANTED['jwt'] + '\n')
            report = Path(tmp) / 'report.json'
            code, text = self.run_main('--root', str(tree), '--report', str(report))
            self.assertEqual(code, 1)
            self.assertIn('FINDING jwt: 1', text)
            self.assertEqual(json.loads(report.read_text())['counts'], {'jwt': 1})
            self.assertEqual(self.run_main('--root', str(Path(tmp) / 'absent'))[0], 2)
            with self.assertRaises(SystemExit):
                self.run_main('--root', str(tree), '--repo', str(tmp))
            unwritable = Path(tmp) / 'missing-dir' / 'report.json'
            self.assertEqual(self.run_main('--root', str(tree), '--report', str(unwritable))[0], 2)


class Symlinks(unittest.TestCase):
    def test_link_targets_are_checked_and_never_followed(self):
        with tempfile.TemporaryDirectory() as tmp:
            tree = Path(tmp) / 'tree'
            write(tree, 'a/real.txt', 'clean\n')
            write(Path(tmp), 'outside/secret.txt', PLANTED['token'] + '\n')
            os.symlink('real.txt', tree / 'a/inside')                      # fine
            os.symlink('../../outside/secret.txt', tree / 'a/escape')      # leaves the tree
            os.symlink(str(Path(tmp) / 'outside'), tree / 'a/absolute')    # absolute, dir
            os.symlink(join('/ho', 'me/', 'jdoe', '/.config'), tree / 'a/home')
            report = verify_tree.scan(tree)
            got = sorted((f['class'], f['path']) for f in report['findings'])
            self.assertEqual(got, [('home-path', 'a/home'), ('symlink', 'a/absolute'),
                                   ('symlink', 'a/escape'), ('symlink', 'a/home')])
            self.assertNotIn('token', classes(report))


if __name__ == '__main__':
    unittest.main()
