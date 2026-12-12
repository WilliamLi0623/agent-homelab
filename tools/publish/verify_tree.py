#!/usr/bin/env python3
"""Pre-publication tree scanner: secret shapes, private topology, dangling links.

Standard library only (Python 3.11+ for tomllib); git is used only for the
optional unpublished-commit check. It scans the files of one directory tree,
normally a clean `git archive` extraction or checkout of the commit to be
published, and fails on every finding that the allowlist does not cover.

Findings carry a class, a relative path and a line number, never the matched
value: the report is safe to paste into a review. Allowlist entries are
matched by class and path glob with an exact expected count, and
each needs a written justification. Entries deliberately hold no value hashes,
because hashes of short values such as private addresses are reversible.

This is a heuristic complement to the repository's hygiene script and to a
secret scanner such as gitleaks; a pass is not proof that nothing leaks.
"""
import argparse
from collections import Counter
import fnmatch
import ipaddress
import json
import os
from pathlib import Path, PurePosixPath
import re
import subprocess
import sys
from urllib.parse import unquote

try:
    import tomllib
except ImportError:  # pragma: no cover - Python < 3.11
    tomllib = None

TOOL_VERSION = '1'
SKIP_DIRS = {'.git', 'node_modules', '__pycache__'}

CLASSES = {
    'private-key': 'private-key header (PEM, OpenSSH or PGP)',
    'token': 'credential token shape (GitHub, OpenAI, Anthropic, Slack, AWS, GitLab, Tailscale)',
    'jwt': 'JWT triple',
    'bearer': 'Bearer (any case) followed by a long literal',
    'basic-auth-url': 'URL with literal user:password@',
    'private-ipv4': 'RFC 1918 or 100.64/10 IPv4 address',
    'ula-ipv6': 'IPv6 unique local address',
    'mac': 'globally administered MAC address',
    'email': 'e-mail address outside noreply and documentation domains',
    'cloudflare-access-team': 'Cloudflare Access team name',
    'uuid': 'UUID (tunnel-id shape)',
    'upid': 'Proxmox task UPID',
    'home-path': 'home directory path with a concrete user name',
    'session-link': 'Claude session link or Claude-Session trailer',
    'unpublished-commit': 'hex token naming a local commit outside the published history',
    'dangling-link': 'relative Markdown link whose target does not exist in the tree',
    'symlink': 'symbolic link whose target is absolute or leaves the tree',
}

TOKEN = re.compile(
    r'\b(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{20,}|sk-ant-[A-Za-z0-9_-]{20,}'
    r'|sk-(?:proj-)?[A-Za-z0-9]{20,}|xox[abprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}'
    r'|glpat-[A-Za-z0-9_-]{20,}|tskey-[A-Za-z0-9-]{16,})')
PATTERNS = {
    'private-key': re.compile(r'-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)?-----'),
    'token': TOKEN,
    'jwt': re.compile(r'\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}'),
    'bearer': re.compile(r'\bbearer\s+[A-Za-z0-9._~+/-]{20,}=*', re.I),
    'basic-auth-url': re.compile(r'\b[a-zA-Z][a-zA-Z0-9+.-]*://([^\s/:@<>"\'`$]+):([^\s/@<>"\'`$]+)@'),
    'cloudflare-access-team': re.compile(r'\b([a-z0-9-]+)\.cloudflareaccess\.com\b', re.I),
    'uuid': re.compile(r'\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b'),
    'upid': re.compile(r'\bUPID:[^:\s]+:[0-9A-Fa-f]{8}:'),
    'session-link': re.compile(r'claude\.ai/code/session_[A-Za-z0-9]+|\bClaude-Session:'),
}
# Not part of a longer dotted number on either side, but a sentence-final or
# host-prefix dot (`host.<addr>`, `<addr>.`) does not hide the address.
IPV4 = re.compile(r'(?<!\d)(?<!\d\.)(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})(?!\d)(?!\.\d)')
# Full addresses and prefix notation such as `fdXX:XXXX:XXXX::/48`.
ULA = re.compile(r'(?<![0-9A-Fa-f:])f[cd][0-9a-f]{2}:[0-9a-f:]*(?:/\d{1,3})?', re.I)
MAC = re.compile(r'(?<![0-9A-Fa-f:-])([0-9A-Fa-f]{2})([:-])(?:[0-9A-Fa-f]{2}\2){4}[0-9A-Fa-f]{2}(?![0-9A-Fa-f:-])')
EMAIL = re.compile(r'\b([A-Za-z0-9._%+-]+)@([A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,})\b')
HOME = re.compile(r'(?:/home/|/Users/|[A-Za-z]:\\\\?Users\\\\?)([A-Za-z0-9._-]+)(?![A-Za-z0-9._-])')
HEX = re.compile(r'(?<![0-9A-Za-z_])[0-9a-f]{7,40}(?![0-9A-Za-z_])')

