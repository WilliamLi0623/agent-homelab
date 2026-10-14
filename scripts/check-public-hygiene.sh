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
# The reason must explain the synthetic fixture. It exempts no other category.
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
auth = rx(r'"(?:access_token|refresh_token|id_token)"\s*:\s*("(?:\\.|[^"\\])*")', re.I)
email = rx(r"[A-Za-z0-9._%+\[\]-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}")
allowed_email = rx(r"(?:[A-Za-z0-9._%+-]+@example\.(?:invalid|com|org|net)|(?:[0-9]+\+)?[A-Za-z0-9._-]+(?:\[bot\])?@users\.noreply\.github\.com|noreply@(?:github|anthropic)\.com)", re.I)
ipv4 = rx(r"(?<![0-9.])(?:[0-9]{1,3}\.){3}[0-9]{1,3}(?![0-9]|\.[0-9])")
private_networks = tuple(ipaddress.ip_network(n) for n in (
    "10" + ".0.0.0/8", "172" + ".16.0.0/12", "192" + ".168.0.0/16", "100" + ".64.0.0/10"))
ula = rx(r"\b[fF][cCdD][0-9a-fA-F]{2}:[0-9a-fA-F]{0,4}:")
marker = rx(r"//\s*hygiene:allow-synthetic:\s*(\S[^\r\n]{6,}\S)\s*$")
# Exact, code-defined public-key destinations are not private identity locations.
public_key_paths = {"/root/.ssh", "/root/.ssh/authorized_keys", "/root/.ssh/known_hosts", "~/.ssh/authorized_keys"}
# These exact installer templates contain only injected public keys/backups.
# A variable appearing in an arbitrary private path does not exempt that path.
public_key_templates = {"/root/" + suffix for suffix in (
    ".ssh/.codex-homelab-key-$Stamp",
    ".ssh/authorized_keys.pre-codex-key-__STAMP__",
    ".ssh/authorized_keys.missing-pre-codex-key-__STAMP__",
    "codex-ssh-key-backups-$stamp", "codex-homelab-key-$stamp.pub",
)}
home_path = rx(r"(?:/(?:home|Users)/[^/\s`\"']+|/root|~)/[^\s`\"',;)\x00]+")
sensitive_path = rx(r"(?:^|/)(?:\.ssh|\.codex-accounts)(?:/|$)|ssh[-_]|[-_]ssh(?:[-_.]|$)|key|secret|token|id_(?:rsa|dsa|ecdsa|ed25519)|\.(?:pem|p12|pfx)$", re.I)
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
tunnel = rx(r'''(?:^|[\s{,])["']?(?:tunnel_id|tunnel-id|tunnel)["']?\s*:\s*("[^"\n]*"|'[^'\n]*'|[^#\n,}]*)(?=\s*(?:[,}#]|$))''', re.I)


def allowed_host(host):
    host = host.rstrip(".").lower()
    if host in public_hosts or host in {"localhost", "pve-node", "host", "example"}:
        return True
    if host in {"example.com", "example.org", "example.net"} or host.endswith((".example.com", ".example.org", ".example.net", ".invalid", ".example", ".test")):
        return True
    try:
        addr = ipaddress.ip_address(host)
        # Private addresses are checked separately, with the Go fixture policy.
        return addr.is_loopback or addr.is_unspecified or any(addr in n for n in private_networks) or addr in ipaddress.ip_network("192.0.2.0/24")
    except ValueError:
        return False


for path, lines in files.items():
    narrow = bool(re.search(r"(?:^|/)(?:go\.sum|[^/]*lock(?:\.json|\.yaml)?|[^/]*checksums?(?:\.[^/]*)?|(?:SHA\d+|MD5)SUMS)$", path, re.I))
    # Reconstruct text to catch multiline auth JSON, preserving original lines.
    text = "\n".join(line for _, line in lines)
    # Scan literal and source-escaped JSON separately. Decode value escapes
    # before comparing placeholders; a token beginning with \" is not empty.
    for auth_text in (text, text.replace('\\"', '"')):
        for match in auth.finditer(auth_text):
            try:
                value = json.loads(match[1])
            except ValueError:
                value = match[1]  # Malformed credentials must not pass as empty.
            if not placeholder(value):
                number = lines[auth_text.count("\n", 0, match.start())][0]
                report(path, number, "OAuth/auth JSON value")
    for number, line in lines:
        for category, pattern in credential_patterns.items():
            for match in pattern.finditer(line):
                if category != "Proxmox API token" or not placeholder(match[1]):
                    report(path, number, category)
        if narrow:
            continue
        fixture = path.endswith("_test.go") and marker.search(line)
        if not fixture:
            for match in ipv4.finditer(line):
                try:
                    if any(ipaddress.ip_address(match[0]) in n for n in private_networks):
                        report(path, number, "private IPv4 address")
                except ValueError:
                    pass
            if ula.search(line):
                report(path, number, "IPv6 unique local address")
        for match in home_path.finditer(line):
            value = match[0]
            if value.startswith(("/home/<user>/", "/Users/<user>/")) or value in public_key_paths or (path == "deploy/proxmox/Inject-AuthorizedKey.ps1" and value in public_key_templates):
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
                host = urlsplit(match[0]).hostname
                if host:
                    host = unquote(host)
            except ValueError:
                host = None
            if host and "%" not in host and not allowed_host(host):
                report(path, number, "non-example URL authority")
        for match in dns.finditer(url.sub("", email.sub("", line))):
            if not allowed_host(match[0]):
                report(path, number, "non-example hostname")
        config_text = path.endswith((".md", ".json", ".yaml", ".yml", ".toml", ".ini", ".env", ".conf", ".txt"))
        for match in host_setting.finditer(line if config_text else ""):
            value = match[1]
            if not allowed_host(value) and not re.fullmatch(r"[A-Z][A-Z0-9]*_[A-Z0-9_]+", value):
                report(path, number, "non-example hostname setting")
        if path.startswith("deploy/tunnel-client/"):
            for match in tunnel.finditer(line):
                if match[1].strip() not in {"<tunnel-id>", "\"<tunnel-id>\"", "'<tunnel-id>'"}:
                    report(path, number, "tunnel example requires <tunnel-id>")
        elif re.search(r"[Tt]unnel[^|]{0,80}[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}", line):
            report(path, number, "tunnel identifier")

for path, number, category in sorted(findings):
    # Escape filename control characters so they cannot forge CI log lines.
    safe_path = path.encode("unicode_escape").decode("ascii")
    print(f"FAIL: {category}\n  {safe_path}:{number}")
if findings:
    sys.exit(1)
print("public hygiene: OK")
PY
