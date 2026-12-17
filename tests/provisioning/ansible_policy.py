"""Static safety policy for deploy/ansible (standard library and PyYAML only).

`findings(root)` returns a list of human-readable findings for the Ansible
tree under `root/deploy/ansible`; an empty list means the tree satisfies the
policy. The contract test runs it on the real tree (must be empty) and on
copies with planted defects (each must produce a finding). Nothing here
needs Ansible, Jinja2 or a network.

The policy, in short:
- no destructive operation (literal, Jinja-built, through a variable, or a
  module-level deletion); no `raw`/`script`; `state` is a literal and
  `absent` only on an allowlisted line;
- `command`/`shell` take a literal argv whose program is literal, unless the
  task name carries an allowlist marker with a reason; `shell` uses pipefail
  and never pipes a download into a shell;
- `uri` uses GET or POST unless allowlisted; `get_url` always has a checksum
  unless allowlisted (the file is verified otherwise, said in the reason);
- no `become` on the control node;
- credentials: every task that references a secret (directly or through an
  alias derived from one) is no_log, never printed by debug, and files that
  carry one are mode 0600 or 0400;
- every homelab_* variable a play uses is defined in that play's scope;
- boolean variables are always tested through `| bool`;
- every play that changes a guest asserts the guest's identity first;
- the Proxmox user/token creation reads before it creates;
- the example inventory holds documentation values only;
- no backslash escape inside a Jinja expression or condition (the pinned
  ansible-core passes Jinja string literals through without processing
  escapes, other versions process them: `'\\x00'`, `'\\n'` and `'\\.'` mean
  different things), checked after YAML parsing, in templates too;
- Proxmox VE API calls always verify the certificate (literal
  `validate_certs: true`, with `ca_path`); no switch turns that off;
- the example vault never defines the Controller token that proxmox.yml
  writes to its own file (a second definition shadows it);
- a `when:` on a playbook-level task uses only variables that exist where it
  is evaluated (inventory, play vars, earlier facts, or `| default(...)`),
  never a role default of a role that is not loaded yet.
"""
from pathlib import Path
import hashlib
import ipaddress
import json
import re

import yaml

ALLOW_DELETE = "homelab-allow-delete:"
ALLOW_ARGV = "homelab-allow-templated-argv:"
ALLOW_METHOD = "homelab-allow-method:"
ALLOW_DOWNLOAD = "homelab-allow-unchecked-download:"
ALLOW_PVE_WRITE = "homelab-allow-pve-write:"
ALLOW_EXEC_TEMPLATE = "homelab-allow-exec-template:"
ALLOW_INLINE_CODE = "homelab-allow-inline-code:"
INTERPRETERS = re.compile(r"^(?:python[0-9.]*|perl[0-9.]*|ruby[0-9.]*|node|nodejs|bash|sh|dash|zsh|ksh|busybox)$")
INLINE_FLAGS = {"-c", "-e", "-E", "--eval", "-p", "-r"}
CRITICAL_UNITS = re.compile(r"^(?:pve[a-z-]*|corosync|networking|ssh|sshd|pve-firewall|pve-cluster|systemd-networkd|"
                            r"lxc|lxcfs|zfs[a-z.-]*|qemu-server|spiceproxy|chrony|cron)(?:\.service|\.socket)?$")
MARKER_REASON = re.compile(r"homelab-allow-[a-z-]+:\s*\S.{7,}")

DOC_NET = ipaddress.ip_network("192.0.2.0/24")
PUBLIC_HOSTS = {"github.com", "docs.k3s.io", "golang.org"}
GUEST_GROUPS = {"controller", "k3s_server", "worker_template_build", "pct_guests"}
# Plays may target only these host patterns; guests only as verified_<component>,
# which exist solely after roles/guest/tasks/identity.yml + verified_host.yml.
CONTROL_GROUPS = {"proxmox_nodes", "proxmox_api", "build_hosts", "localhost"}
VERIFIED_GROUPS = {"verified_controller", "verified_k3s", "verified_template"}
# The only way a play may target a guest: the nonce-named group that this
# run's identity play recorded (roles/guest/tasks/verified_host.yml).
VERIFIED_HOSTS = re.compile(r"^\{\{ \(hostvars\[groups\['proxmox_nodes'\]\[0\]\]\['homelab_verified_group'\] \| default\(\{\}\)\)"
                            r"\.get\('(controller|k3s|template)', 'all:!all'\) \}\}$")
WRITE_MODULES = {"ansible.builtin.copy", "ansible.builtin.template", "ansible.builtin.lineinfile",
                 "ansible.builtin.blockinfile", "ansible.builtin.replace", "ansible.builtin.file",
                 "community.general.ini_file", "ansible.builtin.unarchive", "ansible.builtin.get_url",
                 "ansible.posix.synchronize"}
DANGEROUS_PROGRAMS = {"pct", "qm", "zfs", "zpool", "pvesm", "pvesh", "pveum", "kubectl", "k3s", "ctr", "crictl",
                      "systemctl", "iptables", "ip6tables", "nft", "apt", "apt-get", "dpkg", "find", "rm", "lvm",
                      "lvremove", "vgremove", "mkfs", "wipefs", "sgdisk", "parted", "losetup", "umount"}
HOST_GROUPS = {"proxmox_nodes"}
TASK_KEYS = {"name", "when", "loop", "loop_control", "register", "notify", "no_log", "tags", "vars",
             "changed_when", "failed_when", "check_mode", "delegate_to", "become", "become_user",
             "environment", "until", "retries", "delay", "args", "listen", "module_defaults",
             "block", "rescue", "always", "run_once", "ignore_errors", "any_errors_fatal"}
READ_ONLY_MODULES = {
    "ansible.builtin.assert", "ansible.builtin.debug", "ansible.builtin.set_fact", "ansible.builtin.slurp",
    "ansible.builtin.stat", "ansible.builtin.find", "ansible.builtin.meta", "ansible.builtin.service_facts",
    "ansible.builtin.fetch", "kubernetes.core.k8s_info", "community.proxmox.proxmox_vm_info",
    "ansible.builtin.include_tasks", "ansible.builtin.import_tasks", "ansible.builtin.include_role",
    "ansible.builtin.import_role", "ansible.builtin.fail",
}
BANNED_MODULES = {"ansible.builtin.raw", "ansible.builtin.script", "raw", "script",
                  "ansible.builtin.cron", "community.general.cronvar", "community.general.cron",
                  "ansible.builtin.reboot", "community.general.shutdown", "ansible.posix.sysctl",
                  "community.general.ufw", "ansible.posix.firewalld", "community.general.nftables",
                  "community.general.iptables_state", "community.general.modprobe", "community.general.parted",
                  "community.general.filesystem", "community.general.lvol", "community.general.lvg",
                  "kubernetes.core.k8s_drain", "community.kubernetes.k8s_drain",
                  "community.proxmox.proxmox_user", "community.proxmox.proxmox_role",
                  "community.general.proxmox_user", "community.general.proxmox_role"}
