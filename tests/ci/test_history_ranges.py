"""Run both history-check steps in real synthetic repos, without a scanner/network.

The scanner stand-in records its actual --log-opts argument. Native Git then
checks the selected patches for a synthetic marker; the identity consumer is
the shipped script. This proves range coverage, not gitleaks detection rules.
"""
import copy
import os
from pathlib import Path
import shlex
import subprocess
import tempfile
import unittest

from test_scope_decision import SyntheticRepo
from test_workflow_policy import POLICY, ROOT, parse


SCAN = 'Scan submitted commit range'
IDENTITY = 'Check pull request commit identity'
ZERO = '0' * 40


class HistoryRangeTests(unittest.TestCase):
    def setUp(self):
        steps = parse((ROOT / '.github/workflows/ci.yml').read_text())['jobs']['secrets']['steps']
        self.steps = {s['name']: s for s in steps if s.get('name') in (SCAN, IDENTITY)}
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.repo = SyntheticRepo(Path(temp.name))
        self.good_identity = dict(GIT_AUTHOR_EMAIL='fixture@users.noreply.github.com',
                                  GIT_COMMITTER_EMAIL='fixture@users.noreply.github.com')
        # B carries the synthetic non-noreply identity and secret. C changes only
        # a documentation file: an incorrectly narrowed patch range misses B.
        self.marker = 'ghp_' + ('0123456789abcdef' * 2) + 'abcd'
        self.repo.tree('seed', 'internal/active.go')
        blob = self.repo.git('hash-object', '-w', '--stdin', data=(self.marker + '\n').encode())
        self.repo.git('update-index', '--add', '--cacheinfo', '100644', blob, 'internal/active.go')
        self.active = self.repo.commit(self.repo.git('write-tree'), [self.repo.base])
        self.repo.env.update(self.good_identity)
        blob = self.repo.git('hash-object', '-w', '--stdin', data=b'synthetic documentation\n')
        self.repo.git('update-index', '--add', '--cacheinfo', '100644', blob, self.repo.docs_path)
        self.head = self.repo.commit(self.repo.git('write-tree'), [self.active])
        self.repo.head(self.head)
        self.bin = self.repo.root / 'bin'
        self.bin.mkdir()
        self.output = self.repo.root / 'range-output'
        self.executable('gitleaks', '#!/bin/bash\n'
                        'for arg; do\n'
                        '  case "$arg" in --log-opts=*)\n'
                        '    printf "%s\\n" "${arg#--log-opts=}" > "$RANGE_OUTPUT";;\n'
                        '  esac\n'
                        'done\n')
        self.executable('bash', '#!/bin/bash\n'
                        'if [ "$1" = scripts/check-commit-identity.sh ]; then\n'
                        '  printf "%s\\n" "$2" > "$RANGE_OUTPUT"\n'
                        'fi\nexec /bin/bash "$@"\n')
        scripts = self.repo.root / 'scripts'
        scripts.mkdir()
        (scripts / 'check-commit-identity.sh').write_bytes(
            (ROOT / 'scripts/check-commit-identity.sh').read_bytes())

    def executable(self, name, text):
        path = self.bin / name
        path.write_text(text)
        path.chmod(0o755)

    def run_step(self, name, event='pull_request', base='main', before=None, script=None):
        self.output.unlink(missing_ok=True)
        step = self.steps[name]
        path = self.repo.root / 'step.sh'
        path.write_text(step['run'] if script is None else script)
        env = dict(self.repo.env, PATH=str(self.bin) + ':' + os.defpath,
                   EVENT_NAME=event, BASE_REF=base,
                   PUSH_BEFORE=self.repo.base if before is None else before,
                   RANGE_OUTPUT=str(self.output))
        result = subprocess.run(shlex.split(step['shell'])[:-1] + [str(path)],
                                cwd=self.repo.root, env=env, capture_output=True, timeout=10)
        selected = self.output.read_text().strip() if self.output.exists() else None
        return result, selected

    def assert_selected(self, name, expected, **kwargs):
        result, selected = self.run_step(name, **kwargs)
        self.assertEqual(selected, expected, result.stderr)
        # Every selected range here includes B, so the real identity script must
        # reject B and mask the synthetic address, while the range recorder succeeds.
        self.assertEqual(result.returncode, 1 if name == IDENTITY else 0, result.stderr)
        if name == IDENTITY:
            self.assertIn(('FAIL: ' + self.active[:7]).encode(), result.stdout)
            self.assertNotIn(b'fixture@example.invalid', result.stdout)
        return selected

    def assert_refused(self, name, **kwargs):
        result, selected = self.run_step(name, **kwargs)
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIsNone(selected, 'a failed lookup must stop before either consumer')

    def assert_pr_range(self, **kwargs):
        for name in (SCAN, IDENTITY):
            with self.subTest(step=name, **kwargs):
                self.assert_selected(name, self.repo.base + '..' + self.head, **kwargs)

    def patches(self, selected):
        return self.repo.git('log', '--format=', '--patch', selected, '--')

    def test_tag_collision_hides_bad_commit_only_in_old_range(self):
        self.repo.git('update-ref', 'refs/tags/origin/main', self.active)
        old = 'origin/main..HEAD'
        self.assertEqual(self.repo.git('rev-list', old), self.head)
        self.assertNotIn(self.marker, self.patches(old))
        old_identity = subprocess.run(['/bin/bash', 'scripts/check-commit-identity.sh', old],
                                      cwd=self.repo.root, env=self.repo.env,
                                      capture_output=True, timeout=10)
        self.assertEqual(old_identity.returncode, 0, old_identity.stderr)
        self.assert_pr_range()
        selected = self.assert_selected(SCAN, self.repo.base + '..' + self.head)
        self.assertEqual(set(self.repo.git('rev-list', selected).splitlines()),
                         {self.active, self.head})
        self.assertIn(self.marker, self.patches(selected))
        self.repo.git('pack-refs', '--all')
        self.assert_pr_range()

    def test_fresh_full_clone_imports_collision(self):
        self.repo.git('update-ref', 'refs/heads/main', self.repo.base)
        self.repo.git('update-ref', 'refs/tags/origin/main', self.active)
        self.repo = self.repo.clone(self.repo.root / 'clone')
        self.assertEqual(self.repo.git('show-ref', '--verify', '--hash',
                                       'refs/remotes/origin/main'), self.repo.base)
        self.assertEqual(self.repo.git('show-ref', '--verify', '--hash',
                                       'refs/tags/origin/main'), self.active)
        (self.repo.root / 'scripts').mkdir()
        (self.repo.root / 'scripts/check-commit-identity.sh').write_bytes(
            (ROOT / 'scripts/check-commit-identity.sh').read_bytes())
        self.assertEqual(self.repo.git('rev-list', 'origin/main..HEAD'), self.head)
        self.assert_pr_range()

    def test_clean_submitted_range_passes_both_consumers(self):
        self.repo.git('update-ref', 'refs/remotes/origin/main', self.active)
        for name in (SCAN, IDENTITY):
            with self.subTest(step=name):
                result, selected = self.run_step(name)
                self.assertEqual(selected, self.active + '..' + self.head, result.stderr)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertNotIn(self.marker, self.patches(selected))

    def test_scanner_failure_fails_step(self):
        self.executable('gitleaks', '#!/bin/bash\nexit 23\n')
        result, _ = self.run_step(SCAN)
        self.assertEqual(result.returncode, 23, result.stderr)

    def test_full_ref_named_tag_and_branch_do_not_change_base(self):
        for ref in ('refs/tags/refs/remotes/origin/main', 'refs/heads/origin/main'):
            with self.subTest(ref=ref):
                self.repo.git('update-ref', ref, self.active)
                self.assert_pr_range()

    def test_missing_exact_base_cannot_resolve_to_tag(self):
        for ref in ('refs/tags/origin/absent', 'refs/tags/refs/remotes/origin/absent'):
            self.repo.git('update-ref', ref, self.active)
        for name in (SCAN, IDENTITY):
            self.assert_refused(name, base='absent')

    def test_head_names_do_not_change_any_event_range(self):
        for namespace in ('heads', 'tags'):
            self.repo.git('update-ref', 'refs/' + namespace + '/HEAD', self.repo.base)
        for detached in (False, True):
            with self.subTest(detached=detached):
                if detached:
                    self.repo.git('update-ref', '--no-deref', 'HEAD', self.head)
                self.assert_pr_range()
                self.assert_selected(SCAN, self.repo.base + '..' + self.head, event='push')
                self.assert_selected(SCAN, self.head, event='push', before=ZERO)
                self.assert_selected(SCAN, self.head, event='workflow_dispatch')

    def test_missing_actual_head_cannot_resolve_to_tag(self):
        self.repo.git('update-ref', 'refs/tags/HEAD', self.head)
        self.repo.git('symbolic-ref', 'HEAD', 'refs/heads/unborn')
        for event in ('pull_request', 'push', 'workflow_dispatch'):
            self.assert_refused(SCAN, event=event)
        self.assert_refused(SCAN, event='push', before=ZERO)
        self.assert_refused(IDENTITY)

    def test_base_names_are_quoted_literal_branches(self):
        for base in ('topic/nested', "topic'quote", 'topic"quote', 'topic;$value',
                     'topic$(touch${IFS}unexpected)', 'topic-ü'):
            self.repo.git('update-ref', 'refs/remotes/origin/' + base, self.repo.base)
            self.assert_pr_range(base=base)
        self.assertFalse((self.repo.root / 'unexpected').exists())

    def test_invalid_base_names_fail_before_consumers(self):
        for base in ('-main', 'refs/heads/main', 'HEAD', '@'):
            # Even an existing exact ref must not legitimize these inputs.
            self.repo.git('update-ref', 'refs/remotes/origin/' + base, self.repo.base)
        for base in ('', '-main', 'refs/heads/main', 'HEAD', '@', '@{-1}', 'main^',
                     'main~1', 'main@{1}', 'main:other', 'main..other', 'main\nother',
                     'main\\other', 'main other', '/main', 'main/', 'main.lock',
                     'main//other', 'main?', 'main*', 'main[0]', '.main'):
            for name in (SCAN, IDENTITY):
                with self.subTest(base=base, step=name):
                    self.assert_refused(name, base=base)

    def test_failed_lookup_after_valid_output_fails_closed(self):
        for command, revision in (('show-ref', 'refs/remotes/origin/main'),
                                  ('show-ref', 'HEAD'),
                                  ('rev-parse', self.repo.base + '^{commit}'),
                                  ('rev-parse', self.head + '^{commit}'),
                                  ('check-ref-format', 'refs/heads/main')):
            self.executable('git', '#!/bin/bash\nif [ "$1" = ' + shlex.quote(command)
                            + ' ] && [ "${@: -1}" = ' + shlex.quote(revision) + ' ]; then\n'
                            '  /usr/bin/git "$@"\n  exit 37\nfi\nexec /usr/bin/git "$@"\n')
            for name in (SCAN, IDENTITY):
                with self.subTest(command=command, revision=revision, step=name):
                    self.assert_refused(name)
            if command != 'check-ref-format':
                if revision != 'refs/remotes/origin/main':
                    self.assert_refused(SCAN, event='push')
                if revision in ('HEAD', self.head + '^{commit}'):
                    self.assert_refused(SCAN, event='push', before=ZERO)
                    self.assert_refused(SCAN, event='workflow_dispatch')

    def test_push_and_dispatch_use_verified_ids(self):
        self.assert_selected(SCAN, self.repo.base + '..' + self.head, event='push')
        for event, before in (('push', ZERO), ('workflow_dispatch', None)):
            selected = self.assert_selected(SCAN, self.head, event=event, before=before)
            self.assertEqual(set(self.repo.git('rev-list', selected).splitlines()),
                             {self.repo.base, self.active, self.head})
            self.assertIn(self.marker, self.patches(selected))

    def test_invalid_or_missing_push_before_fails_closed(self):
        for before in ('', 'HEAD', 'main', '-main', '--all', self.repo.base[:12],
                       self.repo.base + '^', '1' * 40):
            with self.subTest(before=before):
                self.assert_refused(SCAN, event='push', before=before)

    def test_missing_before_object_cannot_fall_back_to_full_id_tag(self):
        before = '1' * 40
        self.repo.git('update-ref', 'refs/tags/' + before, self.active)
        self.assert_refused(SCAN, event='push', before=before)

    def test_noncommit_base_fails_closed(self):
        blob = self.repo.git('hash-object', '-w', '--stdin', data=b'synthetic\n')
        self.repo.git('update-ref', 'refs/remotes/origin/main', blob)
        self.assert_refused(SCAN)
        self.assert_refused(IDENTITY)
        self.assert_refused(SCAN, event='push', before=blob)

    def test_unknown_events_fail_before_consumer(self):
        for event in ('', 'schedule', 'pull_request_target', 'unknown'):
            self.assert_refused(SCAN, event=event)

    def test_history_mutations_are_effective_and_rejected_by_policy(self):
        from mutation_sweep import history_script_mutations, yaml
        workflow = parse((ROOT / '.github/workflows/ci.yml').read_text())
        counts = []
        for index, step in enumerate(workflow['jobs']['secrets']['steps']):
            if step.get('name') not in (SCAN, IDENTITY):
                continue
            seen = set()
            for name, script in history_script_mutations(step['run']):
                with self.subTest(step=step['name'], mutant=name):
                    self.assertNotIn(name, seen)
                    seen.add(name)
                    self.assertNotEqual(script, step['run'])
                    candidate = copy.deepcopy(workflow)
                    candidate['jobs']['secrets']['steps'][index]['run'] = script
                    with self.assertRaises(POLICY.PolicyError):
                        POLICY.check(parse(yaml(candidate)))
            self.assertTrue({'abbreviated-range', 'drop-ref-status', 'narrow-range'} <= seen)
            counts.append(len(seen))
        self.assertEqual(counts, [17, 9])

    def test_native_counterexamples_for_abbreviated_and_narrowed_mutants(self):
        from mutation_sweep import history_script_mutations
        self.repo.git('update-ref', 'refs/tags/origin/main', self.active)
        for step in (SCAN, IDENTITY):
            self.assert_selected(step, self.repo.base + '..' + self.head)
            mutants = dict(history_script_mutations(self.steps[step]['run']))
            for name in ('abbreviated-range', 'narrow-range', 'empty-range'):
                with self.subTest(step=step, mutant=name):
                    result, selected = self.run_step(step, script=mutants[name])
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertNotIn(self.active, self.repo.git('rev-list', selected).splitlines())
                    self.assertNotIn(self.marker, self.patches(selected))
        mutants = dict(history_script_mutations(self.steps[SCAN]['run']))
        for name, event in (('first-push-narrow-range', 'push'),
                            ('dispatch-narrow-range', 'workflow_dispatch')):
            self.assert_selected(SCAN, self.head, event=event, before=ZERO)
            result, selected = self.run_step(SCAN, event=event, before=ZERO, script=mutants[name])
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertNotIn(self.marker, self.patches(selected))

    def test_native_counterexamples_for_dropped_status_checks(self):
        from mutation_sweep import history_script_mutations
        for command, revision, mutant in (
                ('show-ref', 'refs/remotes/origin/main', 'drop-ref-status'),
                ('rev-parse', self.repo.base + '^{commit}', 'drop-commit-status'),
                ('rev-parse', self.repo.base + '^{commit}', 'drop-base-status'),
                ('rev-parse', self.head + '^{commit}', 'drop-head-status')):
            self.executable('git', '#!/bin/bash\nif [ "$1" = ' + shlex.quote(command)
                            + ' ] && [ "${@: -1}" = ' + shlex.quote(revision) + ' ]; then\n'
                            '  /usr/bin/git "$@"\n  exit 37\nfi\nexec /usr/bin/git "$@"\n')
            for step in (SCAN, IDENTITY):
                with self.subTest(step=step, mutant=mutant):
                    self.assert_refused(step)
                    mutants = dict(history_script_mutations(self.steps[step]['run']))
                    result, selected = self.run_step(step, script=mutants[mutant])
                    self.assertIsNotNone(selected, result.stderr)
                    # The mutant invokes the consumer despite a failed lookup.
                    self.assertEqual(selected, self.repo.base + '..' + self.head)


if __name__ == '__main__':
    unittest.main()
