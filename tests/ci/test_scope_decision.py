"""Execute the submitted scope script against real, synthetic Git histories."""
import os
from pathlib import Path
import shlex
import subprocess
import tempfile
import unittest

from test_workflow_policy import ROOT, parse


class SyntheticRepo:
    def __init__(self, root):
        self.root = root
        self.env = {'PATH': os.defpath, 'LC_ALL': 'C',
                    'GIT_CONFIG_NOSYSTEM': '1', 'GIT_CONFIG_GLOBAL': os.devnull,
                    'GIT_AUTHOR_NAME': 'Synthetic', 'GIT_COMMITTER_NAME': 'Synthetic',
                    'GIT_AUTHOR_EMAIL': 'fixture@example.invalid',
                    'GIT_COMMITTER_EMAIL': 'fixture@example.invalid'}
        self.git('init', '--quiet', '--template=')
        self.base = self.commit(self.tree('seed'), [])
        self.git('update-ref', 'refs/remotes/origin/main', self.base)
        self.head(self.base)

    def git(self, *args, data=None):
        result = subprocess.run(['git', '-c', 'commit.gpgsign=false', *args],
                                cwd=self.root, env=self.env, input=data,
                                capture_output=True, check=True, timeout=10)
        return result.stdout.decode().strip()

    def tree(self, *paths):
        self.git('read-tree', '--empty')
        blob = self.git('hash-object', '-w', '--stdin', data=b'synthetic\n')
        for path in paths:
            self.git('update-index', '--add', '--cacheinfo', '100644', blob, path)
        return self.git('write-tree')

    def commit(self, tree, parents):
        return self.git('commit-tree', tree, *[x for p in parents for x in ('-p', p)],
                        '-m', 'synthetic')

    def head(self, commit):
        self.git('update-ref', 'HEAD', commit)


def decide(repo, step, event, base_ref='main', path=None):
    output = repo.root / 'output'
    output.write_text('')
    script = repo.root / 'decide.sh'
    script.write_text(step['run'])
    env = dict(repo.env, EVENT_NAME=event, BASE_REF=base_ref,
               GITHUB_OUTPUT=str(output), RUNNER_TEMP=str(repo.root))
    if path is not None:
        env['PATH'] = path
    result = subprocess.run(shlex.split(step['shell'])[:-1] + [str(script)],
                            cwd=repo.root, env=env, capture_output=True, timeout=10)
    return result, output.read_text()