BANNED_TEXT = [
    (r"\bpct\s+destroy\b", "pct destroy"), (r"\bqm\s+destroy\b", "qm destroy"),
    (r"\brm\s+-[a-zA-Z]*[rf]", "rm -r/-f"), (r"\bzfs\s+destroy\b", "zfs destroy"),
    (r"\bpvesm\s+free\b", "pvesm free"), (r"\blvremove\b", "lvremove"),
    (r"\bkubectl\s+delete\b", "kubectl delete"), (r"\bdestroy_unreferenced_disks\b", "destroy_unreferenced_disks"),
    (r"\bpurge:\s*true\b", "purge"), (r"\bmkfs\b", "mkfs"), (r"\bwipefs\b", "wipefs"),
    (r"\b(?:curl|wget)\b[^\n]*\|\s*(?:sudo\s+)?(?:ba|z|da)?sh\b", "download piped into a shell"),
    (r"\bfind\b[^\n]*\s-delete\b", "find -delete"),
    (r"\bsystemctl\s+(?:--\S+\s+)*(?:mask|disable)\b", "systemctl mask/disable"),
    (r"\bapt(?:-get)?\s+(?:-\S+\s+)*(?:dist-upgrade|full-upgrade|autoremove|purge|remove)\b", "apt upgrade/removal"),
    (r"\b(?:ip6?tables)\b[^\n]*\s(?:-F|--flush|-X|--delete-chain)\b", "iptables flush"),
    (r"\bnft\b[^\n]*\b(?:flush|delete)\b", "nft flush/delete"),
    (r"\b(?:lookup|query|q)\(\s*['\"](?:ansible\.builtin\.)?pipe['\"]", "pipe lookup"),
    (r"\|\s*(?:ansible\.builtin\.)?pipe\b", "pipe filter"),
    (r"!vault\s*\|", "vault ciphertext interpolated into YAML"),
    (r"\bcrontab\b|/etc/cron|/var/spool/cron", "cron job"),
    (r"\b(?:systemctl\s+(?:--\S+\s+)*(?:stop|disable|mask|kill|isolate)|service\s+\S+\s+stop)\b[^\n]*\b(?:pve|corosync|networking|sshd?\b|lxcfs|zfs)",
     "stopping a host-critical service"),
    (r"\bsystemctl\s+(?:--\S+\s+)*(?:reboot|poweroff|halt|kexec|emergency|rescue)\b", "host reboot/shutdown"),
    (r"(?:^|[;&|(]\s*|\bsudo\s+)(?:reboot|poweroff|halt|shutdown)\b", "host reboot/shutdown"),
    (r"\bumount\b|\bmount\s+-o\s*remount\b|\bmount\s+--?(?:move|bind)\b", "unmount/remount"),
    (r"/etc/network/|/etc/sysctl|\bsysctl\s+(?:-w|--write|-p)\b", "network or sysctl change"),
    (r"\bufw\s+(?:--force\s+)?(?:reset|disable|delete)\b|\bfirewall-cmd\b", "firewall reset"),
    (r"\bbase64\s+(?:-\w*d\w*|--decode)\b|\bxxd\s+-r\b|\bopenssl\s+(?:base64|enc)\b[^\n]*-d\b", "decoded command"),
    (r"\bpython3?\s+-c\b[^\n]*\b(?:exec|eval|os\.system|subprocess|b64decode)\b", "python -c running code"),
    (r"\bqm\s+(?:start|stop|shutdown|reboot|reset|set|suspend|resize|move-disk|unlink|rollback|template|destroy)\b",
     "qm guest change in a script"),
    # Jinja unescapes '\1' in a string literal to chr(1): regex filters with
    # backreference arguments silently match nothing (use regex_findall).
    (r"regex_(?:search|replace)[^\n]*'\\+[0-9]'", "regex backreference argument"),
    (r"\bctr\b[^\n]*\b(?:images|content|snapshots?|leases|namespaces)\b[^\n]*(?<!-)\b(?:rm|del|delete|remove|prune)\b",
     "containerd deletion"),
    # Disabled TLS verification in a command, a script or an environment.
    (r"\bcurl\b[^\n]*\s(?:-[A-Za-z]*k[A-Za-z]*|--insecure)\b", "TLS verification disabled (curl -k/--insecure)"),
    (r"\bwget\b[^\n]*--no-check-certificate\b", "TLS verification disabled (wget --no-check-certificate)"),
    (r"\bhttp\.sslVerify\s*=?\s*(?:false|no|off|0)\b", "TLS verification disabled (git http.sslVerify)"),
    (r"\bGIT_SSL_NO_VERIFY\b", "TLS verification disabled (GIT_SSL_NO_VERIFY)"),
    (r"\bPYTHONHTTPSVERIFY\b[\"']?\s*[:=]\s*[\"']?0", "TLS verification disabled (PYTHONHTTPSVERIFY=0)"),
    (r"\bverify\s*=\s*False\b", "TLS verification disabled (verify=False)"),
    (r"\b(?:validate_certs|verify_ssl)\s*:\s*[\"']?(?:false|no|off|0)\b", "TLS verification disabled (validate_certs false)"),
    (r"--insecure-skip-tls-verify|\binsecure-skip-tls-verify\s*:\s*true", "TLS verification disabled (kubectl)"),
    # SSH host-key checking is the trust root of the CA fetch (and of every root step).
    (r"\bStrictHostKeyChecking\s*=?\s*(?:no|off|accept-new)\b", "SSH host-key checking disabled (StrictHostKeyChecking)"),
    (r"\bUserKnownHostsFile\s*=?\s*/dev/null\b", "SSH host-key checking disabled (UserKnownHostsFile=/dev/null)"),
    (r"^\s*host_key_checking\s*=\s*(?:false|no|off|0)\s*$", "SSH host-key checking disabled (host_key_checking)"),
    (r"\b(?:ansible_(?:ssh_|paramiko_)?host_key_checking|ANSIBLE_(?:SSH_|PARAMIKO_)?HOST_KEY_CHECKING)\b[\"']?\s*[:=]\s*[\"']?(?:false|no|off|0)\b",
     "SSH host-key checking disabled (host_key_checking variable)"),
]
BANNED_ARGV = [("pct", "destroy"), ("qm", "destroy"), ("rm",), ("rmdir",), ("zfs", "destroy"), ("pvesm", "free"),
               ("kubectl", "delete"), ("kubectl", "drain"), ("lvremove",), ("shred",), ("truncate",), ("dd",),
               ("mkfs",), ("wipefs",), ("systemctl", "mask"), ("systemctl", "disable"), ("apt-get", "dist-upgrade"),
               ("apt-get", "full-upgrade"), ("apt-get", "autoremove"), ("apt", "full-upgrade"), ("apt", "autoremove"),
               ("iptables", "-F"), ("iptables", "--flush"), ("nft", "flush"), ("umount",), ("reboot",),
               ("poweroff",), ("halt",), ("shutdown",), ("systemctl", "reboot"), ("systemctl", "poweroff"),
               ("systemctl", "halt"), ("ufw",), ("firewall-cmd",), ("sysctl",), ("xxd",), ("base64",)]
SECRET_NAME = re.compile(r"\b(vault_homelab_\w+|homelab_\w*(?:token|api_key|_secret)(?:_effective|_issued)?|"
                         r"homelab_bearer_tokens|homelab_special_tokens|homelab_env_lines|homelab_controller_principals)\b")
# homelab_controller_readback holds only status codes, booleans and key names
# derived from the running environment (roles/controller/tasks/verify.yml).
NOT_SECRET = {"homelab_controller_readback", "homelab_token_min_length", "homelab_pve_create_controller_token",
              "homelab_k3s_issue_controller_token", "homelab_pve_token_absent",
              # Booleans derived from a comparison of secrets (the values stay hidden).
              "homelab_pve_token_sources_agree", "homelab_kubernetes_token_missing",
              # A path, not a secret.
              "homelab_pve_token_vault_file"}
# Variables the deployment writes into the site inventory itself (not into the
# example): the Controller's Proxmox token comes from the file proxmox.yml
# writes (or from vault.yml when it was created by hand), never from both.
GENERATED_VARS = {"vault_homelab_pve_controller_token"}
QM_CHANGING = {"start", "stop", "shutdown", "reboot", "reset", "set", "suspend", "resume", "resize", "move-disk",
               "unlink", "rollback", "template", "migrate", "importdisk", "clone", "create"}
PLUGIN_DIRS = {"library", "action_plugins", "filter_plugins", "lookup_plugins", "module_utils", "callback_plugins",
               "connection_plugins", "strategy_plugins", "inventory_plugins", "vars_plugins", "test_plugins",
               "cache_plugins", "become_plugins", "cliconf_plugins", "httpapi_plugins", "netconf_plugins",
               "shell_plugins", "terminal_plugins", "doc_fragments", "modules", "plugins"}
# Code shipped with the playbooks would run unreviewed by this policy. None
# is allowed; an exception would be listed here by file sha256 with a reason.
ALLOWED_SHIPPED_CODE_SHA256 = {}
GUEST_CHANGING_PCT = {"create", "set", "start", "stop", "shutdown", "push", "template", "exec", "reboot",
                      "resize", "move-volume", "restore"}


class Loader(getattr(yaml, "CSafeLoader", yaml.SafeLoader)):
    """SafeLoader that keeps Ansible's !vault tag as an opaque string."""


Loader.add_constructor("!vault", lambda loader, node: "<vault>")


_PATH_CACHE = {}
_CONTENT_CACHE = {}


def load(path):
    """Parsed YAML, cached by path state and content digest (treat as read-only)."""
    path = Path(path)
    info = path.stat()
    pkey = (str(path), info.st_mtime_ns, info.st_size)
    if pkey in _PATH_CACHE:
        return _PATH_CACHE[pkey]
    raw = path.read_bytes()
    ckey = (len(raw), hashlib.blake2b(raw, digest_size=16).digest())
    if ckey not in _CONTENT_CACHE:
        _CONTENT_CACHE[ckey] = yaml.load(raw, Loader=Loader)
    result = _CONTENT_CACHE[ckey]
    _PATH_CACHE[pkey] = result
    return result


