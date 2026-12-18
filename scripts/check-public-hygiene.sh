#!/usr/bin/env bash
# Partial public-tree guard; complements manual review and gitleaks, not a proof
# that arbitrary secrets or private topology are absent. Requires Git and Python 3.
# Every tracked file is read with git grep -a (including NUL-containing data).
# Lock/checksum files get narrow credential checks, avoiding version/hash matches.
# No content is printed, including on read/parse errors; findings are file:line.
# --cached reads only the staged snapshot. No working-tree allowlist is consulted.
#
# Fixture policy: only private IP literals in *_test.go may be exempted, on the
# same line as: // hygiene:allow-synthetic: <reason of at least 8 characters>
# This must be a real Go line comment, outside string/rune/block-comment data.
# The reason must explain the synthetic fixture. It exempts no other category.
# BOM-marked UTF-16/32 is rejected; convert it to UTF-8 before scanning.
# Documentation email placeholders use example.invalid/com/org/net; noreply uses
# the exact GitHub/Anthropic forms below. URL placeholders also include reserved
# .example/.invalid/.test names, localhost, pve-node, host and example. Public
# upstream authorities are explicitly enumerated, never trusted by substring.
# Auth placeholders: empty, <name>, ${ENV_NAME}, $ENV_NAME or env:ENV_NAME only.
# Home placeholders: /home/<user>/... or /Users/<user>/...; concrete nested SSH,
# private-key and credential-profile paths must use an environment variable.
# Regression tests: scripts/test-check-scripts.sh.
set -u
cd "$(git rev-parse --show-toplevel 2>/dev/null)" || exit 2
case "${1:-}" in
  --cached|"") ;;
  *) echo "usage: $0 [--cached]"; exit 2 ;;
esac
python3 - "${1:-}" <<'PY'
import ipaddress
import json
import re
import subprocess
import sys
from bisect import bisect_right
from urllib.parse import unquote, urlsplit


def error():
    print("FAIL: cannot read or scan tracked files")
    sys.exit(2)


def rx(pattern, flags=0):
    return re.compile(pattern, flags)


# Keep raw bytes out of Bash variables; -z separates even unusual file names.
# stderr can contain arbitrary file data, so report only a fixed error message.
try:
    cmd = ["git", "grep", "--no-color", "--no-textconv", "-a", "-n", "-z"]
    if sys.argv[1] == "--cached":
        cmd.append("--cached")
    result = subprocess.run(cmd + ["-e", "", "--", "."], capture_output=True)
    if result.returncode not in (0, 1):
        error()
    files = {}
    pos = 0
    while pos < len(result.stdout):
        end = result.stdout.index(b"\0", pos)
        path = result.stdout[pos:end].decode("utf-8", "surrogateescape")
        pos = end + 1
        end = result.stdout.index(b"\0", pos)
        number = int(result.stdout[pos:end])
        pos = end + 1
        end = result.stdout.index(b"\n", pos)
        line = result.stdout[pos:end].decode("utf-8", "surrogateescape")
        files.setdefault(path, []).append((number, line))
        pos = end + 1
except (OSError, ValueError):
    error()

