"""Execute the submitted scope script against real, synthetic Git histories."""
import copy
import os
from pathlib import Path
import shlex
import subprocess
import tempfile
import unittest

from test_workflow_policy import ROOT, parse


class SyntheticRepo:
    docs_path = 'docs/probe.md'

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

    def submodule_tree(self, gitlink, *paths):
        self.tree('seed', *paths)
        modules = self.root / '.gitmodules'
        modules.write_text('[submodule "active"]\n\tpath = internal/active\n'
                           '\turl = https://example.invalid/synthetic\n\tignore = all\n')
        blob = self.git('hash-object', '-w', '--', '.gitmodules')
        self.git('update-index', '--add', '--cacheinfo', '100644', blob, '.gitmodules')
        self.git('update-index', '--add', '--cacheinfo', '160000', gitlink, 'internal/active')
        return self.git('write-tree')

    def head(self, commit):
        self.git('update-ref', 'HEAD', commit)

    def active_then_docs(self):
        active = self.commit(self.tree('seed', 'internal/active.go'), [self.base])
        head = self.commit(self.tree('seed', 'internal/active.go', self.docs_path), [active])
        self.head(head)
        return active, head

    def clone(self, root):
        self.git('clone', '--quiet', '--no-local', '--', str(self.root), str(root))
        clone = copy.copy(self)
        clone.root = root
        return clone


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
        jobs = parse((ROOT / '.github/workflows/verify.yml').read_text())['jobs']
        self.step = next(step for step in jobs['change-scope']['steps'] if step.get('id') == 'decide')
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.repo = SyntheticRepo(Path(temp.name))

    def assert_full(self, event, full, base_ref='main', path=None):
        result, output = decide(self.repo, self.step, event, base_ref, path)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(output, 'full=' + full + '\n')

    def assert_mutant_skips(self, name, event, path=None, base_ref='main'):
        from mutation_sweep import scope_script_mutations
        script = dict(scope_script_mutations(self.step['run']))[name]
        result, output = decide(self.repo, dict(self.step, run=script), event, base_ref, path)
        self.assertEqual((result.returncode, output), (0, 'full=false\n'), result.stderr)

    def test_pr_inert_allowlist_and_deny_by_default(self):
        inert = ['docs/guide.md', 'docs/nested/anything', 'README.md', 'AGENTS.md',
                 'CLAUDE.md', 'GEMINI.md', 'CONTRIBUTING.md', 'REVIEW.md',
                 'SECURITY.md', 'LICENSE', 'docs/runbooks-lookalike/guide.md',
                 'README.zh-CN.md', 'README.zh-TW.md', 'README.ja.md', 'README.ko.md']
        active = ['docs/evals/input.json', 'docs/runbooks/guide.md',
                  'docs/provisioning/guide.md', 'internal/new.go', 'tests/new.py',
                  'tools/new.py', 'scripts/new.sh', 'ui/README.md', 'deploy/README.md',
                  '.github/workflows/verify.yml', '.superpowers/plan.md', 'readme.md',
                  'nested/README.md', 'README.md.bak', 'unknown', 'docs',
                  'README.fr.md', 'README.zh-cn.md', 'README.ja.md.bak', 'ui/README.ko.md']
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

    def test_pr_ref_collisions_cannot_hide_active_change(self):
        active, head = self.repo.active_then_docs()
        self.repo.git('update-ref', 'refs/heads/main', self.repo.base)
        for ref in ('refs/tags/origin/main', 'refs/tags/refs/remotes/origin/main',
                    'refs/heads/origin/main'):
            with self.subTest(ref=ref):
                self.repo.git('update-ref', ref, active)
                self.assert_full('pull_request', 'true')
                self.assert_mutant_skips('abbreviated-base', 'pull_request')
        self.repo.git('pack-refs', '--all')
        self.assert_full('pull_request', 'true')
        clone = self.repo.clone(self.repo.root / 'clone')
        self.assertEqual(clone.git('show-ref', '--verify', '--hash',
                                   'refs/remotes/origin/main'), self.repo.base)
        self.assertEqual(clone.git('show-ref', '--verify', '--hash',
                                   'refs/tags/origin/main'), active)
        self.assertEqual(clone.git('rev-parse', 'HEAD'), head)
        result, output = decide(clone, self.step, 'pull_request')
        self.assertEqual((result.returncode, output), (0, 'full=true\n'), result.stderr)

    def test_pr_missing_exact_base_cannot_fall_back_to_full_ref_tag(self):
        active, _ = self.repo.active_then_docs()
        for ref in ('refs/tags/origin/absent', 'refs/tags/refs/remotes/origin/absent'):
            self.repo.git('update-ref', ref, active)
        self.assert_full('pull_request', 'true', base_ref='absent')
        for mutant in ('dwim-base', 'dwim-ref-lookup'):
            self.assert_mutant_skips(mutant, 'pull_request', base_ref='absent')

    def test_head_named_branches_and_tags_cannot_hide_active_change(self):
        _, head = self.repo.active_then_docs()
        docs_only = self.repo.commit(self.repo.tree('seed', self.repo.docs_path), [self.repo.base])
        covered = self.repo.commit(self.repo.tree('seed', self.repo.docs_path),
                                   [self.repo.base, docs_only])
        for namespace in ('heads', 'tags'):
            with self.subTest(namespace=namespace):
                self.repo.git('update-ref', 'refs/' + namespace + '/HEAD', covered)
                self.assert_full('pull_request', 'true')
                self.assert_full('push', 'true')
        self.repo.git('update-ref', '--no-deref', 'HEAD', head)
        self.assert_full('pull_request', 'true')
        self.assert_full('push', 'true')
        # A missing actual HEAD must not resolve to a covered merge under tags/HEAD.
        self.repo.git('symbolic-ref', 'HEAD', 'refs/heads/unborn')
        self.assert_full('pull_request', 'true')
        self.assert_full('push', 'true')
        self.assert_mutant_skips('dwim-ref-lookup', 'pull_request')
        self.assert_mutant_skips('dwim-ref-lookup', 'push')

    def test_pr_base_names_are_literal_branch_names(self):
        _, head = self.repo.active_then_docs()
        docs_only = self.repo.commit(self.repo.tree('seed', self.repo.docs_path), [self.repo.base])
        for name in ('topic/nested', "topic'quote", 'topic"quote', 'topic;$value', 'topic-ü'):
            with self.subTest(valid=name):
                self.repo.git('update-ref', 'refs/remotes/origin/' + name, self.repo.base)
                self.repo.head(head)
                self.assert_full('pull_request', 'true', base_ref=name)
                self.repo.head(docs_only)
                self.assert_full('pull_request', 'false', base_ref=name)
        for name in ('-main', 'refs/heads/main', 'HEAD', '@'):
            self.repo.git('update-ref', 'refs/remotes/origin/' + name, self.repo.base)
            self.assert_full('pull_request', 'true', base_ref=name)
            self.assert_mutant_skips('drop-base-validation', 'pull_request', base_ref=name)
        for name in ('', '-main', 'refs/heads/main', 'HEAD', '@', '@{-1}', 'main^',
                     'main~1', 'main@{1}', 'main:other', 'main..other', 'main\nother',
                     'main\\other', 'main other', '/main', 'main/', 'main.lock',
                     'main//other', 'main?', 'main*', 'main[0]', '.main'):
            with self.subTest(invalid=name):
                self.assert_full('pull_request', 'true', base_ref=name)

    def test_failed_ref_or_commit_lookup_after_valid_output_runs_full(self):
        head = self.repo.commit(self.repo.tree('seed', self.repo.docs_path), [self.repo.base])
        self.repo.head(head)
        self.assert_full('pull_request', 'false')
        shim = self.repo.root / 'bin'
        shim.mkdir()
        git = shim / 'git'
        for command, revision in (('show-ref', 'refs/remotes/origin/main'),
                                  ('show-ref', 'HEAD'),
                                  ('rev-parse', self.repo.base + '^{commit}'),
                                  ('rev-parse', head + '^{commit}'),
                                  ('merge-base', head)):
            with self.subTest(command=command, revision=revision):
                git.write_text('#!/bin/bash\nif [ "$1" = ' + shlex.quote(command)
                               + ' ] && [ "${@: -1}" = ' + shlex.quote(revision) + ' ]; then\n'
                               '  /usr/bin/git "$@"\n  exit 37\nfi\n'
                               'exec /usr/bin/git "$@"\n')
                git.chmod(0o755)
                path = str(shim) + ':' + os.defpath
                self.assert_full('pull_request', 'true', path=path)
                if command == 'show-ref':
                    self.assert_mutant_skips('drop-ref-status', 'pull_request', path=path)

    def test_pr_ignored_submodule_and_docs_change_runs_full(self):
        old_link = self.repo.base
        new_link = self.repo.commit(self.repo.tree('submodule-change'), [old_link])
        base = self.repo.commit(self.repo.submodule_tree(old_link), [self.repo.base])
        self.repo.git('update-ref', 'refs/remotes/origin/main', base)
        docs_path = self.repo.docs_path
        head = self.repo.commit(self.repo.submodule_tree(new_link, docs_path), [base])
        self.repo.head(head)
        for config in (None, 'diff.ignoreSubmodules', 'submodule.active.ignore'):
            with self.subTest(config=config):
                if config:
                    self.repo.git('config', config, 'all')
                self.assertEqual(self.repo.git('diff', '--name-only', base, head), docs_path)
                self.assertEqual(self.repo.git('diff', '--ignore-submodules=none',
                                               '--name-only', base, head).splitlines(),
                                 [docs_path, 'internal/active'])
                self.assert_full('pull_request', 'true')
                self.assert_mutant_skips('drop-submodule-override', 'pull_request')

    def test_push_ignored_submodule_tree_difference_runs_full(self):
        old_link = self.repo.base
        new_link = self.repo.commit(self.repo.tree('submodule-change'), [old_link])
        old_tree = self.repo.submodule_tree(old_link)
        p1 = self.repo.commit(old_tree, [self.repo.base])
        new_tree = self.repo.submodule_tree(new_link)
        p2 = self.repo.commit(new_tree, [p1])
        self.repo.head(self.repo.commit(old_tree, [p1, p2]))
        self.assertNotEqual(self.repo.git('rev-parse', 'HEAD^{tree}'),
                            self.repo.git('rev-parse', p2 + '^{tree}'))
        self.repo.git('merge-base', '--is-ancestor', p1, p2)
        self.repo.git('diff', '--quiet', '--no-ext-diff', p2, 'HEAD')
        self.assert_full('push', 'true')
        self.assert_mutant_skips('diff-tree-equality', 'push')

    def test_failed_parent_discovery_after_valid_output_runs_full(self):
        p2 = self.repo.commit(self.repo.tree('seed', 'code.go'), [self.repo.base])
        tree = self.repo.git('rev-parse', p2 + '^{tree}')
        self.repo.head(self.repo.commit(tree, [self.repo.base, p2]))
        self.assert_full('push', 'false')
        shim = self.repo.root / 'bin'
        shim.mkdir()
        git = shim / 'git'
        git.write_text('#!/bin/bash\nif [ "$1" = rev-list ]; then\n'
                       '  /usr/bin/git "$@"\n  exit 37\nfi\n'
                       'exec /usr/bin/git "$@"\n')
        git.chmod(0o755)
        self.assert_full('push', 'true', path=str(shim) + ':' + os.defpath)
        self.assert_mutant_skips('drop-parent-status', 'push', path=str(shim) + ':' + os.defpath)

    def test_failed_tree_lookup_after_valid_output_runs_full(self):
        p2 = self.repo.commit(self.repo.tree('seed', 'code.go'), [self.repo.base])
        tree = self.repo.git('rev-parse', p2 + '^{tree}')
        self.repo.head(self.repo.commit(tree, [self.repo.base, p2]))
        self.assert_full('push', 'false')
        shim = self.repo.root / 'bin'
        shim.mkdir()
        git = shim / 'git'
        head = self.repo.git('show-ref', '--verify', '--hash', 'HEAD')
        for revision in (head + '^{tree}', p2 + '^{tree}'):
            with self.subTest(revision=revision):
                git.write_text('#!/bin/bash\nif [ "$1" = rev-parse ] && [ "${@: -1}" = '
                               + shlex.quote(revision) + ' ]; then\n'
                               '  /usr/bin/git "$@"\n  exit 37\nfi\n'
                               'exec /usr/bin/git "$@"\n')
                git.chmod(0o755)
                self.assert_full('push', 'true', path=str(shim) + ':' + os.defpath)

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
                                       'drop-submodule-override', 'diff-tree-equality',
                                       'drop-parent-status',
                                       'abbreviated-base', 'dwim-base', 'dwim-ref-lookup',
                                       'drop-base-validation', 'drop-ref-status',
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
                self.assert_full('pull_request', 'true', base_ref=base)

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
        self.assertEqual((result.returncode, output), (0, 'full=true\n'), result.stderr)
        from mutation_sweep import scope_script_mutations
        changed = dict(scope_script_mutations(self.step['run']))['drop-diff-status']
        result, output = decide(self.repo, dict(self.step, run=changed), 'pull_request',
                                path=str(shim) + ':' + os.defpath)
        self.assertEqual(result.returncode, 0)
        self.assertEqual(output, 'full=false\n')


if __name__ == '__main__':
    unittest.main()