def flat(value):
    return value if isinstance(value, str) else json.dumps(value, sort_keys=True, default=str)


def module_of(task):
    names = [k for k in task if k not in TASK_KEYS]
    if not names:
        return None, None
    return names[0], task[names[0]]


def walk(node):
    """Every task mapping in order, descending into blocks (the block itself too)."""
    if isinstance(node, list):
        for item in node:
            yield from walk(item)
    elif isinstance(node, dict):
        if "block" in node:
            yield node
            for key in ("block", "rescue", "always"):
                yield from walk(node.get(key) or [])
        else:
            yield node


class Tree:
    def __init__(self, root):
        self.root = Path(root)
        self.ansible = self.root / "deploy/ansible"
        self.roles = self.ansible / "roles"
        self.example = self.ansible / "inventory/example"
        self.playbooks = sorted(p for p in self.ansible.glob("*.yml") if p.name != "requirements.yml")
        self._task_files = None
        self.out = []

    def add(self, path, message):
        self.out.append(f"{Path(path).relative_to(self.root)}: {message}")

    def task_files(self):
        if self._task_files is None:
            self._task_files = sorted(self.roles.rglob("tasks/*.yml")) + sorted(self.roles.rglob("handlers/*.yml")) + self.playbooks
        return self._task_files

    def tasks(self, path):
        data = load(path) or []
        if path in self.playbooks:
            for play in data:
                if isinstance(play, dict) and "hosts" in play:
                    for key in ("pre_tasks", "tasks", "post_tasks", "handlers"):
                        yield from walk(play.get(key) or [])
        else:
            yield from walk(data)


def task_text(path, task):
    """The source lines of a task (from its name line to the next task), where allowlist markers live."""
    name = task.get("name", "")
    lines = Path(path).read_text().splitlines()
    for index, line in enumerate(lines):
        match = re.match(r"(\s*)-\s+name:\s*(.*)$", line)
        if match and match.group(2).split("  #")[0].strip().strip("'\"") == name:
            indent = len(match.group(1))
            block = [line]
            for following in lines[index + 1:]:
                stripped = following.lstrip()
                if stripped.startswith("- ") and len(following) - len(stripped) <= indent:
                    break
                block.append(following)
            return "\n".join(block)
    return ""


def marked(path, task, marker):
    for line in task_text(path, task).splitlines():
        if marker in line and MARKER_REASON.search(line):
            return True
    return False


# --- defaults, secret names and booleans -----------------------------------

def defaults(tree):
    values = {}
    for path in sorted(tree.roles.glob("*/defaults/main.yml")):
        for key, value in (load(path) or {}).items():
            values.setdefault(key, value)
    for path in sorted(tree.example.rglob("group_vars/all/*.yml")):
        for key, value in (load(path) or {}).items():
            values.setdefault(key, value)
    return values


def secret_names(tree):
    """Secret variable names, including every alias derived from one."""
    names = set()

    def refs(text):
        found = {m for m in SECRET_NAME.findall(text) if m not in NOT_SECRET}
        found.update(n for n in re.findall(r"\b\w+\b", text) if n in names)
        return found

    definitions = []
    for path in tree.task_files():
        for task in tree.tasks(path):
            module, args = module_of(task)
            if module == "ansible.builtin.set_fact" and isinstance(args, dict):
                definitions += list(args.items())
            definitions += list((task.get("vars") or {}).items())
    for path in list(tree.roles.glob("*/defaults/main.yml")) + list(tree.example.rglob("group_vars/all/*.yml")):
        definitions += list((load(path) or {}).items())
    for play_path in tree.playbooks:
        for play in load(play_path) or []:
            if isinstance(play, dict):
                definitions += list((play.get("vars") or {}).items())
    changed = True
    while changed:
        changed = False
        for key, value in definitions:
            if key not in names and key not in NOT_SECRET and (SECRET_NAME.fullmatch(key) or refs(flat(value))):
                names.add(key)
                changed = True
    return names


def boolean_names(tree):
    return {k for k, v in defaults(tree).items() if isinstance(v, bool) and k.startswith("homelab_")}


# --- checks ----------------------------------------------------------------

def check_parse(tree):
    for path in sorted(tree.ansible.rglob("*.yml")):
        if ".collections" in path.parts:
            continue
        try:
            load(path)
        except yaml.YAMLError as error:
            tree.add(path, f"YAML does not parse: {type(error).__name__}")


_BANNED_COMPILED = None
_BANNED_ANY = None
_BANNED_TEXT_CACHE = {}


def check_text(tree):
    global _BANNED_COMPILED, _BANNED_ANY
    if _BANNED_COMPILED is None:
        _BANNED_COMPILED = [(re.compile(pattern, re.I | re.M), label) for pattern, label in BANNED_TEXT]
        _BANNED_ANY = re.compile("|".join(f"(?:{pattern})" for pattern, _ in BANNED_TEXT), re.I | re.M)
    for path in sorted(tree.ansible.rglob("*")):
        if path.is_file() and ".collections" not in path.parts and path.suffix in (".yml", ".j2", ".cfg", ""):
            raw = path.read_bytes()
            ckey = (len(raw), hashlib.blake2b(raw, digest_size=16).digest())
            hits = _BANNED_TEXT_CACHE.get(ckey)
            if hits is None:
                text = raw.decode("utf-8")
                hits = ()
                if _BANNED_ANY.search(text):
                    hits = tuple(label for compiled, label in _BANNED_COMPILED if compiled.search(text))
                _BANNED_TEXT_CACHE[ckey] = hits
            for label in hits:
                tree.add(path, f"banned operation: {label}")


