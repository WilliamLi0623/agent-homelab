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
json_member = rx(r'("(?:\\.|[^"\\])*")\s*:\s*')
auth_keys = {"access_token", "refresh_token", "id_token"}
json_decoder = json.JSONDecoder()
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
# Exact, code-defined public-key destinations are not private identity locations.
public_key_paths = {"/root/.ssh", "/root/.ssh/authorized_keys", "/root/.ssh/known_hosts", "~/.ssh/authorized_keys"}
# Source-defined public certificates, never private identities or their backups.
public_certificate_paths = {"/etc/ssl/certs/ssl-cert-snakeoil.pem", "/etc/pve/pve-root-ca.pem"}
# These exact installer templates contain only injected public keys/backups.
# A variable appearing in an arbitrary private path does not exempt that path.
public_key_templates = {"/root/" + suffix for suffix in (
    ".ssh/.codex-homelab-key-$Stamp",
    ".ssh/authorized_keys.pre-codex-key-__STAMP__",
    ".ssh/authorized_keys.missing-pre-codex-key-__STAMP__",
    "codex-ssh-key-backups-$stamp", "codex-homelab-key-$stamp.pub",
)}
home_path = rx(r"(?:/(?:home|Users|var/lib|var/home|srv|export/home)/[^/\s`\"']+|/root|~)/[^\s`\"',;)\x00]+")
sensitive_path = rx(r"(?:^|/)(?:\.ssh|\.codex-accounts)(?:/|$)|ssh[-_]|[-_]ssh(?:[-_.]|$)|key|secret|token|id_(?:rsa|dsa|ecdsa|ed25519)|\.(?:pem|p12|pfx)(?:[.~_-].*)?$", re.I)
# SSH identity components identify private home material even under custom roots.
absolute_path = rx(r"(?<![\w:/~])/(?:[^\s`\"',;)\x00]+)")
key_identity_path = rx(r"(?:^|/)(?:\.ssh(?:/|$)|id_(?:rsa|dsa|ecdsa|ed25519)(?:[.~_-]|$))|\.(?:pem|p12|pfx)(?:[.~_-].*)?$", re.I)
external_backup = rx(r"\bExternal backup:\s*`(/[^`]+)`", re.I)
windows_home = rx(r'[A-Za-z]:\\{1,2}Users\\{1,2}([^\\<"`\' ]+)')
windows_path = rx(r'''[A-Za-z]:\\{1,2}Users\\{1,2}[^\s`"']+''')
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
    # Decode both JSON member names and values, including embedded examples and
    # duplicate keys. Source-escaped JSON gets a second, bounded textual scan.
    for auth_text in (text, text.replace('\\"', '"')):
        for match in json_member.finditer(auth_text):
            try:
                key = json.loads(match[1])
            except ValueError:
                continue  # Non-JSON source string, not a decoded member name.
            if key.lower() not in auth_keys:
                continue
            try:
                value, _ = json_decoder.raw_decode(auth_text, match.end())
            except ValueError:
                if not auth_text[match.end():].startswith('"'):
                    continue  # A source expression is not a JSON literal.
                value = None  # Malformed/non-string credentials fail closed.
            if not isinstance(value, str) or not placeholder(value):
                number = lines[auth_text.count("\n", 0, match.start())][0]
                report(path, number, "OAuth/auth JSON value")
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
        for match in list(home_path.finditer(line)) + [m for m in absolute_path.finditer(line) if key_identity_path.search(m[0])]:
            value = match[0]
            if value.startswith(("/home/<user>/", "/Users/<user>/")) or value in public_key_paths or value in public_certificate_paths or (path == "deploy/proxmox/Inject-AuthorizedKey.ps1" and value in public_key_templates):
                continue
            if sensitive_path.search(value):
                report(path, number, "private home key or credential path")
        for match in windows_path.finditer(line):
            value = re.sub(r"\\+", "/", match[0])
            if "/Users/<user>/" not in value and sensitive_path.search(value):
                report(path, number, "private home key or credential path")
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