# Exact sites reviewed with this checker. Hard cap: sixteen
# entries; adding a site requires editing/reviewing this data and its tests.
# Compare only (finding category, repository-relative path, stripped physical
# line), never shell words, substrings, patterns or fixed line numbers. Split
# literals keep the allowlist's source from itself triggering the heuristics.
exact_site_limit = 16
exact_sites = (
    # Exact Go expressions, not deployment hosts: noreply-domain validation and
    # Unix stat device identity. Keep these narrow and reviewed with the code.
    ('non-example hostname', 'cmd/controller/execution_runtime.go',
     'return err == nil && address.Address == worker.AuthorEmail && strings.HasSuffix(worker.AuthorEmail, "@users.noreply.' 'github.com")'),
    ('non-example hostname', 'internal/workercontrol/key_linux.go',
     'return a.' 'Dev == b.' 'Dev && a.Ino == b.Ino && a.Mode == b.Mode && a.Uid == b.Uid && a.Gid == b.Gid && a.Nlink == b.Nlink && a.Size == b.Size && a.Mtim == b.Mtim && a.Ctim == b.Ctim'),
    ('private home key or credential path', 'deploy/proxmox/Inject-AuthorizedKey.ps1',
     'backup=/root/' '.ssh/authorized_keys.pre-codex-key-$stamp'),
    ('private home key or credential path', 'deploy/proxmox/Inject-AuthorizedKey.ps1',
     'missing=/root/' '.ssh/authorized_keys.missing-pre-codex-key-$stamp'),
    ('private home key or credential path', 'tests/proxmox/Test-InjectAuthorizedKey.ps1',
     'chown() { [ "$#" -eq 2 ] && [ "$2" = "$WP5_CASE/guest/home/' '.ssh/authorized_keys" ]; }'),
    ('private home key or credential path', 'tests/proxmox/Test-InjectAuthorizedKey.ps1',
     'chmod() { [ "$#" -eq 2 ] && [ "$1" = 600 ] && [ "$2" = "$WP5_CASE/guest/home/' '.ssh/authorized_keys" ]; }'),
    ('private home key or credential path', 'tests/proxmox/Test-InjectAuthorizedKey.ps1',
     '''[ "$#" -eq 3 ] && [ "$1" = -c ] && [ "$2" = '%a' ] && [ "$3" = "$WP5_CASE/guest/home/'''
     '.ssh/authorized_keys" ] || return 95'),
    ('private home key or credential path', 'tests/proxmox/Test-InjectAuthorizedKey.ps1',
     "Set-Content -LiteralPath (Join-Path $root 'guest/home/" ".ssh/authorized_keys') -Value 'existing-synthetic-key'"),
    ('private home key or credential path', 'tests/proxmox/Test-InjectAuthorizedKey.ps1',
     "Assert ((Get-Content -LiteralPath (Join-Path $Case.Root 'guest/home/"
     ".ssh/authorized_keys') -Raw).Trim() -eq 'existing-synthetic-key') 'guest key unchanged on refusal'"),
    ('private home key or credential path', 'tests/proxmox/Test-InjectAuthorizedKey.ps1',
     "$keys = @(Get-Content -LiteralPath (Join-Path $case.Root 'guest/home/" ".ssh/authorized_keys'))"),
    ('non-example URL authority', 'artifacts/manifest.schema.json',
     '"$schema": "https://' 'json-schema.' 'org/draft/2020-12/schema",'),
    ('non-example hostname', 'internal/responsesbridge/handler_test.go',
     'testBridgeCredentialsNeverReachLogsOrResponses(t, fixture.' 'local, fixture.provider)'),
)
if (len(exact_sites) > exact_site_limit
        or len(set(exact_sites)) != len(exact_sites)):
    error()

# Require exactly one occurrence in the selected snapshot. Duplicate text in the
# same file exempts neither occurrence. Missing/stale sites grant no exception;
# the regression suite additionally requires every entry to remain live.
exact_locations = set()
for category, path, expected in exact_sites:
    matches = [number for number, line in files.get(path, []) if line.strip() == expected]
    if len(matches) == 1:
        exact_locations.add((category, path, matches[0]))

findings = set()


def report(path, number, category):
    if (category, path, number) in exact_locations:
        return
    findings.add((path, number, category))


def placeholder(value):
    return not value or bool(re.fullmatch(
        r"<[A-Za-z][A-Za-z0-9_-]*>|\$\{[A-Z][A-Z0-9_]*\}|\$[A-Z][A-Z0-9_]*|env:[A-Z][A-Z0-9_]*", value))