def check_tasks(tree, secrets):
    playbook_hosts = {}
    for path in tree.playbooks:
        for play in load(path) or []:
            if isinstance(play, dict) and "hosts" in play:
                playbook_hosts[id(play)] = play
    for path in tree.task_files():
        for task in tree.tasks(path):
            module, args = module_of(task)
            name = task.get("name", "")
            where = f"task {name!r}"
            if module is None or "block" in task:
                if task.get("become") and task.get("delegate_to") == "localhost":
                    tree.add(path, f"{where}: become on the control node")
                continue
            if module in BANNED_MODULES:
                tree.add(path, f"{where}: banned module {module}")
            if not isinstance(args, dict):
                if module in ("ansible.builtin.command", "ansible.builtin.shell") and "{{" in flat(args):
                    if not marked(path, task, ALLOW_ARGV):
                        tree.add(path, f"{where}: free-form templated command")
                args = {"_raw": args}
            state = args.get("state")
            if isinstance(state, str) and "{{" in state:
                tree.add(path, f"{where}: templated state")
            if state == "absent" or state == "purged":
                if not (marked(path, task, ALLOW_DELETE) and module == "ansible.builtin.file"
                        and path.parent.parent.name == "worker_template"):
                    tree.add(path, f"{where}: state {state} outside the allowlist")
            if "proxmox" in (module or "") and ("force" in args or args.get("purge")):
                tree.add(path, f"{where}: forced Proxmox operation")
            if task.get("become") and task.get("delegate_to") == "localhost":
                tree.add(path, f"{where}: become on the control node")
            if module in ("ansible.builtin.command", "ansible.builtin.shell"):
                check_command(tree, path, task, module, args, where)
            if module == "ansible.builtin.uri":
                method = str(args.get("method", "GET")).upper()
                if method not in ("GET", "POST") and not marked(path, task, ALLOW_METHOD):
                    tree.add(path, f"{where}: HTTP method {method} outside the allowlist")
            if module in ("ansible.builtin.systemd", "ansible.builtin.systemd_service", "ansible.builtin.service") \
                    and str(args.get("masked", "")).lower() in ("true", "yes", "1"):
                tree.add(path, f"{where}: masks a unit")
            if module in ("ansible.builtin.systemd", "ansible.builtin.systemd_service", "ansible.builtin.service",
                          "ansible.builtin.sysvinit") and CRITICAL_UNITS.match(flat(args.get("name", ""))) \
                    and (str(args.get("state", "")) in ("stopped", "restarted", "reloaded")
                         or str(args.get("enabled", "")).lower() in ("false", "no", "0")):
                tree.add(path, f"{where}: stopping a host-critical service ({args.get('name')})")
            if module == "ansible.builtin.apt" and (str(args.get("upgrade", "no")).lower() not in ("no", "false")
                                                    or str(args.get("autoremove", "")).lower() in ("true", "yes")
                                                    or str(args.get("purge", "")).lower() in ("true", "yes")):
                tree.add(path, f"{where}: apt upgrade/autoremove/purge")
            if module == "ansible.builtin.iptables" and (str(args.get("flush", "")).lower() in ("true", "yes")
                                                         or args.get("state") == "absent"):
                tree.add(path, f"{where}: iptables flush")
            if module in ("ansible.posix.mount", "mount") and str(args.get("state", "")) in (
                    "absent", "unmounted", "remounted", "absent_from_fstab", "ephemeral", "mounted"):
                if "homelab_up_mnt" not in flat(args.get("path", "")):
                    tree.add(path, f"{where}: mount/unmount outside the template upgrade's own mount point")
            if module in WRITE_MODULES:
                target = flat(args.get("path", args.get("dest", "")))
                if re.search(r"/etc/cron|/var/spool/cron", target):
                    tree.add(path, f"{where}: cron job")
                if re.search(r"/etc/(?:network|sysctl|netplan|systemd/network|hosts\b|resolv\.conf|fstab|apt/sources)", target) \
                        and not marked(path, task, ALLOW_PVE_WRITE):
                    tree.add(path, f"{where}: network, sysctl or system file change")
                if "/etc/pve" in target or "homelab_pve_lxc_config_dir" in target:
                    if not (marked(path, task, ALLOW_PVE_WRITE) and module == "ansible.builtin.lineinfile"
                            and "homelab_verified_vmid" in target and target.endswith(".conf")):
                        tree.add(path, f"{where}: write under /etc/pve outside the allowlist")
                mode = str(args.get("mode", ""))
                if module in ("ansible.builtin.template", "ansible.builtin.copy") and re.fullmatch(r"0?[0-7]*[1357][0-7]{0,2}|.*[ugoa]*\+x.*", mode) \
                        and re.search(r"[1357]", mode[-3:] if mode[:1] == "0" else mode) and not marked(path, task, ALLOW_EXEC_TEMPLATE):
                    if module == "ansible.builtin.template" or "content" in args:
                        tree.add(path, f"{where}: renders an executable file")
            if module in ("ansible.builtin.include_tasks", "ansible.builtin.import_tasks",
                          "ansible.builtin.include_role", "ansible.builtin.import_role"):
                ref = flat(args if isinstance(args, str) else {k: v for k, v in args.items() if k in ("file", "name", "tasks_from", "_raw")})
                if "{{" in ref:
                    tree.add(path, f"{where}: dynamic include with a templated file name")
            if module == "ansible.builtin.get_url" and not str(args.get("checksum") or "").strip():
                if not marked(path, task, ALLOW_DOWNLOAD):
                    tree.add(path, f"{where}: download without checksum")
            text = jinja_text(task)
            if module == "ansible.builtin.template":
                sources = [args.get("src", "")] + [i.get("src", "") for i in task.get("loop") or [] if isinstance(i, dict)]
                for src in sources:
                    template = path.parent.parent / "templates" / str(src)
                    if src and "{{" not in str(src) and template.is_file():
                        text += template.read_text()
            used = {n for n in re.findall(r"\b\w+\b", text) if n in secrets}
            if used:
                if module == "ansible.builtin.debug":
                    tree.add(path, f"{where}: debug prints a secret ({sorted(used)[0]})")
                elif module not in ("ansible.builtin.include_role", "ansible.builtin.include_tasks",
                                    "ansible.builtin.import_tasks", "ansible.builtin.meta") and task.get("no_log") is not True:
                    tree.add(path, f"{where}: uses a secret without no_log ({sorted(used)[0]})")
                if module in ("ansible.builtin.copy", "ansible.builtin.template") and str(args.get("mode")) not in ("0600", "0400"):
                    tree.add(path, f"{where}: secret-bearing file with mode {args.get('mode')}")
    for path in tree.playbooks:
        for play in load(path) or []:
            if isinstance(play, dict) and play.get("become") and str(play.get("hosts")) in ("localhost", "build_hosts", "proxmox_api"):
                tree.add(path, f"play {play.get('name')!r}: become on the control node")


BARE_JINJA_KEYS = ("when", "changed_when", "failed_when", "until", "that", "loop", "with_items", "var")


def jinja_text(task):
    """What a task evaluates: Jinja expressions in its values and the bare-Jinja keys."""
    parts = []

    def visit(node, key=None):
        if isinstance(node, dict):
            for k, v in node.items():
                if k not in ("name", "loop_control", "notify", "fail_msg", "success_msg", "msg") or k == "msg" and key == "ansible.builtin.debug":
                    visit(v, k)
        elif isinstance(node, list):
            for v in node:
                visit(v, key)
        elif isinstance(node, str):
            if key in BARE_JINJA_KEYS:
                parts.append(node)
            parts.extend(re.findall(r"\{\{.*?\}\}|\{%.*?%\}", node, re.S))

    for k, v in task.items():
        if k in ("name", "loop_control", "notify"):
            continue
        if k == "ansible.builtin.debug" and isinstance(v, dict):
            for dk, dv in v.items():
                parts.append(flat(dv) if dk == "var" else " ".join(re.findall(r"\{\{.*?\}\}", flat(dv), re.S)))
            continue
        visit(v, k)
    return "\n".join(parts)


def check_command(tree, path, task, module, args, where):
    argv = args.get("argv")
    cmd = args.get("cmd", args.get("_raw"))
    allowed = marked(path, task, ALLOW_ARGV)
    if module == "ansible.builtin.shell":
        script = flat(cmd)
        for pattern, label in BANNED_TEXT:
            if re.search(pattern, script, re.I):
                tree.add(path, f"{where}: banned operation in shell: {label}")
        if "set -o pipefail" not in script:
            tree.add(path, f"{where}: shell without pipefail")
        if "{{" in script and not allowed:
            tree.add(path, f"{where}: templated shell script")
        return
    if argv is None:
        if cmd is not None and not allowed:
            tree.add(path, f"{where}: command without a literal argv list")
        for pattern, label in BANNED_TEXT:
            if re.search(pattern, flat(cmd), re.I):
                tree.add(path, f"{where}: banned operation in command: {label}")
        return
    if isinstance(argv, str):
        if not allowed:
            tree.add(path, f"{where}: templated argv")
        return
    words = [str(w) for w in argv]
    if words and "{{" in words[0] and not allowed:
        tree.add(path, f"{where}: templated program name")
    joined = " ".join(words)
    for pattern, label in BANNED_TEXT:
        if re.search(pattern, joined, re.I):
            tree.add(path, f"{where}: banned operation in argv: {label}")
    if "-delete" in words:
        tree.add(path, f"{where}: find -delete")
    for index, word in enumerate(words[:-1]):
        if INTERPRETERS.match(Path(word).name) and words[index + 1] in INLINE_FLAGS \
                and not marked(path, task, ALLOW_INLINE_CODE):
            tree.add(path, f"{where}: inline interpreter code ({Path(word).name} {words[index + 1]})")
    for index, word in enumerate(words[:-2]):
        if Path(word).name == "systemctl" and words[index + 1] in ("stop", "disable", "mask", "kill", "isolate") \
                and CRITICAL_UNITS.match(words[index + 2]):
            tree.add(path, f"{where}: stopping a host-critical service ({words[index + 2]})")
    if words and Path(words[0]).name in DANGEROUS_PROGRAMS:
        # The subcommand of a dangerous program must be literal (also the
        # one after `k3s kubectl`/`k3s ctr`).
        positions = [1] + ([2] if Path(words[0]).name == "k3s" else [])
        for index in positions:
            if index < len(words) and "{{" in words[index]:
                tree.add(path, f"{where}: templated subcommand of {Path(words[0]).name}")
    plain = [Path(w).name for w in words if not w.startswith("-")]
    # A program runs at position 0, or after a wrapper (sudo, env, a "--").
    starts = [0] + [i + 1 for i, w in enumerate(words) if w in ("--", "sudo", "env", "nsenter", "chroot", "timeout")]
    starts = [len([w for w in words[:i] if not w.startswith("-")]) for i in starts]
    for banned in BANNED_ARGV:
        hit = any(tuple(plain[i:i + len(banned)]) == banned for i in (starts if len(banned) == 1 else range(len(plain))))
        if hit:
            tree.add(path, f"{where}: destructive command {' '.join(banned)}")