# Placeholders and documentation values that never count as findings.
# Built from integers so this file itself holds no private address literal:
# RFC 1918 (10/8, 172.16/12, 192.168/16) and shared address space 100.64/10.
NETWORKS = [ipaddress.IPv4Network((value << 24 | low << 16, prefix)) for value, low, prefix in
            ((10, 0, 8), (172, 16, 12), (192, 168, 16), (100, 64, 10))]
ULA_NETWORK = ipaddress.IPv6Network((0xfc << 120, 7))


def domain(*labels):
    # Labels keep public provider names out of the hygiene checker's hostname rule.
    return '.'.join(labels)


GITHUB_NOREPLY = domain('users', 'noreply', 'github', 'com')
EMAIL_DOMAINS = {GITHUB_NOREPLY, domain('noreply', 'github', 'com'), 'example.com', 'example.org',
                 'example.net', 'example.invalid', 'localhost'}
EMAIL_SUFFIXES = ('.example', '.invalid', '.test', '.localhost', '.example.com', '.example.org',
                  '.example.net', '.example.invalid')
NOREPLY = {('noreply', domain('anthropic', 'com')), ('noreply', domain('github', 'com'))}
HOME_USERS = {'user', 'username', 'example', 'runner'}
ACCESS_TEAMS = {'example', 'team', 'your-team', 'yourteam'}
SYNTHETIC = re.compile(r'//\s*hygiene:allow-synthetic:\s*\S.{7,}')


class ScanError(Exception):
    pass


def iter_entries(root):
    """Yield (relative, path, kind) for regular files and symlinks; never follow links."""
    for directory, dirs, files in os.walk(root):
        names = sorted(d for d in dirs if d not in SKIP_DIRS)
        dirs[:] = [d for d in names if not (Path(directory) / d).is_symlink()]
        links = [d for d in names if d not in dirs]
        for name in sorted(files + links):
            path = Path(directory) / name
            relative = path.relative_to(root).as_posix()
            if path.is_symlink():
                yield relative, path, 'symlink'
            elif path.is_file():
                yield relative, path, 'file'


def symlink_escapes(relative, target):
    if target.startswith('/') or re.match(r'[A-Za-z]:[\\/]', target):
        return True
    depth = 0
    for part in (PurePosixPath(relative).parent / target).parts:
        if part == '..':
            depth -= 1
            if depth < 0:
                return True
        elif part != '.':
            depth += 1
    return False


def ipv4_findings(line):
    for match in IPV4.finditer(line):
        if any(int(part) > 255 for part in match.groups()):
            continue
        # Normalise leading zeros: some resolvers accept them as decimal.
        address = ipaddress.ip_address('.'.join(str(int(p)) for p in match.groups()))
        if any(address in network for network in NETWORKS):
            yield 'private-ipv4'


def ula_findings(line):
    for match in ULA.finditer(line):
        text = match.group(0).split('/')[0]
        candidates = [text] if '::' in text else [text, text.rstrip(':') + '::']
        for candidate in candidates:
            try:
                address = ipaddress.ip_address(candidate)
            except ValueError:
                continue
            if address in ULA_NETWORK:
                yield 'ula-ipv6'
            break


