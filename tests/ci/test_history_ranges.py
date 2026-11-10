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

from test_scope_decision import SyntheticRepo, decide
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
        self.scan_patches = self.repo.root / 'scan-patches'
        self.executable('gitleaks', '#!/bin/bash\n'
                        'for arg; do\n'
                        '  case "$arg" in --log-opts=*)\n'
                        '    range=${arg#--log-opts=};;\n'
                        '  esac\n'
                        'done\n'
                        'printf "%s\\n" "$range" > "$RANGE_OUTPUT"\n'
                        'git log --format= --patch "$range" -- > "$SCAN_PATCHES"\n')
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
        self.scan_patches.unlink(missing_ok=True)
        step = self.steps[name]
        path = self.repo.root / 'step.sh'
        path.write_text(step['run'] if script is None else script)
        env = dict(self.repo.env, PATH=str(self.bin) + ':' + os.defpath,
                   EVENT_NAME=event, BASE_REF=base,
                   PUSH_BEFORE=self.repo.base if before is None else before,
                   RANGE_OUTPUT=str(self.output), SCAN_PATCHES=str(self.scan_patches))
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

    def fresh_clone(self, shallow=False):
        if shallow:
            # A shallow root patch can still expose secrets present at HEAD.
            # Remove the marker in C to prove loss of historical coverage.
            self.head = self.repo.commit(self.repo.tree('seed', self.repo.docs_path), [self.active])
            self.repo.head(self.head)
        self.repo.git('update-ref', 'refs/heads/main', self.repo.base)
        root = self.repo.root / 'clone'
        self.repo.git('clone', '--quiet', '--no-local',
                      *(['--depth=1'] if shallow else []), '--', str(self.repo.root), str(root))
        self.repo = copy.copy(self.repo)
        self.repo.root = root
        if shallow:
            self.repo.git('fetch', '--quiet', '--depth=1', 'origin',
                          'refs/heads/main:refs/remotes/origin/main')
        (root / 'scripts').mkdir()
        (root / 'scripts/check-commit-identity.sh').write_bytes(
            (ROOT / 'scripts/check-commit-identity.sh').read_bytes())

    def history_cases(self):
        return ((SCAN, 'pull_request', self.repo.base),
                (IDENTITY, 'pull_request', self.repo.base),
                (SCAN, 'push', self.repo.base), (SCAN, 'push', ZERO),
                (SCAN, 'workflow_dispatch', self.repo.base))

    def scope_step(self):
        return next(step for step in parse((ROOT / '.github/workflows/ci.yml').read_text())['jobs']['scope']['steps'] if step.get('id') == 'decide')

    def round_two_old_script(self, script):
        # Preserve the supplied replacement/shallow guards and every range
        # expression; remove only the new environment/repository preconditions.
        return 'export GIT_NO_REPLACE_OBJECTS=1\n' + script[script.index('shallow='):]

    def guard_mutant(self, script, name):
        from mutation_sweep import history_guard_mutations
        return dict(history_guard_mutations(script))[name]

    def assert_all_refused(self):
        for step, event, before in self.history_cases():
            with self.subTest(step=step, event=event, before=before):
                self.assert_refused(step, event=event, before=before)
        for event in ('pull_request', 'push', 'workflow_dispatch'):
            with self.subTest(step='scope', event=event):
                result, output = decide(self.repo, self.scope_step(), event,
                                        path=str(self.bin) + ':' + os.defpath)
                self.assertNotEqual(result.returncode, 0, result.stderr)
                self.assertEqual(output, '')

    def test_grafts_in_full_clone_hide_bad_commit_only_in_old_scripts(self):
        # C removes B's marker, so even a full-history scan loses it under a
        # graft. D is an independent docs-only child, yielding a covered merge.
        self.head = self.repo.commit(self.repo.tree('seed', self.repo.docs_path), [self.active])
        self.repo.head(self.head)
        self.fresh_clone()
        sibling = self.repo.commit(self.repo.tree('seed', self.repo.docs_path), [self.repo.base])
        scope = self.scope_step()
        for location in ('info/grafts', 'GIT_GRAFT_FILE'):
            graft = (self.repo.root / '.git/info/grafts' if location == 'info/grafts'
                     else self.repo.root / 'synthetic-grafts')
            if location == 'GIT_GRAFT_FILE':
                self.repo.env['GIT_GRAFT_FILE'] = str(graft)
            for parents in (self.repo.base, self.repo.base + ' ' + sibling):
                graft.write_text(self.head + ' ' + parents + '\n')
                self.assertEqual(self.repo.git('rev-parse', '--is-shallow-repository'), 'false')
                for oid in (self.repo.base, self.head):
                    self.assertEqual(self.repo.git('rev-parse', '--verify', oid + '^{commit}'), oid)
                for step, event, before in self.history_cases():
                    with self.subTest(location=location, parents=parents, step=step,
                                      event=event, before=before):
                        old = self.round_two_old_script(self.steps[step]['run'])
                        result, selected = self.run_step(step, event=event, before=before, script=old)
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertNotIn(self.active, self.repo.git('rev-list', selected).splitlines())
                        self.assertNotIn(self.marker, self.patches(selected))
                        if step == SCAN:
                            self.assertNotIn(self.marker, self.scan_patches.read_text())
                        if location == 'info/grafts':
                            mutant = self.guard_mutant(self.steps[step]['run'], 'drop-graft-check')
                            result, selected = self.run_step(step, event=event, before=before, script=mutant)
                            self.assertEqual(result.returncode, 0, result.stderr)
                            self.assertNotIn(self.active, self.repo.git('rev-list', selected).splitlines())
                        self.assert_refused(step, event=event, before=before)
                for event in ('pull_request', 'push', 'workflow_dispatch'):
                    with self.subTest(location=location, parents=parents, step='scope', event=event):
                        old = dict(scope, run=self.round_two_old_script(scope['run']))
                        result, output = decide(self.repo, old, event)
                        full = event == 'workflow_dispatch' or (event == 'push' and parents == self.repo.base)
                        self.assertEqual((result.returncode, output),
                                         (0, 'full=' + str(full).lower() + '\n'), result.stderr)
                        if location == 'info/grafts':
                            mutant = self.guard_mutant(scope['run'], 'drop-graft-check')
                            result, output = decide(self.repo, dict(scope, run=mutant), event)
                            self.assertEqual(result.returncode, 0, result.stderr)
                            self.assertNotEqual(output, '')
                        result, output = decide(self.repo, scope, event)
                        self.assertNotEqual(result.returncode, 0, result.stderr)
                        self.assertEqual(output, '')
            graft.unlink()
            self.repo.env.pop('GIT_GRAFT_FILE', None)

    def test_empty_grafts_and_set_even_empty_graft_environment_are_refused(self):
        graft = self.repo.root / '.git/info/grafts'
        graft.parent.mkdir(exist_ok=True)
        graft.touch()
        self.assert_all_refused()
        graft.unlink()
        # A dangling symlink is still a graft-file entry and must be refused.
        graft.symlink_to(self.repo.root / 'missing')
        self.assert_all_refused()
        graft.unlink()
        for value in ('', str(self.repo.root / 'missing')):
            with self.subTest(value=value):
                self.repo.env['GIT_GRAFT_FILE'] = value
                self.assert_all_refused()

    def test_repository_selectors_cannot_redirect_checks_to_clean_clone(self):
        self.repo.head(self.active)
        self.head = self.active
        self.fresh_clone()
        self.repo.git('update-ref', 'refs/heads/main', self.repo.base)
        alternate = self.repo.clone(self.repo.root / 'alternate')
        clean_tree = alternate.tree('seed', self.repo.docs_path)
        clean = alternate.commit(clean_tree, [self.repo.base])
        covered = alternate.commit(clean_tree, [self.repo.base, clean])
        scope = self.scope_step()
        for alternate_head in (clean, covered):
            alternate.head(alternate_head)
            self.repo.env.update(GIT_DIR=str(alternate.root / '.git'),
                                 GIT_WORK_TREE=str(alternate.root))
            for step, event, before in self.history_cases():
                with self.subTest(alternate_head=alternate_head, step=step, event=event, before=before):
                    old = self.round_two_old_script(self.steps[step]['run'])
                    result, selected = self.run_step(step, event=event, before=before, script=old)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertNotIn(self.active, alternate.git('rev-list', selected).splitlines())
                    if step == SCAN:
                        self.assertNotIn(self.marker, self.scan_patches.read_text())
                    expected = (self.head if before == ZERO or event == 'workflow_dispatch'
                                else self.repo.base + '..' + self.head)
                    self.assert_selected(step, expected, event=event, before=before)
                    if step == SCAN:
                        self.assertIn(self.marker, self.scan_patches.read_text())
            for event in ('pull_request', 'push', 'workflow_dispatch'):
                with self.subTest(alternate_head=alternate_head, step='scope', event=event):
                    old = dict(scope, run=self.round_two_old_script(scope['run']))
                    result, output = decide(self.repo, old, event)
                    full = event == 'workflow_dispatch' or (event == 'push' and alternate_head == clean)
                    self.assertEqual((result.returncode, output),
                                     (0, 'full=' + str(full).lower() + '\n'), result.stderr)
                    result, output = decide(self.repo, scope, event)
                    self.assertEqual((result.returncode, output), (0, 'full=true\n'), result.stderr)

    def test_every_inherited_git_variable_is_removed_before_first_git_call(self):
        audit = self.repo.root / 'environment-audit'
        self.repo.env.update(GIT_FUTURE_SYNTHETIC='synthetic', GIT_CONFIG_COUNT='1',
                             GIT_CONFIG_KEY_0='core.abbrev', GIT_CONFIG_VALUE_0='12',
                             GIT_NO_REPLACE_OBJECTS='0', ENV_AUDIT=str(audit))
        self.executable('git', '#!/bin/bash\n'
                        'for name in "${!GIT_@}"; do printf "%s\\n" "$name"; done >> "$ENV_AUDIT"\n'
                        'exec /usr/bin/git "$@"\n')
        for step, event, before in self.history_cases():
            with self.subTest(step=step, event=event, before=before):
                audit.write_text('')
                self.run_step(step, event=event, before=before)
                self.assertEqual(set(audit.read_text().splitlines()), {'GIT_NO_REPLACE_OBJECTS'})
                for name in ('drop-git-unset', 'late-git-unset'):
                    with self.subTest(mutant=name):
                        audit.write_text('')
                        mutant = self.guard_mutant(self.steps[step]['run'], name)
                        self.run_step(step, event=event, before=before, script=mutant)
                        self.assertIn('GIT_FUTURE_SYNTHETIC', audit.read_text().splitlines())
        for event in ('pull_request', 'push', 'workflow_dispatch'):
            with self.subTest(step='scope', event=event):
                audit.write_text('')
                decide(self.repo, self.scope_step(), event, path=str(self.bin) + ':' + os.defpath)
                self.assertEqual(set(audit.read_text().splitlines()), {'GIT_NO_REPLACE_OBJECTS'})
                for name in ('drop-git-unset', 'late-git-unset'):
                    with self.subTest(mutant=name):
                        audit.write_text('')
                        step = self.scope_step()
                        mutant = self.guard_mutant(step['run'], name)
                        decide(self.repo, dict(step, run=mutant), event, path=str(self.bin) + ':' + os.defpath)
                        self.assertIn('GIT_FUTURE_SYNTHETIC', audit.read_text().splitlines())

    def test_repository_must_be_current_directory_and_workspace(self):
        root = self.repo.root
        nested = root / 'nested'
        nested.mkdir()
        self.repo.root = nested
        self.assert_all_refused()
        for step, event, before in self.history_cases():
            with self.subTest(step=step, event=event, before=before, mutant='drop-toplevel-check'):
                mutant = self.guard_mutant(self.steps[step]['run'], 'drop-toplevel-check')
                _, selected = self.run_step(step, event=event, before=before, script=mutant)
                self.assertIsNotNone(selected, 'mutant reaches consumer from a subdirectory')
        for event in ('pull_request', 'push', 'workflow_dispatch'):
            with self.subTest(step='scope', event=event, mutant='drop-toplevel-check'):
                step = self.scope_step()
                mutant = self.guard_mutant(step['run'], 'drop-toplevel-check')
                result, output = decide(self.repo, dict(step, run=mutant), event)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertNotEqual(output, '')
        self.repo.root = root
        self.repo.env['GITHUB_WORKSPACE'] = str(nested)
        self.assert_all_refused()
        self.repo.env['GITHUB_WORKSPACE'] = str(root)
        self.assert_pr_range()
        result, output = decide(self.repo, self.scope_step(), 'pull_request')
        self.assertEqual((result.returncode, output), (0, 'full=true\n'), result.stderr)

    def assert_workspace_steps(self, accepted, prefix='', mutant=None):
        def script(text):
            return prefix + (self.guard_mutant(text, mutant) if mutant else text)

        for step, event, before in self.history_cases():
            with self.subTest(step=step, event=event, before=before, mutant=mutant):
                kwargs = dict(event=event, before=before, script=script(self.steps[step]['run']))
                if accepted:
                    expected = (self.head if before == ZERO or event == 'workflow_dispatch'
                                else self.repo.base + '..' + self.head)
                    self.assert_selected(step, expected, **kwargs)
                    if step == SCAN:
                        self.assertIn(self.marker, self.scan_patches.read_text())
                else:
                    self.assert_refused(step, **kwargs)
        scope = self.scope_step()
        for event in ('pull_request', 'push', 'workflow_dispatch'):
            with self.subTest(step='scope', event=event, mutant=mutant):
                result, output = decide(self.repo, dict(scope, run=script(scope['run'])), event,
                                        path=str(self.bin) + ':' + os.defpath)
                if accepted:
                    self.assertEqual((result.returncode, output), (0, 'full=true\n'), result.stderr)
                else:
                    self.assertNotEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(output, '')

    def workspace_aliases(self):
        self.fresh_clone()
        root = self.repo.root
        alias = root.parent / 'workspace alias'
        alias.symlink_to(root, target_is_directory=True)
        ancestor = root.parent / 'ancestor alias'
        ancestor.symlink_to(root.parent, target_is_directory=True)
        return root, (alias, ancestor / root.name)

    def test_workspace_aliases_reach_consumers_and_scope(self):
        root, aliases = self.workspace_aliases()
        for alias in aliases:
            for cwd, workspace in ((alias, alias), (root, alias), (alias, root), (alias, None)):
                with self.subTest(cwd=cwd, workspace=workspace):
                    self.repo.root = cwd
                    self.repo.env['PWD'] = str(cwd)
                    if workspace is None:
                        self.repo.env.pop('GITHUB_WORKSPACE', None)
                    else:
                        self.repo.env['GITHUB_WORKSPACE'] = str(workspace)
                    self.assert_workspace_steps(accepted=True)

    def test_distinct_newline_workspaces_are_refused_before_consumers(self):
        self.fresh_clone()
        root = self.repo.root
        for suffix in ('\n', '\n\n'):
            self.repo.root = root
            other = self.repo.clone(root.with_name(root.name + suffix))
            other.git('update-ref', 'refs/remotes/origin/main', self.repo.base)
            # Give the second real checkout a clean, docs-only range. Auditing
            # it instead of the requested checkout must not yield a green result.
            other.head(other.commit(other.tree('seed', self.repo.docs_path), [self.repo.base]))
            (other.root / 'scripts').mkdir()
            (other.root / 'scripts/check-commit-identity.sh').write_bytes(
                (ROOT / 'scripts/check-commit-identity.sh').read_bytes())
            alias = root.parent / ('newline alias ' + str(len(suffix)))
            alias.symlink_to(other.root, target_is_directory=True)
            self.assertFalse(root.samefile(other.root))
            self.assertTrue(alias.samefile(other.root))
            for cwd, workspace in ((root, other.root), (other.root, root),
                                   (root, alias), (alias, root)):
                with self.subTest(suffix=repr(suffix), cwd=cwd, workspace=workspace):
                    self.repo.root = cwd
                    self.repo.env.update(PWD=str(cwd), GITHUB_WORKSPACE=str(workspace))
                    self.assert_workspace_steps(accepted=False)

    def test_matching_newline_workspace_aliases_reach_consumers_and_scope(self):
        self.fresh_clone()
        root = self.repo.root.with_name(self.repo.root.name + '\n\n')
        self.repo.root.rename(root)
        alias = root.parent / 'newline alias'
        alias.symlink_to(root, target_is_directory=True)
        for cwd, workspace in ((root, root), (root, alias), (alias, root),
                               (alias, alias), (root, None), (alias, None)):
            with self.subTest(cwd=cwd, workspace=workspace):
                self.repo.root = cwd
                self.repo.env['PWD'] = str(cwd)
                if workspace is None:
                    self.repo.env.pop('GITHUB_WORKSPACE', None)
                else:
                    self.repo.env['GITHUB_WORKSPACE'] = str(workspace)
                self.assert_workspace_steps(accepted=True)

    def test_wrong_or_unresolvable_workspace_is_refused(self):
        self.fresh_clone()
        root = self.repo.root
        other = self.repo.clone(root.parent / 'other checkout')
        alias = root.parent / 'other alias'
        alias.symlink_to(other.root, target_is_directory=True)
        nested = root / 'nested'
        nested.mkdir()
        missing = root.parent / 'missing'
        dangling = root.parent / 'dangling alias'
        dangling.symlink_to(missing, target_is_directory=True)
        regular = root.parent / 'regular file'
        regular.touch()
        for cwd, workspace in ((root, other.root), (root, alias), (root, missing),
                               (root, dangling), (root, regular), (root, nested),
                               (nested, root), (nested, None)):
            with self.subTest(cwd=cwd, workspace=workspace):
                self.repo.root = cwd
                self.repo.env['PWD'] = str(cwd)
                if workspace is None:
                    self.repo.env.pop('GITHUB_WORKSPACE', None)
                else:
                    self.repo.env['GITHUB_WORKSPACE'] = str(workspace)
                self.assert_workspace_steps(accepted=False)
        self.repo.root = root
        self.repo.env.pop('GITHUB_WORKSPACE', None)
        # Bash repairs an invalid inherited PWD at startup. Set it inside the
        # scratch script to exercise a wrong fallback when the workspace is unset.
        self.assert_workspace_steps(accepted=False, prefix='PWD=' + shlex.quote(str(other.root)) + '\n')

    def test_workspace_resolver_failures_stop_before_consumers(self):
        root, aliases = self.workspace_aliases()
        self.repo.env.update(PWD=str(root), GITHUB_WORKSPACE=str(aliases[0]))
        for side, comparison in (('cwd', '!='), ('workspace', '=')):
            for output in ('', 'builtin pwd "$@"\n'):
                with self.subTest(side=side, valid_output=bool(output)):
                    # Fail only the selected builtin invocation, including the
                    # harder case where it prints the right path before failing.
                    prefix = ('pwd() {\n'
                              f'  if [ "$PWD" {comparison} "$GITHUB_WORKSPACE" ]; then\n'
                              + output + '    return 37\n  fi\n  builtin pwd "$@"\n}\n')
                    self.assert_workspace_steps(accepted=False, prefix=prefix)
                    if output:
                        self.assert_workspace_steps(accepted=True, prefix=prefix,
                                                    mutant=f'accept-{side}-resolution-failure')
        self.repo.env['GITHUB_WORKSPACE'] = str(root)
        # Deterministic inaccessible-directory probe, even when tests run as root.
        self.assert_workspace_steps(accepted=False, prefix='cd() { return 37; }\n')
        self.assert_workspace_steps(accepted=True, prefix='cd() { return 37; }\n',
                                    mutant='accept-workspace-cd-failure')

    def test_literal_or_partially_resolved_mutants_refuse_valid_aliases(self):
        root, aliases = self.workspace_aliases()
        for alias in aliases:
            for mutant, cwd, workspace in (('literal-workspace-comparison', alias, alias),
                                           ('logical-cwd', alias, root),
                                           ('logical-workspace', root, alias)):
                with self.subTest(alias=alias, mutant=mutant):
                    self.repo.root = cwd
                    self.repo.env.update(PWD=str(cwd), GITHUB_WORKSPACE=str(workspace))
                    self.assert_workspace_steps(accepted=True)
                    self.assert_workspace_steps(accepted=False, mutant=mutant)

    def test_graft_and_toplevel_probe_errors_fail_closed(self):
        for args, valid in (('rev-parse --git-path info/grafts', '.git/info/grafts\n'),
                            ('rev-parse --show-toplevel', str(self.repo.root) + '\n')):
            for output, status in ((valid, 37), ('', 37), ('', 0)):
                with self.subTest(args=args, output=output, status=status):
                    self.executable('git', '#!/bin/bash\n'
                                    'if [ "$*" = ' + shlex.quote(args) + ' ]; then\n'
                                    '  printf %s ' + shlex.quote(output) + '\n'
                                    '  exit ' + str(status) + '\nfi\nexec /usr/bin/git "$@"\n')
                    self.assert_all_refused()

    def guard_variants(self, script, names):
        from mutation_sweep import history_guard_mutations
        # Reconstruct the earlier script before replacement/shallow guards;
        # named single-guard mutants are also exercised natively below.
        old = self.round_two_old_script(script).replace('export GIT_NO_REPLACE_OBJECTS=1\n', '').replace(
            'shallow=$(git rev-parse --is-shallow-repository) || exit 1\n', '').replace(
            '[ "$shallow" = false ] || exit 1\n', '')
        return [('old', old)] + [(name, changed) for name, changed in history_guard_mutations(script)
                                if name in names]

    def test_replacement_in_full_clone_cannot_hide_bad_commit(self):
        self.fresh_clone()
        self.assertEqual(self.repo.git('rev-parse', '--is-shallow-repository'), 'false')
        # Endpoint IDs still verify, but replacement content and ancestry hide
        # B. Only a docs patch remains under the replacement interpretation.
        replacement = self.repo.commit(self.repo.tree('seed', self.repo.docs_path), [self.repo.base])
        self.repo.git('replace', self.head, replacement)
        for oid in (self.repo.base, self.head):
            self.assertEqual(self.repo.git('rev-parse', '--verify', oid + '^{commit}'), oid)
        self.assertIn(self.active, self.repo.git('--no-replace-objects', 'rev-list',
                                                self.repo.base + '..' + self.head))
        for step, event, before in self.history_cases():
            with self.subTest(step=step, event=event, before=before):
                for name, script in self.guard_variants(self.steps[step]['run'],
                                                        ('drop-no-replace', 'unexport-no-replace')):
                    with self.subTest(variant=name):
                        result, selected = self.run_step(step, event=event, before=before, script=script)
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertNotIn(self.active, self.repo.git('rev-list', selected).splitlines())
                        self.assertNotIn(self.marker, self.patches(selected))
                        if step == SCAN:
                            self.assertNotIn(self.marker, self.scan_patches.read_text())
                expected = (self.head if before == ZERO or event == 'workflow_dispatch'
                            else self.repo.base + '..' + self.head)
                self.assert_selected(step, expected, event=event, before=before)
                if step == SCAN:
                    # Read the patches from the consumer subprocess itself:
                    # exporting the flag must protect gitleaks' Git child too.
                    self.assertIn(self.marker, self.scan_patches.read_text())

    def test_scope_disables_replacements_before_git(self):
        step = next(step for step in parse((ROOT / '.github/workflows/ci.yml').read_text())['jobs']['scope']['steps'] if step.get('id') == 'decide')
        docs_tree = self.repo.tree('seed', self.repo.docs_path)
        docs = self.repo.commit(docs_tree, [self.repo.base])
        covered = self.repo.commit(docs_tree, [self.repo.base, docs])
        self.repo.git('replace', self.head, covered)
        for event in ('pull_request', 'push'):
            with self.subTest(event=event):
                for name, script in self.guard_variants(step['run'],
                                                        ('drop-no-replace', 'unexport-no-replace')):
                    with self.subTest(variant=name):
                        result, output = decide(self.repo, dict(step, run=script), event)
                        self.assertEqual((result.returncode, output), (0, 'full=false\n'), result.stderr)
                result, output = decide(self.repo, step, event)
                self.assertEqual((result.returncode, output), (0, 'full=true\n'), result.stderr)

    def test_shallow_clone_refuses_before_consumers_then_unshallow_restores_coverage(self):
        self.fresh_clone(shallow=True)
        self.assertEqual(self.repo.git('rev-parse', '--is-shallow-repository'), 'true')
        for oid in (self.repo.base, self.head):
            self.assertEqual(self.repo.git('rev-parse', '--verify', oid + '^{commit}'), oid)
        for step, event, before in self.history_cases():
            with self.subTest(step=step, event=event, before=before):
                for name, script in self.guard_variants(self.steps[step]['run'], ('drop-shallow-check',)):
                    with self.subTest(variant=name):
                        result, selected = self.run_step(step, event=event, before=before, script=script)
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertEqual(self.repo.git('rev-list', selected), self.head)
                        self.assertNotIn(self.marker, self.patches(selected))
                        if step == SCAN:
                            self.assertNotIn(self.marker, self.scan_patches.read_text())
                self.assert_refused(step, event=event, before=before)
        # Only local file transport; no network, and the workflow never repairs
        # history itself. This is a positive control for the fixture.
        self.repo.git('fetch', '--quiet', '--unshallow', 'origin')
        self.assertEqual(self.repo.git('rev-parse', '--is-shallow-repository'), 'false')
        for step, event, before in self.history_cases():
            with self.subTest(unshallow=True, step=step, event=event, before=before):
                expected = (self.head if before == ZERO or event == 'workflow_dispatch'
                            else self.repo.base + '..' + self.head)
                self.assert_selected(step, expected, event=event, before=before)
                if step == SCAN:
                    self.assertIn(self.marker, self.scan_patches.read_text())

    def test_scope_refuses_shallow_history_without_output(self):
        self.fresh_clone(shallow=True)
        step = next(step for step in parse((ROOT / '.github/workflows/ci.yml').read_text())['jobs']['scope']['steps'] if step.get('id') == 'decide')
        for event in ('pull_request', 'push', 'workflow_dispatch'):
            with self.subTest(event=event):
                for name, script in self.guard_variants(step['run'], ('drop-shallow-check',)):
                    with self.subTest(variant=name):
                        result, output = decide(self.repo, dict(step, run=script), event)
                        self.assertEqual((result.returncode, output), (0, 'full=true\n'), result.stderr)
                result, output = decide(self.repo, step, event)
                self.assertNotEqual(result.returncode, 0, result.stderr)
                self.assertEqual(output, '')

    def test_shallow_probe_failure_or_unexpected_output_fails_closed(self):
        scope = next(step for step in parse((ROOT / '.github/workflows/ci.yml').read_text())['jobs']['scope']['steps'] if step.get('id') == 'decide')
        for output, status in (('false\n', 37), ('', 37), ('true\n', 0), ('', 0),
                               ('FALSE\n', 0), (' false\n', 0), ('false true\n', 0),
                               ('false\ntrue\n', 0)):
            self.executable('git', '#!/bin/bash\n'
                            'if [ "$*" = "rev-parse --is-shallow-repository" ]; then\n'
                            '  printf %s ' + shlex.quote(output) + '\n'
                            '  exit ' + str(status) + '\nfi\nexec /usr/bin/git "$@"\n')
            for step, event, before in self.history_cases():
                with self.subTest(output=output, status=status, step=step, event=event, before=before):
                    self.assert_refused(step, event=event, before=before)
                    if (output, status) == ('false\n', 37):
                        for name, script in self.guard_variants(self.steps[step]['run'],
                                                                ('accept-shallow-probe-failure',)):
                            with self.subTest(variant=name):
                                result, selected = self.run_step(step, event=event, before=before,
                                                                 script=script)
                                self.assertIsNotNone(selected, result.stderr)
            for event in ('pull_request', 'push', 'workflow_dispatch'):
                with self.subTest(output=output, status=status, step='scope', event=event):
                    result, decision = decide(self.repo, scope, event,
                                              path=str(self.bin) + ':' + os.defpath)
                    self.assertNotEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(decision, '')
                    if (output, status) == ('false\n', 37):
                        for name, script in self.guard_variants(scope['run'],
                                                                ('accept-shallow-probe-failure',)):
                            with self.subTest(variant=name):
                                result, decision = decide(self.repo, dict(scope, run=script), event,
                                                          path=str(self.bin) + ':' + os.defpath)
                                self.assertEqual((result.returncode, decision), (0, 'full=true\n'),
                                                 result.stderr)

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
            self.assertTrue({'abbreviated-range', 'drop-ref-status', 'narrow-range',
                             'drop-no-replace', 'unexport-no-replace', 'drop-shallow-check',
                             'accept-shallow-probe-failure', 'drop-git-unset', 'drop-graft-check',
                             'drop-toplevel-check', 'late-git-unset',
                             'literal-workspace-comparison', 'logical-cwd', 'logical-workspace',
                             'accept-cwd-resolution-failure', 'accept-workspace-resolution-failure',
                             'accept-workspace-cd-failure'} | {
                                 'drop-' + capture + '-sentinel' + suffix
                                 for capture in ('toplevel', 'cwd', 'workspace')
                                 for suffix in ('', '-strip')
                             } <= seen)
            counts.append(len(seen))
        self.assertEqual(counts, [40, 32])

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