def check_rendered_execution(tree):
    """A file the roles render must not be executed by the roles."""
    rendered = set()
    for path in tree.task_files():
        for task in tree.tasks(path):
            module, args = module_of(task)
            if module in ("ansible.builtin.template", "ansible.builtin.copy") and isinstance(args, dict) and args.get("dest"):
                if module == "ansible.builtin.template" or "content" in args:
                    rendered.add(str(args["dest"]))
    for path in tree.task_files():
        for task in tree.tasks(path):
            module, args = module_of(task)
            if module not in ("ansible.builtin.command", "ansible.builtin.shell") or not isinstance(args, dict):
                continue
            words = args.get("argv") if isinstance(args.get("argv"), list) else [args.get("cmd", args.get("_raw", ""))]
            text = " ".join(str(w) for w in words)
            for dest in rendered:
                if dest and dest in text:
                    tree.add(path, f"task {task.get('name')!r}: executes a file the roles render ({dest})")


def check_structure(tree):
    """Guests are reachable only as verified hosts; host-side changes use the verified VMID."""
    hosts_file = tree.example / "hosts.yml"
    inventory = flat(load(hosts_file)) if hosts_file.is_file() else ""
    for group in GUEST_GROUPS | VERIFIED_GROUPS:
        if re.search(r'"' + group + r'"\s*:', inventory):
            tree.add(hosts_file, f"the inventory defines group {group}; guests are added only after identity checks")
    if re.search(r'"(?:verified|homelab_no_verified)[^"]*"\s*:', inventory):
        tree.add(hosts_file, "the inventory defines a host or group with a reserved name (verified*, homelab_no_verified*)")
    for path in tree.playbooks:
        for play in load(path) or []:
            if not isinstance(play, dict) or "hosts" not in play:
                continue
            target = str(play["hosts"])
            if VERIFIED_HOSTS.match(target):
                first = (list(walk(play.get("pre_tasks") or [])) or [{}])[0]
                module, args = module_of(first)
                if not (module == "ansible.builtin.include_role" and isinstance(args, dict)
                        and args.get("name") == "guest" and args.get("tasks_from") == "guest_guard.yml"
                        and not first.get("tags") and not first.get("when")):
                    tree.add(path, f"play {play.get('name')!r}: a guest play's first task must be guest_guard.yml (untagged, unconditional)")
            elif "verified" in target:
                tree.add(path, f"play {play.get('name')!r}: hosts {target!r} names a verified group literally")
            elif not set(re.split(r"[:,]", target)) <= CONTROL_GROUPS:
                tree.add(path, f"play {play.get('name')!r}: hosts {target!r} is not a control group or this run's verified group")
            verified_include = [t for t in walk(play.get("tasks") or []) if "verified_host.yml" in flat(t)]
            if verified_include:
                ordered = list(walk(play.get("tasks") or []))
                first_verified = ordered.index(verified_include[0])
                if not any(is_identity(t) for t in ordered[:first_verified]):
                    tree.add(path, f"play {play.get('name')!r}: adds a verified host before identity.yml")
    for path in tree.task_files():
        for task in tree.tasks(path):
            module, args = module_of(task)
            if module == "ansible.builtin.add_host" and path.name != "verified_host.yml":
                tree.add(path, f"task {task.get('name')!r}: add_host outside roles/guest/tasks/verified_host.yml")
            if not isinstance(args, dict):
                continue
            argv = args.get("argv")
            if isinstance(argv, list) and len(argv) > 2 and str(argv[0]) == "pct" and str(argv[1]) in GUEST_CHANGING_PCT \
                    and task.get("changed_when") is not False and path.name != "identity.yml":
                if "homelab_verified_vmid" not in str(argv[2]):
                    tree.add(path, f"task {task.get('name')!r}: pct {argv[1]} without the verified VMID")
            if isinstance(argv, list) and len(argv) > 1 and Path(str(argv[0])).name == "qm" and str(argv[1]) in QM_CHANGING:
                if len(argv) < 3 or "homelab_verified_vmid" not in str(argv[2]):
                    tree.add(path, f"task {task.get('name')!r}: qm {argv[1]} without the verified VMID")
            if isinstance(argv, str) and argv.lstrip().startswith("{{") and "'pct'" in argv and "homelab_verified_vmid" not in argv:
                tree.add(path, f"task {task.get('name')!r}: pct command without the verified VMID")
            if module and module.startswith("community.proxmox.proxmox") and "vmid" in args \
                    and module != "community.proxmox.proxmox_vm_info" and "homelab_verified_vmid" not in flat(args["vmid"]):
                tree.add(path, f"task {task.get('name')!r}: Proxmox guest change without the verified VMID")
    for path in list(tree.roles.rglob("*.yml")) + tree.playbooks + list(tree.example.rglob("*.yml")):
        if re.search(r"(?m)^\s*homelab_identity_not_verified_in_this_run\s*:", path.read_text()):
            tree.add(path, "homelab_identity_not_verified_in_this_run must never be defined")


def check_controller_proof(tree):
    """Defence independent of the play pattern: the Controller role's changing
    tasks depend on the per-run guest proof (homelab_guest_proof)."""
    defaults = (tree.roles / "controller/defaults/main.yml")
    if defaults.is_file() and "homelab_target_root" not in str((load(defaults) or {}).get("homelab_install_dir", "")):
        tree.add(defaults, "homelab_install_dir must be built from homelab_target_root")
    for name in ("install.yml", "config.yml", "units.yml"):
        path = tree.roles / "controller/tasks" / name
        if not path.is_file():
            continue
        for task in walk(load(path) or []):
            module, args = module_of(task)
            if module in READ_ONLY_MODULES or module is None or "block" in task:
                continue
            if module in ("ansible.builtin.command", "ansible.builtin.shell") and task.get("changed_when") is False:
                continue
            # homelab_install_dir is defined from homelab_target_root (controller defaults).
            if not any(name in flat(task) for name in ("homelab_guest_proof", "homelab_target_root", "homelab_install_dir")):
                tree.add(path, f"task {task.get('name')!r}: changes the Controller guest without the per-run guest proof")


def check_shipped_code(tree):
    """No modules or plugins inside the roles or next to the playbooks."""
    import hashlib
    skip = {".collections", ".venv", ".downloads"}
    for path in sorted(tree.ansible.rglob("*")):
        parts = path.relative_to(tree.ansible).parts
        if skip.intersection(parts):
            continue
        if path.is_dir() and path.name in PLUGIN_DIRS:
            tree.add(path, "plugin or module directory shipped with the playbooks")
        elif path.is_file() and (path.suffix in (".py", ".pyc", ".so", ".ps1", ".sh") or "library" in parts):
            digest = hashlib.sha256(path.read_bytes()).hexdigest()
            if digest not in ALLOWED_SHIPPED_CODE_SHA256:
                tree.add(path, "code file shipped with the playbooks (not on the reviewed hash allowlist)")


def check_booleans(tree):
    bools = boolean_names(tree)
    pattern = re.compile(r"\b(" + "|".join(sorted(map(re.escape, bools))) + r")\b(?!\s*\|\s*bool)(?!\s*\|\s*string\s*\|\s*lower\s+in\b)(?!\s*:)")

    def scan(path, text, context):
        for match in pattern.finditer(text):
            tree.add(path, f"boolean {match.group(1)} tested without | bool ({context})")

    for path in tree.task_files():
        for task in tree.tasks(path):
            for key in ("when", "changed_when", "failed_when", "until"):
                if key in task:
                    scan(path, flat(task[key]), key)
            module, args = module_of(task)
            if module == "ansible.builtin.assert" and isinstance(args, dict):
                scan(path, flat(args.get("that")), "assert")
            if isinstance(args, dict):
                for value in args.values():
                    for expr in re.findall(r"\{\{(.*?)\}\}", flat(value), re.S):
                        if re.search(r"\bif\b|\bnot\b|\band\b|\bor\b|ternary", expr):
                            scan(path, expr, "expression")
        for play in (load(path) or []) if path in tree.playbooks else []:
            if isinstance(play, dict):
                for role in play.get("roles") or []:
                    if isinstance(role, dict) and "when" in role:
                        scan(path, flat(role["when"]), "role when")
    for path in sorted(tree.roles.rglob("*.j2")):
        text = path.read_text()
        for stmt in re.findall(r"\{%(.*?)%\}", text, re.S):
            scan(path, stmt, "template statement")
        for expr in re.findall(r"\{\{(.*?)\}\}", text, re.S):
            if re.search(r"\bif\b|\bnot\b|\band\b|\bor\b|ternary", expr):
                scan(path, expr, "template expression")