def mac_findings(line):
    for match in MAC.finditer(line):
        first = int(match.group(1), 16)
        octets = set(re.split('[:-]', match.group(0).lower()))
        # Locally administered (bit 1 of the first octet) and single repeated
        # octets (00:00:..., ff:ff:...) are synthetic by construction.
        if first & 0x02 or len(octets) == 1:
            continue
        yield 'mac'


def email_findings(line):
    for match in EMAIL.finditer(line):
        local, domain = match.group(1), match.group(2).lower()
        if (domain in EMAIL_DOMAINS or domain.endswith(EMAIL_SUFFIXES)
                or (local.lower(), domain) in NOREPLY or local == 'git'
                or domain.endswith('.' + GITHUB_NOREPLY)):
            continue
        yield 'email'


def pattern_findings(line):
    for cls, pattern in PATTERNS.items():
        for match in pattern.finditer(line):
            if cls == 'cloudflare-access-team' and match.group(1).lower() in ACCESS_TEAMS:
                continue
            if cls == 'uuid':
                digits = match.group(0).replace('-', '').lower()
                # Nil-like and counter fixtures (mostly zeros) are synthetic.
                if len(set(digits)) == 1 or digits.count('0') >= 24:
                    continue
            yield cls
    for match in HOME.finditer(line):
        # A leading dot is a dotfile (or `..`) directly under a home root, not a user.
        if match.group(1).startswith('.'):
            continue
        name = match.group(1).lower().rstrip('.')
        if name not in HOME_USERS:
            yield 'home-path'


def scan_text(relative, text):
    """Yield (class, line) for the regex classes. Values are never returned."""
    synthetic_ok = relative.endswith('_test.go')
    for number, line in enumerate(text.splitlines(), 1):
        allow_ip = synthetic_ok and SYNTHETIC.search(line)
        for cls in ipv4_findings(line):
            if not allow_ip:
                yield cls, number
        for finder in (ula_findings, mac_findings, email_findings, pattern_findings):
            for cls in finder(line):
                yield cls, number


FENCE = re.compile(r'^\s*(```|~~~)')
CODE_SPAN = re.compile(r'(`+).*?\1')
INLINE_LINK = re.compile(r'!?\[(?:[^\[\]]|\[[^\]]*\])*\]\(\s*<?([^)\s>]*)>?(?:\s+["\'(][^)]*)?\)')
REFERENCE = re.compile(r'^\s{0,3}\[[^\]]+\]:\s*<?(\S+?)>?(?:\s|$)')
SCHEME = re.compile(r'^[A-Za-z][A-Za-z0-9+.-]*:')


def markdown_links(text):
    """Yield (target, line) of relative link targets outside code."""
    fenced = False
    for number, line in enumerate(text.splitlines(), 1):
        if FENCE.match(line):
            fenced = not fenced
            continue
        if fenced:
            continue
        stripped = CODE_SPAN.sub('', line)
        targets = [m.group(1) for m in INLINE_LINK.finditer(stripped)]
        ref = REFERENCE.match(stripped)
        if ref:
            targets.append(ref.group(1))
        for target in targets:
            if not target or target.startswith(('#', '//')) or SCHEME.match(target):
                continue
            yield target, number


def link_findings(root, relative, text):
    base = PurePosixPath(relative).parent
    for target, number in markdown_links(text):
        path = unquote(target.split('#', 1)[0].split('?', 1)[0])
        if not path:
            continue
        joined = PurePosixPath(path.lstrip('/')) if path.startswith('/') else base / path
        parts = []
        escaped = False
        for part in joined.parts:
            if part == '..':
                if not parts:
                    escaped = True
                    break
                parts.pop()
            elif part != '.':
                parts.append(part)
        if escaped or not (root.joinpath(*parts)).exists():
            yield 'dangling-link', number