credential_patterns = {
    "private key block": rx(r"-----BEGIN [A-Z ]*PRIVATE KEY-----"),
    "credential-shaped token": rx(r"\bghp_[A-Za-z0-9]{30,}|\bgithub_pat_[A-Za-z0-9_]{30,}|\bsk-[A-Za-z0-9_-]{20,}|\bAKIA[0-9A-Z]{16}\b|\bxox[abp]-[A-Za-z0-9-]{10,}"),
    "Proxmox API token": rx(r"\b[A-Za-z0-9._-]+@[A-Za-z0-9._-]+![A-Za-z0-9._-]+=([^\s\"'`,;\x00]+)"),
}
# Interpreted Go/JSON strings cannot cross physical newlines. Comments and raw
# literals are separate lexical regions, not surrounding double-quoted tokens.
auth_boundary = rx(r'''\\[^\r\n]|//|/\*|(?<!\S)\#|["'`]''')
auth_interpreted = rx(r'"(?:\\[^\r\n]|[^"\\\r\n])*"')
auth_single = rx(r"'(?:\\[^\r\n]|''|[^'\\\r\n])*'")
auth_invalid_suffix = rx(r'''[\w{"'`\\]''')
member_colon = rx(r'\s*:\s*')
auth_keys = {"access_token", "refresh_token", "id_token"}
json_decoder = json.JSONDecoder()
max_auth_depth = 8
max_auth_string = 1024 * 1024
max_auth_decoded = 8 * max_auth_string
email = rx(r"[A-Za-z0-9._%+\[\]-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}")
allowed_email = rx(r"(?:[A-Za-z0-9._%+-]+@example\.(?:invalid|com|org|net)|(?:[0-9]+\+)?[A-Za-z0-9._-]+(?:\[bot\])?@users\.noreply\.github\.com|noreply@(?:github|anthropic)\.com)", re.I)
ipv4 = rx(r"(?<![0-9.])(?:[0-9]{1,3}\.){3}[0-9]{1,3}(?![0-9]|\.[0-9])")
private_networks = tuple(ipaddress.ip_network(n) for n in (
    "10" + ".0.0.0/8", "172" + ".16.0.0/12", "192" + ".168.0.0/16", "100" + ".64.0.0/10"))