# --- play scope: variables and identity ------------------------------------

# Host variables only roles/guest/tasks/verified_host.yml sets (add_host).
ADD_HOST_VARS = {"homelab_guest_component", "homelab_guest_nonce"}

def role_task_files(tree, role, tasks_from=None, seen=None):
    """Task files a role runs (main or tasks_from), with their includes."""
    seen = seen if seen is not None else set()
    start = tree.roles / role / "tasks" / (tasks_from or "main.yml")
    files = []

    def visit(path):
        if path in seen or not path.is_file():
            return
        seen.add(path)
        files.append(path)
        for task in walk(load(path) or []):
            module, args = module_of(task)
            if module in ("ansible.builtin.include_tasks", "ansible.builtin.import_tasks"):
                visit(path.parent / str(args if isinstance(args, str) else args.get("file", "")))
            if module in ("ansible.builtin.include_role", "ansible.builtin.import_role") and isinstance(args, dict):
                files.extend(role_task_files(tree, args["name"], args.get("tasks_from"), seen))
    visit(start)
    return files


def role_closure(tree, role, seen=None):
    seen = seen if seen is not None else set()
    if role in seen:
        return seen
    seen.add(role)
    meta = tree.roles / role / "meta/main.yml"
    for dep in ((load(meta) or {}).get("dependencies") or []) if meta.is_file() else []:
        role_closure(tree, dep["role"] if isinstance(dep, dict) else dep, seen)
    return seen


def play_units(tree, play):
    """(roles loaded, ordered list of (path, task)) of a play."""
    roles, ordered = set(), []

    def add_role(name, tasks_from=None, before=False):
        roles.update(role_closure(tree, name))
        for dep in sorted(role_closure(tree, name) - {name}):
            for path in role_task_files(tree, dep):
                ordered.extend((path, t) for t in walk(load(path) or []))
        for path in role_task_files(tree, name, tasks_from):
            ordered.extend((path, t) for t in walk(load(path) or []))

    def add_tasks(items, path):
        for task in walk(items or []):
            module, args = module_of(task)
            ordered.append((path, task))
            if module in ("ansible.builtin.include_role", "ansible.builtin.import_role") and isinstance(args, dict):
                add_role(args["name"], args.get("tasks_from"))

    add_tasks(play.get("pre_tasks"), None)
    for role in play.get("roles") or []:
        add_role(role["role"] if isinstance(role, dict) else role)
    add_tasks(play.get("tasks"), None)
    return roles, ordered


def defined_in(tree, roles, ordered, play):
    names = set(ADD_HOST_VARS) | GENERATED_VARS
    for role in roles:
        path = tree.roles / role / "defaults/main.yml"
        if path.is_file():
            names.update((load(path) or {}).keys())
    for path in tree.example.rglob("group_vars/all/*.yml"):
        names.update((load(path) or {}).keys())
    names.update((play.get("vars") or {}).keys())
    for _, task in ordered:
        module, args = module_of(task)
        if module == "ansible.builtin.set_fact" and isinstance(args, dict):
            names.update(args)
        if module == "ansible.builtin.add_host" and isinstance(args, dict):
            names.update(args)
        if task.get("register"):
            names.add(task["register"])
        names.update((task.get("vars") or {}).keys())
        if module in ("ansible.builtin.include_role",) and isinstance(args, dict):
            names.update((task.get("vars") or {}).keys())
    return names


def changes_guest(play, path, task, module, args):
    hosts = set(re.split(r"[:,]", str(play.get("hosts")))) if not VERIFIED_HOSTS.match(str(play.get("hosts"))) else {"pct_guests"}
    if module is None or module in READ_ONLY_MODULES or "block" in task:
        return False
    if module == "ansible.builtin.uri" and str((args or {}).get("method", "GET")).upper() == "GET":
        return False
    if module in ("ansible.builtin.command", "ansible.builtin.shell") and task.get("changed_when") is False:
        return False
    if hosts & GUEST_GROUPS:
        return True
    if module and module.startswith("community.proxmox.proxmox") and module != "community.proxmox.proxmox_vm_info" \
            and module not in ("community.proxmox.proxmox_pool", "community.proxmox.proxmox_access_acl"):
        return True
    if isinstance(args, dict):
        argv = args.get("argv")
        if isinstance(argv, list) and argv and str(argv[0]) == "pct" and len(argv) > 1 and str(argv[1]) in GUEST_CHANGING_PCT:
            return True
        if "/etc/pve/lxc/" in flat(args):
            return True
    return False


def is_identity(task):
    module, args = module_of(task)
    return (module in ("ansible.builtin.include_role", "ansible.builtin.import_role") and isinstance(args, dict)
            and args.get("name") == "guest" and args.get("tasks_from") in ("identity.yml", "guest_guard.yml")) or \
           (module in ("ansible.builtin.include_tasks", "ansible.builtin.import_tasks")
            and "identity.yml" in flat(args))


def check_plays(tree):
    used_cache = {}

    def used(path, text=None):
        if text is not None or path not in used_cache:
            text = path.read_text() if text is None else text
            names = set()
            for match in re.finditer(r"\b((?:vault_)?homelab_\w+)\b", text):
                before, after = text[max(0, match.start() - 2):match.start()], text[match.end():match.end() + 40]
                if before.endswith("['") or before.endswith('["') or before.endswith("]."):
                    continue  # another host's fact: hostvars[...]['name'] or hostvars[...].name
                if before[-1:] in ("'", '"') and after[:1] == before[-1:]:
                    continue  # a string literal, not a variable
                if re.match(r"\s*(?:\|\s*default\(|is\s+(?:not\s+)?defined)", after):
                    continue  # guarded by default() or is defined
                if re.match(r"\s*\)?\s*\|\s*default\(", after) or text[max(0, match.start() - 12):match.start()].endswith("default({}))."):
                    continue
                names.add(match.group(1))
            if path is None:
                return names
            used_cache[path] = names
        return used_cache[path]

    role_names = {p.name for p in tree.roles.iterdir() if p.is_dir()}
    for path in tree.playbooks:
        for play in load(path) or []:
            if not isinstance(play, dict) or "hosts" not in play:
                continue
            roles, ordered = play_units(tree, play)
            defined = defined_in(tree, roles, ordered, play)
            files = {p for p, _ in ordered if p is not None}
            for role in roles:
                files.update((tree.roles / role / "templates").glob("*.j2"))
            names = set()
            for file in files:
                names.update(used(file))
            names.update(used(None, flat({k: v for k, v in play.items() if k not in ("roles",)})))
            for name in sorted(names - defined - role_names):
                tree.add(path, f"play {play.get('name')!r}: variable {name} is not defined in the play's scope")
            # Identity before the first change to a guest, in this play.
            identity_seen = False
            for task_path, task in ordered:
                if is_identity(task):
                    identity_seen = True
                    continue
                module, args = module_of(task)
                if changes_guest(play, task_path, task, module, args) and not identity_seen:
                    tree.add(path, f"play {play.get('name')!r}: task {task.get('name')!r} changes a guest "
                                   "before the guest's identity is asserted")
                    break


def check_task_files_identity(tree):
    """Host-side task files that change a guest assert its identity first, in the same file."""
    host_play = {"hosts": "proxmox_nodes"}
    for path in sorted(tree.roles.rglob("tasks/*.yml")):
        if path.name in ("identity.yml", "marker.yml"):
            continue
        identity_seen = False
        for task in walk(load(path) or []):
            if is_identity(task):
                identity_seen = True
                continue
            module, args = module_of(task)
            if module and (module.startswith("community.proxmox.proxmox") or module in ("ansible.builtin.command", "ansible.builtin.lineinfile")) \
                    and changes_guest(host_play, path, task, module, args) and not identity_seen:
                tree.add(path, f"task {task.get('name')!r} changes a guest before this file asserts its identity")
                break