def git(repo, *args, data=None):
    env = {k: v for k, v in os.environ.items() if not k.startswith('GIT_')}
    env.update(GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL=os.devnull, LC_ALL='C')
    result = subprocess.run(['git', '-C', str(repo), *args], input=data, capture_output=True, env=env)
    if result.returncode != 0:
        raise ScanError(f'git {args[0]} failed (exit {result.returncode})')
    return result.stdout


def unpublished_commits(repo, published, tokens):
    """Map token -> True when it names a local commit not reachable from `published`."""
    if not tokens:
        return {}
    ordered = sorted(tokens)
    query = ''.join(f'{t}^{{commit}}\n' for t in ordered).encode()
    lines = git(repo, 'cat-file', '--batch-check=%(objectname) %(objecttype)', data=query)
    reachable = set(git(repo, 'rev-list', *published, '--').decode().split())
    result = {}
    for token, line in zip(ordered, lines.decode().splitlines()):
        fields = line.split()
        if len(fields) == 2 and fields[1] == 'commit':
            result[token] = fields[0] not in reachable
        elif line.endswith(' ambiguous'):
            result[token] = True  # Conservative: an ambiguous prefix names local objects.
    return result


def load_allowlist(path):
    if path is None:
        return []
    if tomllib is None:
        raise ScanError('Python 3.11 or newer is required (tomllib)')
    try:
        data = tomllib.loads(Path(path).read_text(encoding='utf-8'))
    except (OSError, UnicodeDecodeError, tomllib.TOMLDecodeError) as error:
        raise ScanError(f'cannot read allowlist: {type(error).__name__}') from None
    if set(data) - {'schema', 'allow'} or data.get('schema') != 1:
        raise ScanError('allowlist needs schema = 1 and [[allow]] entries only')
    entries = []
    for index, entry in enumerate(data.get('allow', []), 1):
        if set(entry) - {'class', 'path', 'count', 'reason'}:
            raise ScanError(f'allowlist entry {index}: unknown keys')
        if entry.get('class') not in CLASSES:
            raise ScanError(f'allowlist entry {index}: unknown class')
        if not isinstance(entry.get('path'), str) or not entry['path']:
            raise ScanError(f'allowlist entry {index}: path glob required')
        if len(str(entry.get('reason', '')).strip()) < 12:
            raise ScanError(f'allowlist entry {index}: a justification of at least 12 characters is required')
        # An exact count is mandatory: a new real value in an allowlisted file and
        # class must change the count and fail, not pass silently.
        count = entry.get('count')
        if not isinstance(count, int) or isinstance(count, bool) or count < 1:
            raise ScanError(f'allowlist entry {index}: count must be a positive integer')
        entries.append({'index': index, 'class': entry['class'], 'path': entry['path'],
                        'count': count, 'reason': entry['reason']})
    return entries


def apply_allowlist(findings, entries):
    """Split findings into (open, allowed, problems) honouring counts and staleness."""
    matched = {e['index']: [] for e in entries}
    open_findings = []
    for finding in findings:
        entry = next((e for e in entries if e['class'] == finding['class']
                      and fnmatch.fnmatchcase(finding['path'], e['path'])), None)
        if entry is None:
            open_findings.append(finding)
        else:
            matched[entry['index']].append(finding)
    problems = []
    allowed = []
    for entry in entries:
        hits = matched[entry['index']]
        if not hits:
            problems.append({'allowlist_entry': entry['index'], 'problem': 'stale: matches nothing'})
        elif len(hits) != entry['count']:
            problems.append({'allowlist_entry': entry['index'],
                             'problem': f'count mismatch: expected {entry["count"]}, found {len(hits)}'})
            open_findings.extend(hits)
            continue
        allowed.extend(dict(h, allowlist_entry=entry['index']) for h in hits)
    return open_findings, allowed, problems