class ScopeDecisionTests(unittest.TestCase):
    def setUp(self):
        jobs = parse((ROOT / '.github/workflows/ci.yml').read_text())['jobs']
        self.assertIn('scope', jobs, 'the hosted scope decision is required')
        self.step = jobs['scope']['steps'][1]
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.repo = SyntheticRepo(Path(temp.name))

    def assert_full(self, event, full, base_ref='main', path=None):
        result, output = decide(self.repo, self.step, event, base_ref, path)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(output, 'full=' + full + '\n')

    def test_pr_inert_allowlist_and_deny_by_default(self):
        inert = ['docs/guide.md', 'docs/nested/anything', 'README.md', 'AGENTS.md',
                 'CLAUDE.md', 'GEMINI.md', 'CONTRIBUTING.md', 'REVIEW.md',
                 'SECURITY.md', 'LICENSE', 'docs/runbooks-lookalike/guide.md']
        active = ['docs/evals/input.json', 'docs/runbooks/guide.md',
                  'docs/provisioning/guide.md', 'internal/new.go', 'tests/new.py',
                  'tools/new.py', 'scripts/new.sh', 'ui/README.md', 'deploy/README.md',
                  '.github/workflows/ci.yml', '.superpowers/plan.md', 'readme.md',
                  'nested/README.md', 'README.md.bak', 'unknown', 'docs']
        for name in inert + active:
            with self.subTest(path=name):
                tree = self.repo.tree('seed', name)
                self.repo.head(self.repo.commit(tree, [self.repo.base]))
                self.assert_full('pull_request', 'false' if name in inert else 'true')

    def test_pr_all_paths_must_be_inert(self):
        for paths, full in ((['docs/first.md', 'README.md'], 'false'),
                            (['docs/first.md', 'internal/last.go'], 'true'),
                            (['a.go', 'docs/last.md'], 'true')):
            with self.subTest(paths=paths):
                self.repo.head(self.repo.commit(self.repo.tree('seed', *paths), [self.repo.base]))
                self.assert_full('pull_request', full)

    def test_empty_pr_diff_runs_full(self):
        self.assert_full('pull_request', 'true')
        tree = self.repo.git('rev-parse', 'HEAD^{tree}')
        self.repo.head(self.repo.commit(tree, [self.repo.base]))
        self.assert_full('pull_request', 'true')

    def test_pr_uses_merge_base_not_base_tip(self):
        base_tip = self.repo.commit(self.repo.tree('seed', 'new-base.go'), [self.repo.base])
        self.repo.git('update-ref', 'refs/remotes/origin/main', base_tip)
        self.repo.head(self.repo.commit(self.repo.tree('seed', 'docs/guide.md'), [self.repo.base]))
        self.assert_full('pull_request', 'false')

    def test_pr_deletions_and_renames_include_both_paths(self):
        for before, after, full in (('docs/old.md', 'docs/new.md', 'false'),
                                    ('code.go', 'docs/moved.md', 'true'),
                                    ('docs/old.md', 'code.go', 'true'),
                                    ('docs/old.md', None, 'false'),
                                    ('code.go', None, 'true')):
            with self.subTest(before=before, after=after):
                base = self.repo.commit(self.repo.tree('seed', before), [self.repo.base])
                self.repo.git('update-ref', 'refs/remotes/origin/main', base)
                self.repo.head(self.repo.commit(self.repo.tree('seed', *([after] if after else [])), [base]))
                self.assert_full('pull_request', full)

    def test_pr_nul_delimited_odd_path_bytes(self):
        for name, full in (('docs/line\nREADME.md', 'false'),
                           ('evil\ndocs/guide.md', 'true'),
                           ('docs/evals/line\nREADME.md', 'true'),
                           ('docs/quote\'"\t\\\udcff.md', 'false'),
                           ('odd\udcff.go', 'true')):
            with self.subTest(path=name):
                self.repo.head(self.repo.commit(self.repo.tree('seed', name), [self.repo.base]))
                self.assert_full('pull_request', full)

    def test_push_merge_parent_and_tree_table(self):
        base_tree = self.repo.git('rev-parse', self.repo.base + '^{tree}')
        changed_tree = self.repo.tree('seed', 'code.go')
        p1 = self.repo.commit(base_tree, [self.repo.base])
        up_to_date = self.repo.commit(changed_tree, [p1])
        stale = self.repo.commit(changed_tree, [self.repo.base])
        cases = [
            ('covered', [p1, up_to_date], changed_tree, 'false'),
            ('covered-empty', [self.repo.base, p1], base_tree, 'false'),
            ('stale-same-tree', [p1, stale], changed_tree, 'true'),
            ('stale-different-tree', [p1, stale], base_tree, 'true'),
            ('up-to-date-different-tree', [p1, up_to_date], base_tree, 'true'),
            ('reversed-parents', [up_to_date, p1], base_tree, 'true'),
            ('octopus', [p1, up_to_date, stale], changed_tree, 'true'),
            ('single-parent', [up_to_date], changed_tree, 'true'),
            ('first-push-root', [], changed_tree, 'true'),
        ]
        for name, parents, tree, full in cases:
            with self.subTest(case=name):
                self.repo.head(self.repo.commit(tree, parents))
                self.assert_full('push', full)

    def test_dispatch_always_full_unknown_event_fails(self):
        p2 = self.repo.commit(self.repo.tree('seed', 'docs/a'), [self.repo.base])
        self.repo.head(self.repo.commit(self.repo.git('rev-parse', p2 + '^{tree}'), [self.repo.base, p2]))
        self.assert_full('workflow_dispatch', 'true')
        for event in ('', 'schedule', 'pull_request_target', 'unknown'):
            with self.subTest(event=event):
                result, output = decide(self.repo, self.step, event)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(output, '')

    def test_semantic_mutants_have_native_counterexamples(self):
        from mutation_sweep import scope_script_mutations
        mutants = dict(scope_script_mutations(self.step['run']))
        self.assertEqual(set(mutants), {'inert-always-true', 'drop-ancestor', 'drop-nonempty',
                                       'drop-diff-status', 'drop-tree-equality', 'allow-octopus',
                                       'drop-nul', 'dispatch-skip', 'unknown-allowed'})
        base_tree = self.repo.git('rev-parse', self.repo.base + '^{tree}')
        active_tree = self.repo.tree('seed', 'code.go')
        doc_tree = self.repo.tree('seed', 'docs/counterexample.md')
        p1 = self.repo.commit(base_tree, [self.repo.base])
        p2 = self.repo.commit(active_tree, [p1])
        stale = self.repo.commit(active_tree, [self.repo.base])
        witnesses = {
            'inert-always-true': (p2, 'pull_request', 'true'),
            'drop-ancestor': (self.repo.commit(active_tree, [p1, stale]), 'push', 'true'),
            'drop-nonempty': (self.repo.base, 'pull_request', 'true'),
            'drop-tree-equality': (self.repo.commit(base_tree, [p1, p2]), 'push', 'true'),
            'allow-octopus': (self.repo.commit(active_tree, [p1, p2, stale]), 'push', 'true'),
            'drop-nul': (self.repo.commit(doc_tree, [self.repo.base]), 'pull_request', 'false'),
            'dispatch-skip': (p2, 'workflow_dispatch', 'true'),
            'unknown-allowed': (p2, 'unknown', None),
        }
        for name, (head, event, expected) in witnesses.items():
            with self.subTest(mutant=name):
                self.repo.head(head)
                positive, output = decide(self.repo, self.step, event)
                if expected is None:
                    self.assertNotEqual(positive.returncode, 0)
                else:
                    self.assertEqual((positive.returncode, output), (0, 'full=' + expected + '\n'))
                result, output = decide(self.repo, dict(self.step, run=mutants[name]), event)
                if expected is None:
                    self.assertEqual(result.returncode, 0)
                else:
                    self.assertNotEqual((result.returncode, output), (0, 'full=' + expected + '\n'))

    def test_missing_or_unrelated_pr_base_cannot_skip(self):
        unrelated = self.repo.commit(self.repo.tree('other'), [])
        self.repo.git('update-ref', 'refs/remotes/origin/unrelated', unrelated)
        for base in ('absent', 'unrelated'):
            with self.subTest(base=base):
                result, output = decide(self.repo, self.step, 'pull_request', base)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(output, '')

    def test_failed_diff_after_partial_output_cannot_skip(self):
        # A process substitution must not hide the producer's nonzero status.
        shim = self.repo.root / 'bin'
        shim.mkdir()
        git = shim / 'git'
        git.write_text('#!/bin/bash\nif [ "$1" = diff ]; then\n'
                       "  printf 'docs/partial.md\\0'\n  exit 37\nfi\n"
                       'exec /usr/bin/git "$@"\n')
        git.chmod(0o755)
        result, output = decide(self.repo, self.step, 'pull_request', path=str(shim) + ':' + os.defpath)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(output, '')
        from mutation_sweep import scope_script_mutations
        changed = dict(scope_script_mutations(self.step['run']))['drop-diff-status']
        result, output = decide(self.repo, dict(self.step, run=changed), 'pull_request',
                                path=str(shim) + ':' + os.defpath)
        self.assertEqual(result.returncode, 0)
        self.assertEqual(output, 'full=false\n')


if __name__ == '__main__':
    unittest.main()