def check_token_creation(tree):
    """B1: the Proxmox user/token are created only after reading that they are absent."""
    path = tree.roles / "proxmox_prereqs/tasks/main.yml"
    if not path.is_file():
        tree.add(tree.roles, "proxmox_prereqs/tasks/main.yml is missing")
        return
    reads_seen = set()
    for task in walk(load(path) or []):
        module, args = module_of(task)
        if module != "ansible.builtin.uri" or not isinstance(args, dict):
            continue
        url, method = flat(args.get("url", "")), str(args.get("method", "GET")).upper()
        if method == "GET":
            if "/access/users/" in url and "/token/" in url:
                reads_seen.add("token")
            elif "/access/users/" in url:
                reads_seen.add("user")
            elif "/access/roles/" in url:
                reads_seen.add("role")
            continue
        when = flat(task.get("when", ""))
        if "/access/users" in url:
            needed = {"user", "token"}
            if needed - reads_seen or "homelab_pve_user_absent" not in when or "homelab_pve_token_absent" not in when:
                tree.add(path, f"task {task.get('name')!r}: creates a user or token without reading first "
                               "and guarding on homelab_pve_user_absent and homelab_pve_token_absent")
        if "/access/roles" in url and method == "POST":
            if "role" not in reads_seen or "homelab_pve_role_absent" not in when:
                tree.add(path, f"task {task.get('name')!r}: creates a role without reading first")


NOREPLY = "@users.noreply." + "github.com"
DOTTED = re.compile(r"\b(?:[A-Za-z0-9-]+\.)+[A-Za-z]{2,}\b")


def check_example(tree):
    def strings(node):
        if isinstance(node, dict):
            for key, value in node.items():
                yield str(key)
                yield from strings(value)
        elif isinstance(node, list):
            for value in node:
                yield from strings(value)
        elif node is not None:
            yield str(node)

    for path in sorted(tree.example.rglob("*.yml")):
        data = load(path)
        for value in strings(data):
            for literal in re.findall(r"\b\d{1,3}(?:\.\d{1,3}){3}\b", value):
                if ipaddress.ip_address(literal) not in DOC_NET:
                    tree.add(path, "non-documentation IP address")
            stripped = re.sub(r"\{\{.*?\}\}", "", value)
            for name in DOTTED.findall(stripped):
                lowered = name.lower()
                if re.fullmatch(r"[\d.]+", lowered) or lowered.endswith((".invalid", ".example", ".test")):
                    continue
                if lowered in PUBLIC_HOSTS or re.fullmatch(r"[a-z]+\.(?:yml|yaml|json|txt|tar|xz|zst|gz|sh|py|j2)", lowered):
                    continue
                if lowered.endswith(NOREPLY[1:]):
                    continue
                if re.search(r"\.(?:com|net|org|io|ai|dev|cloud|app|internal|local|lan|corp|home|de|uk|cn|jp)$", lowered):
                    tree.add(path, f"non-documentation host name {name!r}")
            for email in re.findall(r"[\w.+-]+@[\w-]+(?:\.[\w-]+)+", value):
                if not email.endswith(NOREPLY):
                    tree.add(path, "e-mail address that is not a GitHub noreply address")
        if path.name == "hosts.yml":
            for value in re.findall(r"ansible_host:\s*\"?([^\s\"]+)", path.read_text()):
                try:
                    ok = ipaddress.ip_address(value) in DOC_NET
                except ValueError:
                    ok = value.endswith(".invalid") or value in ("pve-node", "localhost")
                if not ok:
                    tree.add(path, f"ansible_host {value!r} is not a documentation value")
    vault = tree.example / "group_vars/all/vault.example.yml"
    for key, value in (load(vault) or {}).items():
        if not key.startswith("vault_homelab_") or not re.fullmatch(r"<[a-z0-9+-]+>", str(value)):
            tree.add(vault, f"{key}: not a <placeholder>")


def check_units(tree):
    """Controller unit rules the binary's shutdown depends on (cmd/controller shutdown budget)."""
    unit = tree.roles / "controller/templates/codex-controller.service.j2"
    text = unit.read_text() if unit.is_file() else ""
    if not re.search(r"(?m)^KillMode=mixed$", text):
        tree.add(unit, "the Controller unit must use KillMode=mixed")
    stop = re.search(r"(?m)^TimeoutStopSec=(\d+)$", text)
    if not stop or int(stop.group(1)) <= 60:
        tree.add(unit, "the Controller unit needs TimeoutStopSec above 60")
    env = tree.roles / "controller/templates/controller.env.j2"
    if "CODEX_CONTROLLER_AUTH_MODE=enforce" not in (env.read_text() if env.is_file() else ""):
        tree.add(env, "the Controller must run with CODEX_CONTROLLER_AUTH_MODE=enforce")


JINJA_SPAN = re.compile(r"\{\{.*?\}\}|\{%.*?%\}", re.S)
CONDITION_KEYS = ("when", "changed_when", "failed_when", "until", "that", "var")


def check_jinja_escapes(tree):
    """No backslash inside a Jinja expression or condition, after YAML parsing.

    The pinned ansible-core hands Jinja string literals through without
    processing escapes ('\\x00' stays four characters, '\\\\.' stays two
    backslashes), while plain Jinja processes them. Code that depends on
    either behaviour breaks silently on the other (F-readback-escapes:
    split('\\x00') never split, '^(127\\\\.' never matched). Write regular
    expressions with bracket classes ([.] [+] [[]), split lines with
    splitlines(), and put control characters into a variable written as a
    YAML escape outside Jinja ("\\0", "\\t").
    """
    def strings(node, key=None):
        if isinstance(node, dict):
            for k, v in node.items():
                if isinstance(k, str):
                    yield "(key)", k
                yield from strings(v, k)
        elif isinstance(node, list):
            for v in node:
                yield from strings(v, key)
        elif isinstance(node, str):
            yield key, node

    skip = {".collections", ".venv", ".downloads"}
    for path in sorted(tree.ansible.rglob("*.yml")):
        if skip.intersection(path.relative_to(tree.ansible).parts):
            continue
        for key, text in strings(load(path)):
            spans = JINJA_SPAN.findall(text)
            if key in CONDITION_KEYS and "{{" not in text and "{%" not in text:
                spans.append(text)
            for span in spans:
                if "\\" in span:
                    tree.add(path, f"backslash escape inside a Jinja expression ({key}): {span[:60]!r}")
    for path in sorted(tree.roles.rglob("*.j2")):
        for span in JINJA_SPAN.findall(path.read_text()):
            if "\\" in span:
                tree.add(path, f"backslash escape inside a Jinja expression (template): {span[:60]!r}")


PVE_MODULE_PREFIXES = ("community.proxmox.", "community.general.proxmox")


def check_tls(tree):
    """Every Proxmox VE API call verifies the certificate; no opt-out exists."""
    for path in tree.task_files():
        for task in tree.tasks(path):
            module, args = module_of(task)
            if not isinstance(args, dict):
                continue
            pve = (module or "").startswith(PVE_MODULE_PREFIXES) or (
                module == "ansible.builtin.uri" and "homelab_pve_api_url" in flat(args.get("url", "")))
            if "validate_certs" in args and args["validate_certs"] is not True:
                tree.add(path, f"task {task.get('name')!r}: TLS verification not enforced (validate_certs must be literal true)")
            if pve and (args.get("validate_certs") is not True or "ca_path" not in args):
                tree.add(path, f"task {task.get('name')!r}: Proxmox VE API call without validate_certs: true and ca_path")
    for path in sorted(tree.example.rglob("*.yml")):
        for key, value in (load(path) or {}).items():
            if re.search(r"validate_certs|insecure|skip_tls|tls_skip|no_verify", key):
                tree.add(path, f"{key}: TLS verification switch in the example inventory (verification is never optional)")
    vault = tree.example / "group_vars/all/vault.example.yml"
    if vault.is_file() and "vault_homelab_pve_controller_token" in (load(vault) or {}):
        tree.add(vault, "vault_homelab_pve_controller_token in the example vault shadows the token file proxmox.yml writes")


def check_api_disk(tree):
    """F-api-rootfs: a bare number as the proxmox module's disk is sent as rootfs=<n>,
    which Proxmox VE 9 reads as a host path (root only)."""
    for path in tree.task_files():
        for task in tree.tasks(path):
            module, args = module_of(task)
            if (module or "").endswith(".proxmox") and isinstance(args, dict) and "disk" in args:
                disk = flat(args["disk"])
                if not re.fullmatch(r"\{\{ homelab_pve_storage \}\}:\{\{[^}]+\}\}|[A-Za-z0-9_-]+:\S+", disk):
                    tree.add(path, f"task {task.get('name')!r}: disk {disk!r} is not <storage>:<GiB> (a bare size is a host path to Proxmox VE)")