ula = rx(r"\b[fF][cCdD][0-9a-fA-F]{2}:[0-9a-fA-F]{0,4}:")
marker = rx(r"//\s*hygiene:allow-synthetic:\s*(\S[^\r\n]{6,}\S)\s*$")
# Go's lexical quoting rules suffice here; no Go toolchain or valid AST needed.
# Consume unterminated literals/comments through EOF rather than trusting data.
go_quoted_or_comment = rx(r'''//[^\n]*|/\*.*?(?:\*/|\Z)|"(?:\\.|[^"\\])*(?:"|\Z)|'(?:\\.|[^'\\])*(?:'|\Z)|`[^`]*(?:`|\Z)''', re.S)
# Exact, code-defined public-key destinations, not a filename classification.
public_key_paths = {"/root/.ssh", "/root/.ssh/authorized_keys", "/root/.ssh/known_hosts", "~/.ssh/authorized_keys"}
# Source-defined public certificates, never private identities or their backups.
public_certificate_paths = {"/etc/ssl/certs/ssl-cert-snakeoil.pem", "/etc/pve/pve-root-ca.pem"}
# Standard OS guest artifact referenced by the fixed archive/removal protocol,
# not a deployment host key location. No backup, alternate root or case alias.
guest_artifact_paths = {"/etc/ssl/private/ssl-cert-snakeoil.key"}
# These exact installer templates contain only injected public keys/backups.
# A variable appearing in an arbitrary private path does not exempt that path.
public_key_templates = {"/root/" + suffix for suffix in (
    ".ssh/.codex-homelab-key-$Stamp",
    ".ssh/authorized_keys.pre-codex-key-__STAMP__",
    ".ssh/authorized_keys.missing-pre-codex-key-__STAMP__",
    "codex-ssh-key-backups-$stamp", "codex-homelab-key-$stamp.pub",
)}
# Home names may contain spaces. Preserve them so the final Unix classifier
# recognizes complete candidates from both quoted and bare path extraction.
home_path = rx(r"(?:/(?:home|(?i:Users)|var/lib|var/home|srv|export/home)/(?:[^/\s`\"']| )+|/root|~)/[^\s`\"',;)\x00]+")
home_placeholder = rx(r"(?:/home|/(?i:Users))/<user>/")
# Credential/profile files remain sensitive regardless of their tool directory.
# Match complete leaf names (and retained backups), not arbitrary "auth" prose
# or ordinary source/config files. This adds no content or lexical exemptions.
credential_profile_file = r"\.?(?:auth|credentials?|profiles?)\.(?:json5?|toml|ya?ml|ini|conf)"
sensitive_path = rx(r"(?:^|/)" + credential_profile_file + r"(?:[.~_-][^/]*)?(?:/|$)|(?:^|/)(?:\.ssh|\.codex-accounts)(?:[/.~_-]|$)|ssh[-_]|[-_]ssh(?:[-_.]|$)|key|secret|token|id_(?:rsa|dsa|ecdsa|ed25519)|\.(?:pem|p12|pfx)(?:[.~_-].*)?$", re.I)
# SSH identity components identify private home material even under custom roots.
absolute_path = rx(r"(?<![\w:./~])/(?:[^\s`\"',;)\x00]+)")
key_identity_path = rx(r"(?:^|/)(?:\.ssh(?:[/.~_-]|$)|id_(?:rsa|dsa|ecdsa|ed25519)(?:[.~_-]|$))|\.(?:key|pem|p12|pfx)(?:[.~_-].*)?$", re.I)
external_backup = rx(r"\bExternal backup:\s*`(/[^`]+)`", re.I)
windows_home = rx(r'''[A-Za-z]:[\\/]+Users[\\/]+([^\\/<"`'\s]+)''', re.I)
# Drive-qualified and UNC paths include service profiles and custom roots. Both
# slash styles (including source-doubled backslashes) normalize before matching.
# Do not interpret the authority separators in a URL as the start of a UNC path.
windows_path = rx(r'''(?<!\w)(?:[A-Za-z]:[\\/]+|(?<![:/\\])[\\/]{2,})[^\s`"',;)\x00]+''', re.I)
windows_placeholder = rx(r'[A-Za-z]:/Users/<user>/', re.I)
# Quoted paths are whole spans, including spaces and source-escaped quotes.
quoted_path = rx(r'''"(?:\\.|[^"\\])*"|'(?:\\.|''|[^'\\])*'|`(?:\\.|[^`\\])*`''')
path_root = rx(r'''(?<!\w)(?:[A-Za-z]:[\\/]+|(?<![:/\\])[\\/]{2,})|(?<![\w:./~>\\])(?:/|~/)''')
path_end = rx(r'''[\r\n`"',;)\x00]''')
# Unquoted whitespace is ambiguous. Look for a sensitive leaf after each root,
# rather than truncating at the first space or classifying trailing prose as a
# credential directory. Keep each root independent of preceding placeholders.
private_leaf = rx(r'''[/\\](?:\.ssh|\.codex-accounts|''' + credential_profile_file + r'''|id_(?:rsa|dsa|ecdsa|ed25519)|[^/\\\r\n`"',;)\x00]*\.(?:key|pem|p12|pfx))(?:[.~_-][^\s/\\`"',;)\x00]*)?(?:[/\\][^\s`"',;)\x00]+)?(?=$|[\s/\\`"',;)\x00])''', re.I)
url = rx(r"\b(?:https?|wss?|ssh|ftp)://([^\s<>\"'`\\]+)", re.I)
public_hosts = {
    "github.com", "api.github.com", "docs.github.com", "raw.githubusercontent.com",
    "api.openai.com", "auth.openai.com", "help.openai.com", "developers.openai.com",
    "learn.chatgpt.com", "pve.proxmox.com", "forum.proxmox.com", "lore.proxmox.com",
    "lists.proxmox.com", "proxmox.com", "registry.npmjs.org", "www.apache.org",
    "golang.org", "modernc.org", "rsc.io", "k8s.io", "kubernetes.io", "kueue.x-k8s.io",
    "rbac.authorization.k8s.io", "node.kubernetes.io", "batch.kubernetes.io",
    "wrangler.cattle.io",
    # Public K3s documentation and exact Kubernetes API/label identifiers.
    "docs.k3s.io", "addons.k3s.cattle.io", "helmcharts.helm.cattle.io",
    "node-role.kubernetes.io", "node.k8s.io", "storage.k8s.io", "apiregistration.k8s.io",
}
# Bare DNS names: common public suffixes and private DNS suffixes. Arbitrary
# suffixes in URLs/configuration are caught separately. This remains a heuristic.
dns = rx(r"\b(?:[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?\.)+(?:com|net|org|io|ai|dev|cloud|app|internal|local|lan|corp|home)\b(?![A-Za-z0-9.-])", re.I)
# Literal config settings; Go Host fields often contain runtime expressions.
host_setting = rx(r'''(?:^|[{,])\s*["']?(?:hostname|host|provider_host)["']?\s*[:=]\s*["']?([A-Za-z0-9][A-Za-z0-9._-]*)(?=["']|\s*(?:$|[,}#]))''', re.I)
tunnel_keys = {"tunnel_id", "tunnel-id", "tunnel"}