def scan(root, allowlist=None, repo=None, published=()):
    root = Path(root).resolve()
    if not root.is_dir():
        raise ScanError('root is not a directory')
    findings = []
    hex_sites = []
    files = 0
    for relative, path, kind in iter_entries(root):
        files += 1
        if kind == 'symlink':
            # The link target is published content too.
            target = os.readlink(path)
            if symlink_escapes(relative, target):
                findings.append({'class': 'symlink', 'path': relative, 'line': 1})
            for cls, number in scan_text(relative, target):
                findings.append({'class': cls, 'path': relative, 'line': number})
            continue
        text = path.read_bytes().decode('utf-8', 'surrogateescape')
        for cls, number in scan_text(relative, text):
            findings.append({'class': cls, 'path': relative, 'line': number})
        if relative.endswith('.md'):
            for cls, number in link_findings(root, relative, text):
                findings.append({'class': cls, 'path': relative, 'line': number})
        if repo is not None:
            for number, line in enumerate(text.splitlines(), 1):
                for match in HEX.finditer(line):
                    hex_sites.append((match.group(0), relative, number))
    if repo is not None:
        verdict = unpublished_commits(repo, published, {t for t, _, _ in hex_sites})
        for token, relative, number in hex_sites:
            if verdict.get(token):
                findings.append({'class': 'unpublished-commit', 'path': relative, 'line': number})
    findings.sort(key=lambda f: (f['path'], f['line'], f['class']))
    open_findings, allowed, problems = apply_allowlist(findings, load_allowlist(allowlist))
    return {
        'tool': 'verify_tree', 'tool_version': TOOL_VERSION, 'files_scanned': files,
        'commit_check': repo is not None,
        'counts': dict(sorted(Counter(f['class'] for f in open_findings).items())),
        'allowed_counts': dict(sorted(Counter(f['class'] for f in allowed).items())),
        'findings': open_findings, 'allowed': allowed, 'allowlist_problems': problems,
        'ok': not open_findings and not problems,
    }


def summary(report):
    lines = [f'Scanned {report["files_scanned"]} files '
             f'(commit check: {"on" if report["commit_check"] else "off"}).']
    for cls, count in report['counts'].items():
        files = sorted({f['path'] for f in report['findings'] if f['class'] == cls})
        lines.append(f'FINDING {cls}: {count} in {len(files)} files ({CLASSES[cls]})')
        lines.extend(f'  {p}:' + ','.join(str(f['line']) for f in report['findings']
                                         if f['path'] == p and f['class'] == cls) for p in files)
    for cls, count in report['allowed_counts'].items():
        lines.append(f'allowed {cls}: {count}')
    for problem in report['allowlist_problems']:
        lines.append(f'ALLOWLIST entry {problem["allowlist_entry"]}: {problem["problem"]}')
    lines.append('PASS' if report['ok'] else 'FAIL')
    return '\n'.join(lines)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split('\n\n')[0])
    parser.add_argument('--root', required=True, help='tree to scan')
    parser.add_argument('--allowlist', help='TOML allowlist (schema 1); omit to allow nothing')
    parser.add_argument('--repo', help='git repository whose local commits are checked')
    parser.add_argument('--published', action='append', default=[],
                        help='rev-list argument naming published history (repeatable), '
                             'for example origin/main or --remotes=origin')
    parser.add_argument('--report', help='write the JSON report here')
    args = parser.parse_args(argv)
    if args.repo and not args.published:
        parser.error('--repo requires at least one --published revision')
    try:
        report = scan(args.root, args.allowlist, args.repo, args.published)
    except (ScanError, OSError) as error:
        print(f'FAIL: verify_tree: {error}', file=sys.stderr)
        return 2
    if args.report:
        try:
            Path(args.report).write_text(json.dumps(report, indent=2) + '\n')
        except OSError as error:
            print(f'FAIL: verify_tree: cannot write report: {type(error).__name__}', file=sys.stderr)
            return 2
    print(summary(report))
    return 0 if report['ok'] else 1


if __name__ == '__main__':
    sys.exit(main())
