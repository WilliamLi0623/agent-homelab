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
from bisect import bisect_left, bisect_right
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

findings = set()


def report(path, number, category):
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
# Exact, code-defined public-key directory, not a private identity location.
public_key_paths = {"/root/.ssh"}
# Public SSH leaf names, with at most one documented backup suffix. Full-match
# after separator normalization; neither a substring nor a directory exemption.
public_ssh_filename = r"(?:authorized_keys2?|known_hosts)(?:~|\.(?:bak|old|orig|save|[0-9]{8}(?:T[0-9]{6}Z)?|(?:pre|missing)-[A-Za-z0-9_$-]+))?"
public_ssh_name = rx(r"authorized_keys2?|known_hosts", re.I | re.ASCII)
# Source-defined public certificates, never private identities or their backups.
public_certificate_paths = {"/etc/ssl/certs/ssl-cert-snakeoil.pem", "/etc/pve/pve-root-ca.pem"}
# Standard OS guest artifact referenced by the fixed archive/removal protocol,
# not a deployment host key location. No backup, alternate root or case alias.
guest_artifact_paths = {"/etc/ssl/private/ssl-cert-snakeoil.key"}
# These exact installer templates contain only injected public keys/backups.
# A variable appearing in an arbitrary private path does not exempt that path.
public_key_templates = {"/root/" + suffix for suffix in (
    ".ssh/.codex-homelab-key-$Stamp",
    "codex-ssh-key-backups-$stamp", "codex-homelab-key-$stamp.pub",
)}
home_path = rx(r"(?:/(?:home|(?i:Users)|var/lib|var/home|srv|export/home)/[^/\s`\"']+|/root|~)/[^\s`\"',;)\x00]+")
home_placeholder = rx(r"(?:/home|/(?i:Users))/<user>/")
sensitive_path = rx(r"(?:^|/)(?:\.ssh|\.codex-accounts)(?:[/.~_-]|$)|ssh[-_]|[-_]ssh(?:[-_.]|$)|key|secret|token|id_(?:rsa|dsa|ecdsa|ed25519)|\.(?:pem|p12|pfx)(?:[.~_-].*)?$", re.I)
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
private_leaf = rx(r'''[/\\](?:\.ssh|\.codex-accounts|id_(?:rsa|dsa|ecdsa|ed25519)|[^/\\\r\n`"',;)\x00]*\.(?:key|pem|p12|pfx))(?:[.~_-][^\s/\\`"',;)\x00]*)?(?:[/\\][^\s`"',;)\x00]+)?(?=$|[\s/\\`"',;)\x00])''', re.I)
url = rx(r"\b(?:https?|wss?|ssh|ftp)://([^\s<>\"'`\\]+)", re.I)
public_hosts = {
    "github.com", "api.github.com", "docs.github.com", "raw.githubusercontent.com",
    "api.openai.com", "auth.openai.com", "help.openai.com", "developers.openai.com",
    "learn.chatgpt.com", "pve.proxmox.com", "forum.proxmox.com", "lore.proxmox.com",
    "lists.proxmox.com", "proxmox.com", "registry.npmjs.org",
    "golang.org", "modernc.org", "rsc.io", "k8s.io", "kubernetes.io", "kueue.x-k8s.io",
    "rbac.authorization.k8s.io", "node.kubernetes.io", "batch.kubernetes.io",
    "wrangler.cattle.io",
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


def raw_key_path_candidates(line):
    """Return path spellings and their source spans, including partial words."""
    windows_matches = list(windows_path.finditer(line))
    for match in windows_matches:
        yield match[0], True, match.start(), match.end()
    for match in list(home_path.finditer(line)) + list(absolute_path.finditer(line)):
        if not any(w.start() <= match.start() < w.end() for w in windows_matches):
            yield match[0], False, match.start(), match.end()

    for match in quoted_path.finditer(line):
        value = re.sub(r'''\\(["'`])''', r'\1', match[0][1:-1]).strip()
        roots = list(path_root.finditer(value))
        if roots and roots[0].start() == 0:
            for i, root in enumerate(roots):
                end = roots[i + 1].start() if i + 1 < len(roots) else len(value)
                candidate = value[root.start():end].rstrip()
                yield candidate, bool(windows_path.match(candidate)), match.start() + 1 + root.start(), match.start() + 1 + end

    roots = list(path_root.finditer(line))
    for i, root in enumerate(roots):
        limit = roots[i + 1].start() if i + 1 < len(roots) else len(line)
        end = path_end.search(line, root.end(), limit)
        value = line[root.start():end.start() if end else limit].rstrip()
        # Each root ends before the next one: neither a documentation path nor
        # a public file can lend its exception to a later concrete key path.
        for leaf in private_leaf.finditer(value):
            yield value[:leaf.end()], bool(windows_path.match(value)), root.start(), root.start() + leaf.end()


def path_words(source, raw_literals):
    """Join literal shell segments without evaluating expansions.

    Keep source offsets and word boundaries so a regex fragment cannot authorize
    an exemption. Backticks remain documentation/Go raw delimiters. Windows
    backslashes remain path separators, including source-doubled separators.
    """
    chars, origins, words = [], [], []
    pos = 0

    def append(char, origin):
        chars.append(char)
        origins.append(origin)

    while pos < len(source):
        if source[pos] == '`' and raw_literals:
            start, cooked_start = pos, len(chars)
            end = source.find('`', pos + 1)
            stop = len(source) if end < 0 else end
            for offset in range(pos + 1, stop):
                append(source[offset], offset)
            pos = stop if end < 0 else stop + 1
            words.append((start, pos, cooked_start, len(chars), end >= 0))
            continue
        if source[pos] in ' \t\n;|&()\x00':
            append(source[pos], pos)
            pos += 1
            continue
        start, cooked_start = pos, len(chars)
        quote, complete, windows = '', True, False
        while pos < len(source):
            char = source[pos]
            if char == '`' and raw_literals and not quote:
                break
            if not quote and char in ' \t\n;|&()\x00':
                break
            if char in '\"\'`' and (not quote or quote == char):
                if char == '`':
                    complete = False  # Shell command substitution is unknown.
                quote = '' if quote else char
                pos += 1
                continue
            if char == '$' and pos + 1 < len(source) and source[pos + 1] in '({\"\'':
                complete = False  # No parameter, command or ANSI-C evaluation.
            if char == '`' and quote == '\"':
                complete = False
            if char == '\\' and quote not in ("'", '`'):
                if pos + 1 == len(source):
                    complete = False
                elif source[pos + 1] == '\n':
                    pos += 2
                    continue
                else:
                    windows = windows or bool(windows_path.search(source[start:pos + 2]))
                    following = source[pos + 1]
                    if (not windows and not quote) or (following in '\"$`' or (following == '\\' and not windows)):
                        append(following, pos)
                        pos += 2
                        continue
            append(char, pos)
            pos += 1
        words.append((start, pos, cooked_start, len(chars), complete and not quote))
    return ''.join(chars), origins, words


def key_path_candidates(source, raw_literals=False):
    """Exempt only a complete public path, never an extracted quote fragment."""
    if '/' not in source and '\\' not in source:
        return
    cooked, origins, words = path_words(source, raw_literals)
    word_starts = [word[0] for word in words]

    def resolved(start, end):
        first = bisect_right(word_starts, start) - 1
        last = bisect_right(word_starts, end - 1) - 1
        if first < 0 or last < first:
            return '', False
        word = words[last]
        if end > word[1] or not all(w[4] for w in words[first:last + 1]):
            return '', False
        begin = bisect_left(origins, start)
        stop = word[3]
        # Existing prose/quoted lists can contain separate absolute paths. A
        # later root is a boundary only after whitespace, never inside a word.
        for root in path_root.finditer(cooked, begin + 1, stop):
            if cooked[root.start() - 1] in ' \t\n':
                stop = root.start()
                while stop > begin and cooked[stop - 1] in ' \t\n':
                    stop -= 1
                break
        return cooked[begin:stop], True

    for value, windows, start, end in raw_key_path_candidates(source):
        whole, complete = resolved(start, end)
        normalized = re.sub(r"[\\/]+", "/", whole) if windows else whole
        if complete and public_ssh_path(normalized, windows):
            yield whole, windows, True, start
        else:
            yield value, windows, False, start
            if public_ssh_name.search(whole):
                yield whole, windows, False, start

    # Joining can also reveal a root split across quotes. Limit this additional
    # inspection to public-name words: other source expressions keep their
    # existing checks. Inspect individual words so punctuation outside a raw
    # documentation/code literal cannot become part of that literal's filename.
    for start, end, begin, stop, complete in words:
        word = cooked[begin:stop]
        if not public_ssh_name.search(word) or word == source[start:end]:
            continue
        for value, windows, offset, limit in raw_key_path_candidates(word):
            whole, determined = resolved(origins[begin + offset], origins[begin + limit - 1] + 1)
            yield whole or value, windows, complete and determined, start


def path_logical_lines(lines):
    """Keep continued words together; the lexer decides whether '\\' escapes LF."""
    pending = []
    for number, line in lines:
        line = line.removesuffix('\r')  # CRLF source transport, not a word break.
        if not pending:
            first = number
        pending.append(line)
        if not line.endswith('\\'):
            yield first, '\n'.join(pending)
            pending = []
    if pending:
        yield first, '\n'.join(pending)


def public_ssh_path(value, windows):
    parent, separator, leaf = value.rpartition("/")
    flags = re.ASCII | (re.I if windows else 0)
    if not separator or not re.fullmatch(public_ssh_filename, leaf, flags):
        return False
    # A public leaf explains .ssh, but cannot excuse private-key or credential
    # components elsewhere in the path. Keep every other sensitive-path check.
    parent = re.sub(r"(?:^|/)\.ssh(?=/|$)", "/", parent, flags=flags)
    return not sensitive_path.search(parent)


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
    for first, line in (() if narrow else path_logical_lines(lines)):
        for value, windows, complete, offset in key_path_candidates(line, path.endswith(('.md', '.go'))):
            number = first + line.count('\n', 0, offset)
            if windows:
                value = re.sub(r"[\\/]+", "/", value)
            if complete and public_ssh_path(value, windows):
                continue
            if windows:
                if not windows_placeholder.match(value) and sensitive_path.search(value):
                    report(path, number, "private home key or credential path")
                continue
            if home_placeholder.match(value) or value in public_key_paths or value in public_certificate_paths or value in guest_artifact_paths or (path == "deploy/proxmox/Inject-AuthorizedKey.ps1" and value in public_key_templates):
                continue
            if (home_path.match(value) or key_identity_path.search(value)) and sensitive_path.search(value):
                report(path, number, "private home key or credential path")
    for number, line in lines:
        for category, pattern in credential_patterns.items():
            for match in pattern.finditer(line):
                if category != "Proxmox API token" or not placeholder(match[1]):
                    report(path, number, category)
        if narrow:
            continue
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