def decode_auth_string(token, go_source=False):
    try:
        return json.loads(token)
    except ValueError:
        if not go_source:
            raise
    # Go interpreted source literals additionally support octal, byte, long
    # Unicode, bell and vertical-tab escapes. Decode bytes before UTF-8, never
    # apply unicode_escape to already decoded JSON member names or values.
    result = bytearray()
    simple = {'a': 7, 'b': 8, 'f': 12, 'n': 10, 'r': 13, 't': 9, 'v': 11,
              '\\': 92, '"': 34}
    pos = 1
    while pos < len(token) - 1:
        char = token[pos]
        pos += 1
        if char != '\\':
            if ord(char) < 32 or char == '"':
                raise ValueError()
            result.extend(char.encode('utf-8'))
            continue
        char = token[pos]
        pos += 1
        if char in simple:
            result.append(simple[char])
            continue
        if char in '01234567':
            pos -= 1
            width, base, pattern = 3, 8, r'[0-7]{3}'
        elif char in 'xuU':
            width = {'x': 2, 'u': 4, 'U': 8}[char]
            base, pattern = 16, r'[0-9a-fA-F]{%d}' % width
        else:
            raise ValueError()
        digits = token[pos:pos + width]
        if not re.fullmatch(pattern, digits):
            raise ValueError()
        code = int(digits, base)
        pos += width
        if char in 'uU':
            result.extend(chr(code).encode('utf-8'))
        else:
            result.append(code)
    return result.decode('utf-8', 'surrogateescape')


def auth_regions(source, context):
    """Yield disjoint literal/comment spans; unclosed quotes recover at a newline.

    Contents of comments and raw literals are inspected separately, never exempted.
    Escaped quotes outside strings remain fragment data for the legacy examples.
    """
    pos = 0
    while match := auth_boundary.search(source, pos):
        start, pos = match.span()
        token = match[0]
        if token.startswith('\\'):
            continue
        if (context == 'go' and token == '//') or (context == 'yaml' and token == '#'):
            end = source.find('\n', pos)
            pos = len(source) if end < 0 else end
            yield 'contents', start, pos, match.end(), pos
        elif context == 'go' and token == '/*':
            end = source.find('*/', pos)
            pos = len(source) if end < 0 else end + 2
            yield 'contents', start, pos, match.end(), len(source) if end < 0 else end
        elif token == '`' and context != 'json':
            end = source.find('`', pos)
            pos = len(source) if end < 0 else end + 1
            yield 'contents', start, pos, match.end(), len(source) if end < 0 else end
        elif token == '"' or (token == "'" and context != 'json'):
            literal = (auth_interpreted if token == '"' else auth_single).match(source, start)
            if literal:
                if token == '"' and auth_invalid_suffix.match(source, literal.end()):
                    # In malformed surrounding text the apparent closing quote
                    # may actually open the next valid literal/member. A string
                    # directly followed by a name, object or quote is not a
                    # valid Go/JSON token boundary; reconsider that last quote.
                    pos = literal.end() - 1
                    continue
                pos = literal.end()
                kind = 'string' if token == '"' else 'contents'
                yield kind, start, pos, start + 1, pos - 1


