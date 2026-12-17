"""Conservative reference guard for the workflow's inert paths.

This is a static tripwire, not general data-flow analysis. A new dependency
requires shrinking the inert set; constructing paths dynamically can evade it.
Existing non-dependencies are pinned by file, exact source line and count.
"""
import ast
from collections import Counter
from pathlib import Path
import posixpath
import py_compile
import re
import subprocess
import tempfile
import unittest

from test_workflow_policy import ROOT, parse


# Only this literal data assignment is omitted when scanning this very file.
# No file or function is exempt; adding even a duplicate reference fails.
NON_DEPENDENCIES = {'cmd/agentd/retirement_test.go': [('const refusal = "agentd is retired and frozen; refusing to run. See '
                                    'docs/migration/frozen-audit-disposition-2026-10-14.md.\\n"',
                                    1,
                                    'Diagnostic text; the document is not opened.')],
 'cmd/controller/legacy_worker_test.go': [('if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || '
                                           'string(output) != "agentd is retired and frozen; refusing to '
                                           'run. See '
                                           'docs/migration/frozen-audit-disposition-2026-10-14.md.\\n" {',
                                           1,
                                           'Retired agentd refusal output asserted; the document is not '
                                           'opened.')],
 'cmd/controller/retirement_test.go': [('const refusal = "controller is retired and frozen; refusing to run. '
                                        'See docs/migration/frozen-audit-disposition-2026-10-14.md.\\n"',
                                        1,
                                        'Diagnostic text; the document is not opened.')],
 'internal/api/p18_failure_matrix_test.go': [('// recorded in '
                                              'docs/migration/p18-failure-injection-matrix-2026-10-09.md; '
                                              'run',
                                              1,
                                              'Comment linking historical evidence; no file access.')],
 'internal/orchestrator/p18_helpers_test.go': [('// recorded in '
                                                'docs/migration/p18-failure-injection-matrix-2026-10-09.md; '
                                                'run',
                                                1,
                                                'Comment linking historical evidence; no file access.')],
 'internal/orchestrator/p18_recovery_test.go': [('// retried onto a fresh attempt (docs/architecture.md: '
                                                 'provider failure starts',
                                                 1,
                                                 'Comment linking historical evidence; no file access.')],
 'scripts/check-ci-runner-policy-self-hosted.py': [('docs/*|README.md|AGENTS.md|CLAUDE.md|GEMINI.md|CONTRIBUTING.md|REVIEW.md|SECURITY.md|LICENSE) '
                                                    'return 0 ;;',
                                                    1,
                                                    'Preserved self-hosted inert predicate data; no document '
                                                    'is read.')],
 'scripts/check-ci-runner-policy.py': [('docs/*|README.md|README.zh-CN.md|README.zh-TW.md|README.ja.md|README.ko.md|AGENTS.md|CLAUDE.md|GEMINI.md|CONTRIBUTING.md|REVIEW.md|SECURITY.md|LICENSE) '
                                        'return 0 ;;',
                                        1,
                                        'Pinned inert predicate data; no document is read.'),
                                       ('SELF_HOSTED_README = "README.md"',
                                        1,
                                        'Preserved-workflow inventory name (deploy/runner/workflows), not a '
                                        'root document read.')],
 'tests/ci/mutation_sweep.py': [("value = dict(base['on'][event] or {}, **{key: ['docs/**']})",
                                 1,
                                 'Workflow mutation data; no document is read.')],
 'tests/ci/test_scope_decision.py': [("docs_path = 'docs/probe.md'",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("inert = ['docs/guide.md', 'docs/nested/anything', 'README.md', "
                                      "'AGENTS.md',",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("'CLAUDE.md', 'GEMINI.md', 'CONTRIBUTING.md', 'REVIEW.md',",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("'SECURITY.md', 'LICENSE', 'docs/runbooks-lookalike/guide.md',",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("'README.zh-CN.md', 'README.zh-TW.md', 'README.ja.md', 'README.ko.md']",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("'tools/new.py', 'scripts/new.sh', 'ui/README.md', 'deploy/README.md',",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("'nested/README.md', 'README.md.bak', 'unknown', 'docs',",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("'README.fr.md', 'README.zh-cn.md', 'README.ja.md.bak', "
                                      "'ui/README.ko.md']",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("for paths, full in ((['docs/first.md', 'README.md'], 'false'),",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("(['docs/first.md', 'internal/last.go'], 'true'),",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("(['a.go', 'docs/last.md'], 'true')):",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("self.repo.head(self.repo.commit(self.repo.tree('seed', "
                                      "'docs/guide.md'), [self.repo.base]))",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("for before, after, full in (('docs/old.md', 'docs/new.md', 'false'),",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("('code.go', 'docs/moved.md', 'true'),",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("('docs/old.md', 'code.go', 'true'),",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("('docs/old.md', None, 'false'),",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("for name, full in (('docs/line\\nREADME.md', 'false'),",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ('(\'docs/quote\\\'"\\t\\\\\\udcff.md\', \'false\'),',
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("p2 = self.repo.commit(self.repo.tree('seed', 'docs/a'), "
                                      '[self.repo.base])',
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ("doc_tree = self.repo.tree('seed', 'docs/counterexample.md')",
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.'),
                                     ('"  printf \'docs/partial.md\\\\0\'\\n  exit 37\\nfi\\n"',
                                      1,
                                      'Synthetic Git tree/path data; no repository document is read.')],
 'tests/ci/test_workflow_policy.py': [("'deploy/runner/workflows/README.md'):",
                                       1,
                                       'Copies the preserved deploy/runner/workflows README into a synthetic '
                                       'root.'),
                                      ('line = next(row for row in script.splitlines() if '
                                       "row.strip().startswith('docs/*|'))",
                                       1,
                                       'Asserts the docs-only path names in the scope script; no document is '
                                       'read.'),
                                      ("for name in ('README.md', 'README.zh-CN.md', 'README.zh-TW.md', "
                                       "'README.ja.md', 'README.ko.md'):",
                                       1,
                                       'Asserts the docs-only path names in the scope script; no document is '
                                       'read.'),
                                      ("self.assertFalse([name for name in names if '*' in name and name != "
                                       "'docs/*'])",
                                       1,
                                       'Asserts the docs-only path names in the scope script; no document is '
                                       'read.')],
 'tests/contracts/test_recovery_manifest.py': [("'templates](../../deploy/hermes/README.md) retain their "
                                                "independent gates.',",
                                                1,
                                                'Link text asserted in an excluded runbook; target is not '
                                                'read.')],
 'tests/provisioning/test_reproducible.py': [('(source / "LICENSE").write_bytes(notice)',
                                              1,
                                              'Synthetic source/toolchain/module fixtures, not repository '
                                              'documents.'),
                                             ('(toolchain / "LICENSE").write_bytes(notice)',
                                              1,
                                              'Synthetic source/toolchain/module fixtures, not repository '
                                              'documents.'),
                                             ('files[module_path + "@" + version + "/LICENSE"] = notice',
                                              1,
                                              'Synthetic source/toolchain/module fixtures, not repository '
                                              'documents.'),
                                             ('(self.source / "LICENSE").write_text("Synthetic licence '
                                              'notice.\\n")',
                                              1,
                                              'Synthetic source/toolchain/module fixtures, not repository '
                                              'documents.'),
                                             ('(self.toolchain / "LICENSE").write_text("Synthetic toolchain '
                                              'licence.\\n")',
                                              1,
                                              'Synthetic source/toolchain/module fixtures, not repository '
                                              'documents.'),
                                             ('replacement = self.git("rev-parse", '
                                              '"HEAD:LICENSE").decode().strip()',
                                              1,
                                              'Synthetic source/toolchain/module fixtures, not repository '
                                              'documents.'),
                                             ('oid = self.git("rev-parse", "HEAD:LICENSE").strip()',
                                              1,
                                              'Synthetic source/toolchain/module fixtures, not repository '
                                              'documents.')],
 'tools/provisioning/build_binaries.py': [('if PurePosixPath(relative).name.upper().startswith(("LICENSE", '
                                           '"LICENCE", "COPYING", "NOTICE", "PATENTS", "AUTHORS", '
                                           '"COPYRIGHT")):',
                                           1,
                                           'Notices from supplied build source/toolchain/cache; CI supplies '
                                           'synthetic fixtures.'),
                                          ('"project": encoded_notice("LICENSE", (source / '
                                           '"LICENSE").read_bytes()),',
                                           1,
                                           'Notices from supplied build source/toolchain/cache; CI supplies '
                                           'synthetic fixtures.'),
                                          ('"toolchain": encoded_notice("LICENSE", (goroot / '
                                           '"LICENSE").read_bytes()),',
                                           1,
                                           'Notices from supplied build source/toolchain/cache; CI supplies '
                                           'synthetic fixtures.')]}


def inert_contract():
    steps = parse((ROOT / '.github/workflows/verify.yml').read_text())['jobs']['change-scope']['steps']
    script = next(step for step in steps if step.get('id') == 'decide')['run']
    body = script.split('inert() {\n', 1)[1].split('\n}', 1)[0]
    rows = re.findall(r'^\s+([^\n]+)\) return ([01]) ;;$', body, flags=re.M)
    assert len(rows) == 3 and rows[-1] == ('*', '1'), 'unexpected inert contract'
    return rows[0][0].split('|'), rows[1][0].split('|')


def scan_references(root, paths, exceptions=None):
    excluded, allowed = inert_contract()
    roots = [p for p in allowed if '/' not in p]
    prefixes = [p[:-2] for p in allowed if p.endswith('/*')]
    pattern = re.compile(
        r'(?<![\w.-])(?:' + '|'.join(re.escape(p) for p in prefixes)
        + r''')(?:/[^\s'"`(),;\[\]{}]*|(?=['"]|$))'''
        + r'|(?<![\w.-])(?:' + '|'.join(re.escape(p) for p in roots) + r')(?![\w.-])')
    remaining = Counter({(name, line): count
                         for name, entries in (exceptions or {}).items()
                         for line, count, reason in entries})
    failures = []
    for relative in paths:
        # Bytecode and tool caches are generated artifacts, not source inputs.
        if (relative.suffix in ('.pyc', '.pyo') or
                any(part in {'__pycache__', '.pytest_cache', '.mypy_cache', '.ruff_cache'}
                    for part in relative.parts)):
            continue
        name = relative.as_posix()
        whole_file = (name.endswith('_test.go') or
                      (name.startswith('tests/') and name.endswith('.py')) or
                      name.startswith(('tools/', 'scripts/')))
        if not whole_file and not name.endswith('.go'):
            continue
        text = (root / relative).read_text(errors='surrogateescape')
        data_lines = set()
        if name == 'tests/ci/test_inert_paths.py':
            for node in ast.parse(text).body:
                if (isinstance(node, ast.Assign) and len(node.targets) == 1 and
                        isinstance(node.targets[0], ast.Name) and
                        node.targets[0].id == 'NON_DEPENDENCIES'):
                    # Only static exception data can be omitted, never code.
                    ast.literal_eval(node.value)
                    data_lines.update(range(node.lineno, node.end_lineno + 1))
        for number, line in enumerate(text.splitlines(), 1):
            if number in data_lines or (not whole_file and '//go:embed' not in line):
                continue
            # Recognize simple Python path division/concatenation and Go Join
            # literals. A split over multiple lines still trips on the prefix.
            joined = re.sub(r'''['"]\s*[,/+]\s*['"]''', '/', line)
            matches = [posixpath.normpath(m.group()) for m in pattern.finditer(joined)]
            inert = [p for p in matches if not any(
                p == e[:-2] or p.startswith(e[:-1]) for e in excluded)]
            if not inert:
                continue
            key = (name, line.strip())
            if remaining[key] > 0:
                remaining[key] -= 1
            else:
                failures.append((name, number))
    failures.extend((name, 'unused reference exception')
                    for (name, line), count in remaining.items() if count)
    return failures


def source_paths(root):
    result = subprocess.run(['git', 'ls-files', '-z', '--cached', '--others', '--exclude-standard'],
                            cwd=root, capture_output=True, check=True)
    return sorted(set(Path(p.decode('utf-8', 'surrogateescape'))
                      for p in result.stdout.split(b'\0') if p))


class InertPathGuardTests(unittest.TestCase):
    def setUp(self):
        self.excluded, self.allowed = inert_contract()
        self.doc_prefix = next(p[:-1] for p in self.allowed if p.endswith('/*'))
        self.root_file = next(p for p in self.allowed if '/' not in p)

    def probe(self, relative, content, exceptions=None):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            path = root / relative
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(content)
            return scan_references(root, [Path(relative)], exceptions)

    def test_repository_has_no_unreviewed_inert_references(self):
        self.assertEqual(scan_references(ROOT, source_paths(ROOT), NON_DEPENDENCIES), [])

    def test_every_required_source_surface_is_scanned(self):
        # Exercise all root files, all inert prefixes and every scan surface.
        references = [p if '*' not in p else p[:-1] + 'synthetic.md' for p in self.allowed]
        for relative in ('internal/synthetic_test.go', 'internal/embed.go',
                         'tests/nested/synthetic.py', 'tools/probe.py', 'tools/data',
                         'scripts/probe.sh', 'scripts/nested/data'):
            for reference in references:
                content = ('//go:embed ' if relative.endswith('embed.go') else 'read ') + reference + '\n'
                with self.subTest(file=relative, reference=reference):
                    self.assertTrue(self.probe(relative, content))

    def test_untracked_generated_caches_are_ignored_but_new_source_is_scanned(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            subprocess.run(['git', 'init', '--quiet', '--template=', str(root)], check=True)
            source = root / 'synthetic.py'
            source.write_text(f'notice = "read {self.root_file}\\n"\n')
            bytecode = root / 'tools/provisioning/__pycache__/build_binaries.cpython-synthetic.pyc'
            bytecode.parent.mkdir(parents=True)
            py_compile.compile(str(source), cfile=str(bytecode), doraise=True)
            generated = [bytecode.relative_to(root)]
            for name in ('tools/probe.pyc', 'scripts/probe.pyo',
                         'tools/__pycache__/nested/data', 'scripts/.pytest_cache/data',
                         'tools/.mypy_cache/data.json', 'tools/.ruff_cache/data'):
                path = root / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(f'read {self.root_file}\n')
                generated.append(Path(name))
            paths = source_paths(root)
            self.assertTrue(set(generated) <= set(paths), 'exercise untracked cache entries')
            self.assertEqual(scan_references(root, paths), [])
            new_source = root / 'tools/provisioning/new_reference.py'
            new_source.write_text(f'open("{self.root_file}")\n')
            self.assertEqual(scan_references(root, source_paths(root)),
                             [(new_source.relative_to(root).as_posix(), 1)])

    def test_direct_joined_prefix_and_multiline_paths(self):
        prefix = self.doc_prefix.rstrip('/')
        snippets = [
            f'(ROOT / "{prefix}/synthetic.md").read_text()',
            f'(ROOT / "{prefix}" / "synthetic.md").read_text()',
            f'filepath.Join("..", "..", "{prefix}", "synthetic.md")',
            f'path.Join("{prefix}",\n "synthetic.md")',
            f'root.glob("{self.doc_prefix}**")',
            f'prefix = "{self.doc_prefix}"',
            f'open("{self.excluded[0][:-1]}../synthetic.md")',
            f'open("../../{self.doc_prefix}synthetic.md")',
            f'read_file("{self.root_file}")',
        ]
        for snippet in snippets:
            with self.subTest(snippet=snippet):
                self.assertTrue(self.probe('tests/synthetic.py', snippet))

    def test_excluded_doc_dependencies_stay_heavy(self):
        for excluded in self.excluded:
            reference = excluded[:-1] + 'synthetic.md'
            joined = ' / '.join(repr(part) for part in reference.split('/'))
            for text in (reference, joined):
                with self.subTest(reference=reference, text=text):
                    self.assertEqual(self.probe('tests/synthetic.py', text), [])

    def test_non_test_go_only_checks_embeds(self):
        self.assertEqual(self.probe('internal/ordinary.go', '// see ' + self.root_file), [])
        self.assertTrue(self.probe('internal/ordinary.go', '//go:embed ' + self.root_file))
        self.assertTrue(self.probe('internal/ordinary_test.go', '// see ' + self.root_file))

    def test_exceptions_are_exact_counted_lines_not_file_exemptions(self):
        relative = 'tests/synthetic.py'
        line = 'message = "see ' + self.doc_prefix + 'synthetic.md"'
        exception = {relative: [(line, 1, 'Synthetic diagnostic, not a file read.')]}
        self.assertEqual(self.probe(relative, line, exception), [])
        self.assertTrue(self.probe(relative, line + '\n' + line, exception))
        self.assertTrue(self.probe(relative, 'open("' + self.root_file + '")', exception))
        self.assertTrue(self.probe('tests/other.py', line, exception))
        self.assertTrue(self.probe(relative, 'unrelated', exception),
                        'stale exceptions must be removed, not kept as future bypasses')


if __name__ == '__main__':
    unittest.main()