def check_play_level_when(tree):
    """A `when:` on a playbook-level task is evaluated before any role it
    includes is loaded: it must not depend on a role default (F-issue-token-undefined)."""
    group_vars = set()
    for path in tree.example.rglob("group_vars/all/*.yml"):
        group_vars.update((load(path) or {}).keys())
    for path in tree.playbooks:
        for play in load(path) or []:
            if not isinstance(play, dict) or "hosts" not in play:
                continue
            known = group_vars | set((play.get("vars") or {}).keys()) | GENERATED_VARS | ADD_HOST_VARS
            if play.get("roles"):
                continue  # static roles: their defaults are loaded for the play
            for key in ("pre_tasks", "tasks"):
                for task in walk(play.get(key) or []):
                    when = task.get("when")
                    if when is not None:
                        for match in re.finditer(r"\b((?:vault_)?homelab_\w+)\b", flat(when)):
                            after = flat(when)[match.end():match.end() + 30]
                            if match.group(1) in known or re.match(r"\s*\)?\s*\|\s*default\(|\s+is\s+(?:not\s+)?defined", after):
                                continue
                            tree.add(path, f"play {play.get('name')!r}: task {task.get('name')!r}: when uses "
                                           f"{match.group(1)}, which is not defined where the condition is evaluated")
                    module, args = module_of(task)
                    if module == "ansible.builtin.set_fact" and isinstance(args, dict):
                        known.update(args)
                    if task.get("register"):
                        known.add(task["register"])


def check_logic_contracts(tree):
    """Logic whose behaviour only the harness can run, held to its reviewed
    structure here so that CI (PyYAML only) still catches a regression."""
    def tasks(relative):
        path = tree.ansible / relative
        return path, (list(walk(load(path) or [])) if path.is_file() else [])

    def named(relative, name):
        path, found = tasks(relative)
        return path, [t for t in found if t.get("name") == name]

    # verify.yml (NB-1): a skipped report must fail the run.
    path = tree.ansible / "verify.yml"
    plays = [p for p in (load(path) or []) if isinstance(p, dict)] if path.is_file() else []
    first = plays[0] if plays else {}
    first_text = flat(first.get("tasks") or [])
    if "ansible_limit is not defined" not in first_text or "homelab_verify_skip" not in first_text:
        tree.add(path, "verify.yml must start by refusing --limit and an invalid homelab_verify_skip (partial verification)")
    report = [p for p in plays if "report.yml" in flat(p)]
    if not report or "ansible.builtin.import_role" not in flat(report[0]):
        tree.add(path, "verify.yml must import the report statically (an include hides it from --start-at-task)")
    last = plays[-1] if plays else {}
    gates = [t for t in walk(last.get("tasks") or []) if "homelab_verify_result" in flat(t)]
    if last.get("tags") or not any(not t.get("tags") for t in gates) or not any(t.get("tags") == ["always"] for t in gates):
        tree.add(path, "verify.yml must end with an untagged play whose result gate exists untagged and tagged always")
    rpath, missing = named("roles/verify/tasks/report.yml", "Add a FAIL row for every component with missing checks")
    if not missing or missing[0].get("when") != "item.ran != item.expected":
        tree.add(rpath, "a component with fewer rows than expected must get a FAIL row (when: item.ran != item.expected)")
    if "homelab_verify_result" not in (rpath.read_text() if rpath.is_file() else ""):
        tree.add(rpath, "the report must record homelab_verify_result for the final gate")
    # Attempt directories (NB-3): never numbered by a count, created exclusively,
    # reused only through a receipt of the same inputs.
    for relative in ("roles/worker_image/tasks/attempt.yml", "roles/worker_image/tasks/assemble.yml",
                     "roles/build_artifacts/tasks/main.yml"):
        apath = tree.ansible / relative
        text = apath.read_text() if apath.is_file() else ""
        if re.search(r"matched\s*\+\s*1", text):
            tree.add(apath, "attempt directory numbered by a count (a deleted directory's name can come back)")
    names = []
    for relative, key in (("roles/worker_image/tasks/attempt.yml", "homelab_attempt"),
                          ("roles/worker_image/tasks/assemble.yml", "homelab_assemble_next"),
                          ("roles/build_artifacts/tasks/main.yml", "homelab_build_work"),
                          ("roles/build_artifacts/tasks/main.yml", "homelab_build_stage")):
        apath, found = tasks(relative)
        values = [module_of(t)[1].get(key) for t in found
                  if module_of(t)[0] == "ansible.builtin.set_fact" and isinstance(module_of(t)[1], dict) and key in module_of(t)[1]]
        values = [v.get("dir") if isinstance(v, dict) else v for v in values]
        if not values or not all(isinstance(v, str) and "{{ homelab_attempt_suffix }}" in v for v in values):
            tree.add(apath, f"attempt directory without the unique per-run suffix (homelab_attempt_suffix in {key})")
    for relative in ("roles/worker_image/tasks/attempt.yml", "roles/build_artifacts/tasks/main.yml"):
        apath, found = tasks(relative)
        if not any(flat(module_of(t)[1]).startswith('{"argv": ["mkdir"') and "-p" not in flat(module_of(t)[1]) for t in found):
            tree.add(apath, "attempt directory not created exclusively (mkdir without -p)")
    for relative, variable in (("roles/worker_image/tasks/attempt.yml", "reuse"),
                               ("roles/worker_image/tasks/assemble.yml", "homelab_assemble_reusable")):
        apath = tree.ansible / relative
        if "selectattr('inputs_sha256', 'equalto', homelab_wi_inputs_sha256)" not in (apath.read_text() if apath.is_file() else ""):
            tree.add(apath, f"{variable} must come only from receipts of the same inputs")
    # Queue change detection (F-queues-idempotence).
    qpath, queue = named("roles/k3s_server/tasks/objects.yml", "Apply the Controller's queues from deploy/kueue")
    changed = queue[0].get("changed_when") if queue else None
    if not isinstance(changed, str) or "item.1.resources | default([]) | length == 0" not in changed or ".spec" not in changed:
        tree.add(qpath, "the queue apply must report a change exactly when an object was absent or its spec differs")
    # CA fetch (NB-2): only when absent, only with host-key checking on, pin enforced.
    cpath = tree.roles / "homelab_common/tasks/pve_ca.yml"
    ctext = cpath.read_text() if cpath.is_file() else ""
    for needle, message in (("not homelab_pve_ca_stat.stat.exists", "the CA fetch must run only when the CA file is absent"),
                            ("'HOST_KEY_CHECKING'", "the CA fetch must require effective SSH host-key checking"),
                            ("homelab_pve_ca_hash.stat.checksum == homelab_pve_ca_sha256 | lower",
                             "the CA file must be compared with homelab_pve_ca_sha256 when it is set"),
                            ("StrictHostKeyChecking", "the CA fetch must refuse ssh arguments that disable host-key checking")):
        if needle not in ctext:
            tree.add(cpath, message)


def vault_envelope_ok(text):
    """Structure of an Ansible vault 1.1/1.2 AES256 envelope (no decryption).

    Header, then only hex lines whose concatenation decodes to three hex
    fields (salt, HMAC, ciphertext) separated by newlines.
    """
    lines = text.strip("\n").split("\n")
    if not lines or not re.fullmatch(r"\$ANSIBLE_VAULT;1\.[12];AES256(?:;[A-Za-z0-9_.-]+)?", lines[0]):
        return False
    payload = "".join(lines[1:])
    if not payload or not all(re.fullmatch(r"[0-9a-f]+", line) for line in lines[1:]):
        return False
    try:
        fields = bytes.fromhex(payload).decode("ascii").split("\n")
    except (ValueError, UnicodeDecodeError):
        return False
    return len(fields) == 3 and all(re.fullmatch(r"[0-9a-f]+", f) for f in fields)


def findings(root):
    tree = Tree(root)
    check_parse(tree)
    if tree.out:
        return tree.out
    secrets = secret_names(tree)
    check_text(tree)
    check_tasks(tree, secrets)
    check_booleans(tree)
    check_plays(tree)
    check_token_creation(tree)
    check_task_files_identity(tree)
    check_rendered_execution(tree)
    check_structure(tree)
    check_shipped_code(tree)
    check_controller_proof(tree)
    check_example(tree)
    check_units(tree)
    check_jinja_escapes(tree)
    check_tls(tree)
    check_api_disk(tree)
    check_play_level_when(tree)
    check_logic_contracts(tree)
    return tree.out