def check_auth(path, text, lines):
    starts = [0] + [m.end() for m in re.finditer('\n', text)]
    remaining = max_auth_decoded

    def scan(source, depth=0, origin=None, offset=0, context='json'):
        def location(pos):
            return origin if origin is not None else lines[bisect_right(starts, offset + pos) - 1][0]

        def decode(token, number):
            nonlocal remaining
            if len(token) - 2 > max_auth_string:
                report(path, number, 'auth string size limit exceeded')
                return None
            if remaining < 0:
                report(path, number, 'auth decoding size limit exceeded')
                return None
            try:
                value = decode_auth_string(token, context == 'go')
            except (ValueError, UnicodeError):
                return None
            remaining -= len(value)
            if remaining < 0:
                report(path, number, 'auth decoding size limit exceeded')
                return None
            return value

        def embedded(value, number):
            if value is None or '"' not in value:
                return
            if depth >= max_auth_depth:
                report(path, number, 'auth decoding depth limit exceeded')
                return
            # Valid JSON/Go interpreted strings have no physical newlines.
            # Newlines produced by escapes still belong to the enclosing line.
            scan(value, depth + 1, number)

        def fragment(start, end):
            # Retain support for unquoted source-escaped examples, but decode
            # them as string contents, not by deleting selected backslashes.
            # Complete string tokens never enter this path (literal \\u stays
            # literal when it is the actual decoded member name).
            for line in source[start:end].splitlines(keepends=True):
                if '\\"' in line:
                    number = location(start)
                    embedded(decode('"' + line.rstrip('\r\n') + '"', number), number)
                start += len(line)

        end = 0
        for kind, start, stop, content_start, content_end in auth_regions(source, context):
            fragment(end, start)
            end = stop
            if kind == 'contents':
                # No decoding layer is consumed by raw text. Its newlines keep
                # their physical locations, unlike newlines decoded from escapes.
                scan(source[content_start:content_end], depth, origin,
                     offset + content_start)
                continue
            number = location(start)
            value = decode(source[start:stop], number)
            if value is None:
                continue
            colon = member_colon.match(source, stop)
            if colon:
                if value.lower() not in auth_keys:
                    continue
                try:
                    credential, _ = json_decoder.raw_decode(source, colon.end())
                except RecursionError:
                    credential = None
                except ValueError:
                    if not source[colon.end():].startswith('"'):
                        continue  # Source expressions are not JSON literals.
                    credential = None  # Malformed string credentials fail closed.
                if not isinstance(credential, str) or not placeholder(credential):
                    report(path, number, 'OAuth/auth JSON value')
            else:
                embedded(value, number)
        fragment(end, len(source))

    context = 'go' if path.endswith('.go') else 'yaml' if path.endswith(('.yaml', '.yml')) else 'text'
    scan(text, context=context)


def private_address(host):
    try:
        addr = ipaddress.ip_address(host.rstrip("."))
        return any(addr in n for n in private_networks) or addr in ipaddress.ip_network("fc" + "00::/7")
    except ValueError:
        return False


def allowed_host(host):
    host = host.rstrip(".").lower()
    if host in public_hosts or host in {"localhost", "pve-node", "host", "example"}:
        return True
    if host in {"example.com", "example.org", "example.net"} or host.endswith((".example.com", ".example.org", ".example.net", ".invalid", ".example", ".test")):
        return True
    try:
        addr = ipaddress.ip_address(host)
        return addr.is_loopback or addr.is_unspecified or addr in ipaddress.ip_network("192.0.2.0/24")
    except ValueError:
        return False


def key_path_candidates(line):
    """Inspect raw and quoted path spellings without evaluating source words."""
    windows_matches = list(windows_path.finditer(line))
    for match in windows_matches:
        yield match[0], True
    for match in list(home_path.finditer(line)) + list(absolute_path.finditer(line)):
        if not any(w.start() <= match.start() < w.end() for w in windows_matches):
            yield match[0], False

    for match in quoted_path.finditer(line):
        value = re.sub(r'''\\(["'`])''', r'\1', match[0][1:-1]).strip()
        roots = list(path_root.finditer(value))
        if roots and roots[0].start() == 0:
            for i, root in enumerate(roots):
                end = roots[i + 1].start() if i + 1 < len(roots) else len(value)
                candidate = value[root.start():end].rstrip()
                yield candidate, bool(windows_path.match(candidate))

    roots = list(path_root.finditer(line))
    for i, root in enumerate(roots):
        limit = roots[i + 1].start() if i + 1 < len(roots) else len(line)
        end = path_end.search(line, root.end(), limit)
        value = line[root.start():end.start() if end else limit].rstrip()
        # Each root ends before the next one: neither a documentation path nor
        # a public file can lend its exception to a later concrete key path.
        for leaf in private_leaf.finditer(value):
            yield value[:leaf.end()], bool(windows_path.match(value))


# Tunnel examples deliberately accept only simple YAML mappings/sequences and
# flow collections (including JSON). Unsupported YAML is rejected, never skipped:
# explicit/multiline keys, tags, anchors/aliases/merges and block scalars need
# rewriting as simple examples. A small grammar keeps Python's stdlib sufficient.
yaml_string = r'''"(?:\\.|[^"\\])*"|'(?:''|[^'])*' '''.strip()
yaml_comment = rx(yaml_string + r"|(?<!\S)#[^\n]*")
yaml_entry = rx(r"(" + yaml_string + r"|[A-Za-z_][A-Za-z0-9_-]*)\s*:\s*(.*)")
flow_token = rx(yaml_string + r"|[{}\[\]:,]|[^\s{}\[\]:,\"']+")
plain_scalar = rx(r"[A-Za-z0-9_<>./$-]+")


def yaml_scalar(token):
    if token.startswith('"'):
        return json.loads(token)
    if token.startswith("'"):
        return token[1:-1].replace("''", "'")
    if not plain_scalar.fullmatch(token):
        raise ValueError()
    return token


def check_tunnel_example(path, lines):
    def check(key, value, number):
        if key.lower() in tunnel_keys and value != "<tunnel-id>":
            report(path, number, "tunnel example requires <tunnel-id>")

    def flow(source, number):
        tokens = []
        end = 0
        for match in flow_token.finditer(source):
            if source[end:match.start()].strip():
                raise ValueError()
            tokens.append(match[0])
            end = match.end()
        if source[end:].strip():
            raise ValueError()
        pos = 0

        def value():
            nonlocal pos
            if pos >= len(tokens):
                raise ValueError()
            token = tokens[pos]
            pos += 1
            if token not in ("{", "["):
                return yaml_scalar(token)
            close = "}" if token == "{" else "]"
            if pos < len(tokens) and tokens[pos] == close:
                pos += 1
                return None
            while pos < len(tokens):
                if token == "{":
                    key = yaml_scalar(tokens[pos])
                    pos += 1
                    if pos >= len(tokens) or tokens[pos] != ":":
                        raise ValueError()
                    pos += 1
                    check(key, value(), number)  # Inspect every duplicate key.
                else:
                    value()
                if pos < len(tokens) and tokens[pos] == close:
                    pos += 1
                    return None
                if pos >= len(tokens) or tokens[pos] != ",":
                    raise ValueError()
                pos += 1
            raise ValueError()

        parsed = value()
        if pos != len(tokens):
            raise ValueError()
        return parsed

    cleaned = [(n, yaml_comment.sub(lambda m: "" if m[0].startswith("#") else m[0], line).strip())
               for n, line in lines]
    source = "\n".join(line for _, line in cleaned).strip()
    if source.startswith(("{", "[")):
        try:
            flow(source, lines[0][0])
        except (ValueError, RecursionError):
            report(path, lines[0][0], "unsupported tunnel example syntax")
        return
    for number, line in cleaned:
        if not line or line in ("---", "..."):
            continue
        try:
            if line.startswith("- "):
                line = line[2:].lstrip()
            entry = yaml_entry.fullmatch(line)
            if not entry:
                raise ValueError()
            key = yaml_scalar(entry[1])
            check(key, flow(entry[2], number) if entry[2] else None, number)
        except (ValueError, RecursionError):
            report(path, number, "unsupported tunnel example syntax")


for path, lines in files.items():
    narrow = bool(re.search(r"(?:^|/)(?:go\.sum|[^/]*lock(?:\.json|\.yaml)?|[^/]*checksums?(?:\.[^/]*)?|(?:SHA\d+|MD5)SUMS)$", path, re.I))
    # Reconstruct text to catch multiline auth JSON, preserving original lines.
    text = "\n".join(line for _, line in lines)
    if text.startswith(("\udcff\udcfe", "\udcfe\udcff", "\x00\x00\udcfe\udcff")):
        report(path, lines[0][0], "unsupported UTF-16/32 encoding; use UTF-8")
    check_auth(path, text, lines)
    fixture_lines = set()
    if path.endswith("_test.go"):
        number, end = 1, 0
        for match in go_quoted_or_comment.finditer(text):
            number += text.count("\n", end, match.start())
            if match[0].startswith("//") and marker.fullmatch(match[0]):
                fixture_lines.add(number)
            number += match[0].count("\n")
            end = match.end()
    if path.startswith("deploy/tunnel-client/"):
        check_tunnel_example(path, lines)
    for number, line in lines:
        for category, pattern in credential_patterns.items():
            for match in pattern.finditer(line):
                if category != "Proxmox API token" or not placeholder(match[1]):
                    report(path, number, category)
        if narrow:
            continue
        for value, windows in key_path_candidates(line):
            if windows:
                value = re.sub(r"[\\/]+", "/", value)
                if not windows_placeholder.match(value) and sensitive_path.search(value):
                    report(path, number, "private home key or credential path")
                continue
            if home_placeholder.match(value) or value in public_key_paths or value in public_certificate_paths or value in guest_artifact_paths or (path == "deploy/proxmox/Inject-AuthorizedKey.ps1" and value in public_key_templates):
                continue
            if (home_path.match(value) or key_identity_path.search(value)) and sensitive_path.search(value):
                report(path, number, "private home key or credential path")
        fixture = number in fixture_lines
        if not fixture:
            for match in ipv4.finditer(line):
                try:
                    if any(ipaddress.ip_address(match[0]) in n for n in private_networks):
                        report(path, number, "private IPv4 address")
                except ValueError:
                    pass
            if ula.search(line):
                report(path, number, "IPv6 unique local address")
        for match in external_backup.finditer(line):
            if not match[1].startswith(("/home/<user>/", "/Users/<user>/")):
                report(path, number, "sensitive backup location")
        for match in windows_home.finditer(line):
            if not (path.endswith("_test.go") and match[1].lower() in {"test", "user", "public", "default"}):
                report(path, number, "Windows user profile path")
        # Preserve emails inside URL userinfo, while separating transport syntax.
        email_line = re.sub(r"\bgit@github\.com:(?=[A-Za-z0-9_.-]+/)", "", line)
        email_line = url.sub(lambda m: m[1].rsplit("@", 1)[0] + " " + m[1].rsplit("@", 1)[1]
                             if "@" in m[1].split("/", 1)[0] else m[0], email_line)
        for match in email.finditer(email_line):
            if not allowed_email.fullmatch(match[0]):
                report(path, number, "account email address")
        for match in url.finditer(line):
            authority = match[1].split("/", 1)[0]
            # Explicit environment-variable names, not arbitrary uppercase hosts.
            if re.fullmatch(r"[A-Z][A-Z0-9]*_[A-Z0-9_]+(?::[0-9]+)?", authority):
                continue
            try:
                host = urlsplit(unquote(match[0])).hostname
                if host:
                    host = host.rstrip(".")
            except ValueError:
                host = None
            if host and private_address(host):
                if not fixture:
                    report(path, number, "private URL address")
            elif host and "%" not in host and not allowed_host(host):
                report(path, number, "non-example URL authority")
        for match in dns.finditer(url.sub("", email.sub("", line))):
            if not allowed_host(match[0]):
                report(path, number, "non-example hostname")
        config_text = path.endswith((".md", ".json", ".yaml", ".yml", ".toml", ".ini", ".env", ".conf", ".txt"))
        for match in host_setting.finditer(line if config_text else ""):
            value = match[1]
            if not allowed_host(value) and not re.fullmatch(r"[A-Z][A-Z0-9]*_[A-Z0-9_]+", value):
                report(path, number, "non-example hostname setting")
        if not path.startswith("deploy/tunnel-client/") and re.search(r"[Tt]unnel[^|]{0,80}[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}", line):
            report(path, number, "tunnel identifier")

for path, number, category in sorted(findings):
    # Escape filename control characters so they cannot forge CI log lines.
    safe_path = path.encode("unicode_escape").decode("ascii")
    print(f"FAIL: {category}\n  {safe_path}:{number}")
if findings:
    sys.exit(1)
print("public hygiene: OK")
PY
