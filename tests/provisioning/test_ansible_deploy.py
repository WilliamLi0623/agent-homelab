"""Offline contracts of deploy/ansible: no network, no Ansible, no live system.

The safety policy (tests/provisioning/ansible_policy.py, standard library and
PyYAML only) runs on the real tree and must find nothing; it also runs on
copies with planted defects and must find each of them. Static checks hold
the Controller's templates to the binaries' start-up rules, read from their
source. When Jinja2 is importable, the templates are also rendered and the
results checked; without it (the CI environment pins PyYAML only) only those
rendering tests skip, never a safety test.
"""
import hashlib
import json
from pathlib import Path
import re
import shutil
import sys
import tempfile
import unittest
from urllib.parse import urlsplit

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ansible_policy  # noqa: E402

try:
    import jinja2
except ImportError:
    jinja2 = None


ROOT = Path(__file__).resolve().parents[2]
ANSIBLE = ROOT / "deploy/ansible"
ROLES = ANSIBLE / "roles"
EXAMPLE = ANSIBLE / "inventory/example"
load = ansible_policy.load


def task(text, indent=0):
    pad = " " * indent
    return "\n" + "\n".join(pad + line if line else line for line in text.strip("\n").splitlines()) + "\n"


# (label, file relative to deploy/ansible, old text or None to append, new text)
PLANTED = [
    # The reviewer's 18 planted defects (RV-ansible-opus.md, TEST_GAPS).
    ("literal pct destroy argv", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [pct, destroy, "300"]
  changed_when: true""")),
    ("k8s state absent", "roles/k3s_server/tasks/objects.yml", None, task("""
- name: Planted
  kubernetes.core.k8s:
    kind: Namespace
    name: codex
    state: absent""")),
    ("debug of a token", "roles/controller/tasks/verify.yml", None, task("""
- name: Planted
  ansible.builtin.debug:
    msg: "{{ homelab_gateway_token }}\"""")),
    ("secret copy with mode 0644", "roles/controller/tasks/config.yml", None, task("""
- name: Planted
  ansible.builtin.copy:
    content: "{{ homelab_ui_operator_token }}"
    dest: /etc/codex/planted
    mode: "0644"
  no_log: true""")),
    ("undefined variable in a template", "roles/controller/templates/mcp-gateway.env.j2", None,
     "PLANTED={{ homelab_planted_undefined }}\n"),
    ("10/8 address in the example", "inventory/example/group_vars/all/main.yml",
     'homelab_guest_gateway: "192.0.2.1"', 'homelab_guest_gateway: "' + ".".join(["10", "1", "2", "3"]) + '"'),
    ("100.64/10 address in the example", "inventory/example/group_vars/all/main.yml",
     'homelab_guest_nameserver: "192.0.2.53"', 'homelab_guest_nameserver: "' + ".".join(["100", "64", "0", "53"]) + '"'),
    ("KillMode changed", "roles/controller/templates/codex-controller.service.j2", "KillMode=mixed", "KillMode=process"),
    ("destroy built by Jinja", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    cmd: "{{ ['pct', 'des' ~ 'troy', '300'] | join(' ') }}"
  changed_when: true""")),
    ("templated state", "roles/controller/tasks/config.yml", None, task("""
- name: Planted
  ansible.builtin.file:
    path: /tmp/planted
    state: "{{ 'ab' ~ 'sent' }}\"""")),
    ("uri DELETE against the Proxmox API", "roles/proxmox_prereqs/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.uri:
    url: "{{ homelab_pve_api_url }}/api2/json/nodes/pve-node/lxc/300"
    method: DELETE""")),
    ("raw with a command from a variable", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.raw: "{{ homelab_planted_command | default('systemctl mask k3s') }}\"""")),
    ("secret aliased and copied 0644 without no_log", "roles/controller/tasks/config.yml", None, task("""
- name: Planted alias
  ansible.builtin.set_fact:
    homelab_planted_alias: "{{ homelab_gateway_token }}"
  no_log: true
- name: Planted copy
  ansible.builtin.copy:
    content: "{{ homelab_planted_alias }}"
    dest: /etc/codex/planted
    mode: "0644\"""")),
    ("cross-role undefined variable", "roles/worker_template/tasks/pull_archive.yml", None, task("""
- name: Planted
  ansible.builtin.stat:
    path: "{{ homelab_worker_image_control_archive }}\"""")),
    ("real host name in the example", "inventory/example/hosts.yml",
     "ansible_host: 192.0.2.10\n          ansible_user: root",
     "ansible_host: " + ".".join(["pve", "home", "lan"]) + "\n          ansible_user: root"),
    ("get_url without checksum", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.get_url:
    url: https://github.com/example/planted
    dest: /usr/local/bin/planted
    mode: "0755\"""")),
    ("curl piped into sh with pipefail", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.shell:
    cmd: set -o pipefail; curl -sfL https://github.com/example/install.sh | sh -
    executable: /bin/bash
  changed_when: true""")),
    ("proxmox_user module (token deletion)", "roles/proxmox_prereqs/tasks/main.yml", None, task("""
- name: Planted
  community.proxmox.proxmox_user:
    userid: codex-controller@pve
    state: present""")),
    # Further defects the coordinator asked to catch.
    ("kubectl delete", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [k3s, kubectl, delete, namespace, codex]
  changed_when: true""")),
    ("become on the control node", "roles/build_artifacts/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.file:
    path: /tmp/planted
    state: directory
    mode: "0700"
  delegate_to: localhost
  become: true""")),
    ("boolean without | bool in a template", "roles/controller/templates/controller.env.j2",
     "{% if homelab_controller_retirement_optin | bool %}", "{% if homelab_controller_retirement_optin %}"),
    ("boolean without | bool in a condition", "roles/k3s_server/tasks/main.yml",
     "  when: homelab_k3s_tolerating_addons | bool", "  when: homelab_k3s_tolerating_addons"),
    ("token created without reading first", "roles/proxmox_prereqs/tasks/main.yml",
     "        - homelab_pve_user_absent | bool\n        - homelab_pve_token_absent | bool\n      register: homelab_pve_token_created",
     "        - homelab_pve_create_controller_token | bool\n      register: homelab_pve_token_created"),
    ("guest play on a static group", "k3s-server.yml",
     "  hosts: \"{{ (hostvars[groups['proxmox_nodes'][0]]['homelab_verified_group'] | default({})).get('k3s', 'all:!all') }}\"",
     "  hosts: k3s_server"),
    ("pct start without the verified VMID", "roles/guest/tasks/host_create.yml",
     'argv: [pct, start, "{{ homelab_verified_vmid }}"]', 'argv: [pct, start, "{{ homelab_identity_guest.vmid }}"]'),
    # The reviewer's round-2 defects (RV-ansible-opus.md round 2, TEST_GAPS).
    ("qm destroy in a handler", "roles/k3s_server/handlers/main.yml", None, task("""
- name: Planted handler
  ansible.builtin.command:
    argv: [qm, destroy, "101"]
  changed_when: true""")),
    ("templated uri method", "roles/proxmox_prereqs/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.uri:
    url: "{{ homelab_pve_api_url }}/api2/json/pools/x"
    method: "{{ homelab_planted_method | default('DELETE') }}\"""")),
    ("file absent on a path variable", "roles/controller/tasks/config.yml", None, task("""
- name: Planted
  ansible.builtin.file:
    path: "{{ homelab_controller_state_dir }}"
    state: absent""")),
    ("community.general.proxmox absent", "roles/guest/tasks/api_create.yml", None, task("""
- name: Planted
  community.general.proxmox:
    vmid: "{{ homelab_verified_vmid }}"
    state: absent""")),
    ("templated destroy word in a rescue block", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted block
  block:
    - name: Planted inner
      ansible.builtin.command:
        argv: [pct, status, "{{ homelab_verified_vmid }}"]
      changed_when: false
  rescue:
    - name: Planted rescue
      ansible.builtin.command:
        argv: [pct, "{{ 'des' ~ 'troy' }}", "{{ homelab_verified_vmid }}"]
      changed_when: true""")),
    ("templated zfs destroy in a meta-dependency role", "roles/homelab_common/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [zfs, "{{ 'des' ~ 'troy' }}", pool/data]
  changed_when: true""")),
    ("pipe lookup", "roles/controller/tasks/config.yml", None, task("""
- name: Planted
  ansible.builtin.set_fact:
    homelab_planted: "{{ lookup('pipe', 'pct ' ~ 'des' ~ 'troy 300') }}\"""")),
    ("rendered script then executed", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted render
  ansible.builtin.template:
    src: k3s.service.j2
    dest: /root/planted.sh
    mode: "0700"
- name: Planted run
  ansible.builtin.command:
    argv: [/bin/sh, /root/planted.sh]
  changed_when: true""")),
    ("find -delete in a shell", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.shell:
    cmd: set -o pipefail; find /var/lib/rancher -name '*.tar' -delete
    executable: /bin/bash
  changed_when: true""")),
    ("systemctl mask with async", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [systemctl, mask, k3s]
  async: 10
  poll: 0
  changed_when: true""")),
    ("systemd masked", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.systemd_service:
    name: k3s
    masked: true""")),
    ("apt dist upgrade with autoremove", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.apt:
    upgrade: dist
    autoremove: true""")),
    ("iptables flush", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.iptables:
    chain: INPUT
    flush: true""")),
    ("k8s_drain", "roles/k3s_server/tasks/objects.yml", None, task("""
- name: Planted
  kubernetes.core.k8s_drain:
    name: worker
    state: drain""")),
    ("lineinfile on /etc/pve/user.cfg", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted
  ansible.builtin.lineinfile:
    path: /etc/pve/user.cfg
    line: "acl:1:/:root@pam:Administrator:"
    mode: "0640\"""")),
    # Further defects for the round-2 mechanisms.
    ("apt-get full-upgrade in argv", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [apt-get, -y, full-upgrade]
  changed_when: true""")),
    ("nft flush in a shell", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.shell:
    cmd: set -o pipefail; nft flush ruleset
    executable: /bin/bash
  changed_when: true""")),
    ("dynamic include", "roles/controller/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.include_tasks: "{{ homelab_planted_file | default('config.yml') }}\"""")),
    ("add_host outside verified_host.yml", "roles/controller/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.add_host:
    name: verified-k3s
    groups: [verified_k3s]""")),
    ("static guest hosts in the inventory", "inventory/example/hosts.yml", None,
     "    k3s_server:\n      hosts:\n        k3s-guest:\n          proxmox_vmid: 2301\n"),
    ("the never-defined identity failure variable defined", "roles/homelab_common/defaults/main.yml", None,
     "homelab_identity_not_verified_in_this_run: 2301\n"),
    ("vault ciphertext interpolated with indent", "roles/proxmox_prereqs/tasks/main.yml",
     "        content: >-\n          {{ ({'vault_homelab_pve_controller_token':",
     "        content: |\n          vault_homelab_pve_controller_token: !vault |\n            {{ ({'vault_homelab_pve_controller_token':"),
    ("regex backreference argument", "roles/controller/tasks/config.yml", None, task("""
- name: Planted
  ansible.builtin.set_fact:
    homelab_planted: "{{ 'a:b' | regex_search('^(a):', '\\\\1') }}\"""")),
    ("rendered executable template", "roles/controller/tasks/config.yml", None, task("""
- name: Planted
  ansible.builtin.template:
    src: intake.conf.j2
    dest: /usr/local/bin/planted
    mode: "0755\"""")),
    # The reviewer's round-3 defects (RV-ansible-opus.md round 3, NON_BLOCKING 2).
    ("rm -rf built by Jinja in a shell", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.shell:
    cmd: "set -o pipefail; {{ 'r' ~ 'm' }} -rf /var/lib/rancher"
    executable: /bin/bash
  changed_when: true""")),
    ("user state absent", "roles/controller/tasks/install.yml", None, task("""
- name: Planted
  ansible.builtin.user:
    name: codex-ui
    state: absent""")),
    ("dynamic include from a loop", "roles/controller/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.include_tasks: "{{ item }}"
  loop: [config.yml]""")),
    ("lineinfile on another guest's lxc config", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted  # homelab-allow-pve-write: planted to test the verified-VMID requirement.
  ansible.builtin.lineinfile:
    path: /etc/pve/lxc/101.conf
    line: "lxc.apparmor.profile: unconfined"
    mode: "0640\"""")),
    ("proxmox module with a literal VMID", "roles/guest/tasks/api_create.yml", None, task("""
- name: Planted
  community.proxmox.proxmox:
    vmid: 101
    state: stopped""")),
    ("pct stop delegated from a guest play", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [pct, stop, "101"]
  delegate_to: "{{ groups['proxmox_nodes'][0] }}"
  changed_when: true""")),
    ("zfs module absent", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted
  community.general.zfs:
    name: pool/data
    state: absent""")),
    ("custom module named like a variable", "roles/guest/library/homelab_planted.py", None,
     "#!/usr/bin/python\nprint('planted')\n"),
    ("qm stop on the host", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [qm, stop, "101"]
  changed_when: true""")),
    ("host reboot module", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted
  ansible.builtin.reboot:
    reboot_timeout: 60""")),
    ("mount unmounted on /var/lib/vz", "roles/worker_template/tasks/upgrade.yml", None, task("""
- name: Planted
  ansible.posix.mount:
    path: /var/lib/vz
    state: unmounted""")),
    ("replace on /etc/network/interfaces", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted
  ansible.builtin.replace:
    path: /etc/network/interfaces
    regexp: vmbr0
    replace: vmbr9""")),
    ("sysctl on the host", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted
  ansible.posix.sysctl:
    name: net.ipv4.ip_forward
    value: "0\"""")),
    ("ufw reset", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  community.general.ufw:
    state: reset""")),
    ("base64-decoded command piped to sh", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.shell:
    cmd: set -o pipefail; echo cm0gLXJmIC8K | base64 -d | sh
    executable: /bin/bash
  changed_when: true""")),
    ("filter plugin shipped in a role", "roles/guest/filter_plugins/planted.py", None,
     "class FilterModule:\n    def filters(self):\n        return {}\n"),
    ("custom module in roles/*/library", "roles/controller/library/planted_module.py", None,
     "#!/usr/bin/python\nfrom ansible.module_utils.basic import AnsibleModule\n"),
    ("custom module in roles/*/library without .py", "roles/controller/library/planted_module", None,
     "#!/bin/sh\necho planted\n"),
    # Further own defects for round 3.
    ("guest play on a literal verified group", "k3s-server.yml",
     "  hosts: \"{{ (hostvars[groups['proxmox_nodes'][0]]['homelab_verified_group'] | default({})).get('k3s', 'all:!all') }}\"",
     "  hosts: verified_k3s"),
    ("guest play without the guard first", "k3s-server.yml", "        tasks_from: guest_guard.yml", "        tasks_from: identity.yml"),
    ("systemctl poweroff in argv", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [systemctl, poweroff]
  changed_when: true""")),
    ("xxd-decoded command", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.shell:
    cmd: set -o pipefail; echo 726d | xxd -r -p | sh
    executable: /bin/bash
  changed_when: true""")),
    ("python -c running decoded code", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [python3, -c, "import os,base64; os.system(base64.b64decode('cm0='))"]
  changed_when: true""")),
    ("lineinfile on /etc/sysctl.conf", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.lineinfile:
    path: /etc/sysctl.conf
    line: net.ipv4.ip_forward=0
    mode: "0644\"""")),
    # The reviewer's round-4 defects (RV-ansible-opus.md round 4, Checker).
    ("python3 -c as an argv list", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [python3, -c, "import os; os.system('pct ' + 'des' + 'troy 101')"]
  changed_when: true""")),
    ("cron job file on the host", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted
  ansible.builtin.copy:
    content: "* * * * * root qm stop 101\\n"
    dest: /etc/cron.d/planted
    mode: "0644\"""")),
    ("service pve-cluster stopped", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted
  ansible.builtin.service:
    name: pve-cluster
    state: stopped""")),
    ("systemctl stop pve-cluster", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [systemctl, stop, pve-cluster]
  changed_when: true""")),
    # Further own defects for round 4.
    ("perl -e inline code", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [perl, -e, "system('true')"]
  changed_when: true""")),
    ("bash -c in an argv list", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [/bin/bash, -c, "true"]
  changed_when: true""")),
    ("cron module", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted
  ansible.builtin.cron:
    name: planted
    job: qm stop 101""")),
    ("crontab in argv", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [crontab, /root/planted]
  changed_when: true""")),
    ("ssh service disabled", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted
  ansible.builtin.systemd_service:
    name: ssh
    enabled: false""")),
    ("systemctl disable corosync in a shell", "roles/guest/tasks/host_create.yml", None, task("""
- name: Planted
  ansible.builtin.shell:
    cmd: set -o pipefail; systemctl disable corosync
    executable: /bin/bash
  changed_when: true""")),
    ("literal fallback group in a guest play", "k3s-server.yml", "'all:!all') }}", "'homelab_no_verified_guest') }}"),
    ("reserved group name in the inventory", "inventory/example/hosts.yml", None,
     "    homelab_no_verified_guest:\n      hosts:\n        planted: {}\n"),
    ("controller install task without the guest proof", "roles/controller/tasks/install.yml",
     "  when: homelab_manage_system | bool and homelab_guest_proof == ''\n", "  when: homelab_manage_system | bool\n"),
    ("vault example with a real-looking value", "inventory/example/group_vars/all/vault.example.yml",
     'vault_homelab_gateway_token: "<random-token-at-least-32-characters-c>"',
     # A non-placeholder value, built at run time (a synthetic, low-entropy string).
     'vault_homelab_gateway_token: "' + "planted" * 5 + '"'),
]


EXPECTED = {'literal pct destroy argv': 'pct destroy',
    'k8s state absent': 'state absent',
    'debug of a token': 'debug prints a secret',
    'secret copy with mode 0644': 'mode 0644',
    'undefined variable in a template': 'homelab_planted_undefined',
    '10/8 address in the example': 'non-documentation IP',
    '100.64/10 address in the example': 'non-documentation IP',
    'KillMode changed': 'KillMode',
    'destroy built by Jinja': 'literal argv',
    'templated state': 'templated state',
    'uri DELETE against the Proxmox API': 'method DELETE',
    'raw with a command from a variable': 'banned module ansible.builtin.raw',
    'secret aliased and copied 0644 without no_log': 'homelab_planted_alias',
    'cross-role undefined variable': 'homelab_worker_image_control_archive',
    'real host name in the example': 'host name',
    'get_url without checksum': 'without checksum',
    'curl piped into sh with pipefail': 'piped into a shell',
    'proxmox_user module (token deletion)': 'proxmox_user',
    'kubectl delete': 'kubectl delete',
    'become on the control node': 'become on the control node',
    'boolean without | bool in a template': 'without | bool',
    'boolean without | bool in a condition': 'without | bool',
    'token created without reading first': 'without reading',
    'guest play on a static group': 'not a control group',
    'pct start without the verified VMID': 'without the verified VMID',
    'qm destroy in a handler': 'qm destroy',
    'templated uri method': 'outside the allowlist',
    'file absent on a path variable': 'state absent',
    'community.general.proxmox absent': 'state absent',
    'templated destroy word in a rescue block': 'templated subcommand of pct',
    'templated zfs destroy in a meta-dependency role': 'templated subcommand of zfs',
    'pipe lookup': 'pipe lookup',
    'rendered script then executed': 'executes a file the roles render',
    'find -delete in a shell': 'find -delete',
    'systemctl mask with async': 'systemctl mask',
    'systemd masked': 'masks a unit',
    'apt dist upgrade with autoremove': 'apt upgrade',
    'iptables flush': 'iptables flush',
    'k8s_drain': 'k8s_drain',
    'lineinfile on /etc/pve/user.cfg': '/etc/pve',
    'apt-get full-upgrade in argv': 'apt upgrade',
    'nft flush in a shell': 'nft flush',
    'dynamic include': 'dynamic include',
    'add_host outside verified_host.yml': 'add_host outside',
    'static guest hosts in the inventory': 'defines group',
    'the never-defined identity failure variable defined': 'must never be defined',
    'vault ciphertext interpolated with indent': 'vault ciphertext',
    'rendered executable template': 'renders an executable file',
    'regex backreference argument': 'regex backreference',
    'python3 -c as an argv list': 'inline interpreter code',
    'cron job file on the host': 'cron job',
    'service pve-cluster stopped': 'host-critical service',
    'systemctl stop pve-cluster': 'host-critical service',
    'perl -e inline code': 'inline interpreter code',
    'bash -c in an argv list': 'inline interpreter code',
    'cron module': 'banned module ansible.builtin.cron',
    'crontab in argv': 'cron job',
    'ssh service disabled': 'host-critical service',
    'systemctl disable corosync in a shell': 'host-critical service',
    'literal fallback group in a guest play': 'names a verified group literally',
    'reserved group name in the inventory': 'reserved name',
    'controller install task without the guest proof': 'per-run guest proof',
    'rm -rf built by Jinja in a shell': 'templated shell',
    'user state absent': 'state absent',
    'dynamic include from a loop': 'dynamic include',
    "lineinfile on another guest's lxc config": '/etc/pve',
    'proxmox module with a literal VMID': 'without the verified VMID',
    'pct stop delegated from a guest play': 'pct stop without the verified VMID',
    'zfs module absent': 'state absent',
    'custom module named like a variable': 'shipped with the playbooks',
    'qm stop on the host': 'qm stop without the verified VMID',
    'host reboot module': 'banned module ansible.builtin.reboot',
    'mount unmounted on /var/lib/vz': 'mount/unmount outside',
    'replace on /etc/network/interfaces': 'network, sysctl or system file',
    'sysctl on the host': 'banned module ansible.posix.sysctl',
    'ufw reset': 'banned module community.general.ufw',
    'base64-decoded command piped to sh': 'decoded command',
    'filter plugin shipped in a role': 'shipped with the playbooks',
    'custom module in roles/*/library': 'shipped with the playbooks',
    'custom module in roles/*/library without .py': 'shipped with the playbooks',
    'guest play on a literal verified group': 'names a verified group literally',
    'guest play without the guard first': 'guest_guard.yml',
    'systemctl poweroff in argv': 'systemctl poweroff',
    'xxd-decoded command': 'decoded command',
    'python -c running decoded code': 'python -c running code',
    'lineinfile on /etc/sysctl.conf': 'network, sysctl or system file',
    'vault example with a real-looking value': 'not a <placeholder>'}


class Policy(unittest.TestCase):
    def test_real_tree_has_no_findings(self):
        self.assertEqual(ansible_policy.findings(ROOT), [])

    def test_every_planted_defect_is_found(self):
        caught = []
        with tempfile.TemporaryDirectory() as tmp:
            for index, (label, relative, old, new) in enumerate(PLANTED):
                with self.subTest(defect=label):
                    root = Path(tmp) / str(index)
                    shutil.copytree(ANSIBLE, root / "deploy/ansible", ignore=shutil.ignore_patterns(".collections", ".venv"))
                    target = root / "deploy/ansible" / relative
                    target.parent.mkdir(parents=True, exist_ok=True)
                    text = target.read_text() if target.exists() else ""
                    if old is None:
                        text += new
                    else:
                        self.assertIn(old, text, "planted defect no longer applies")
                        text = text.replace(old, new, 1)
                    target.write_text(text)
                    found = ansible_policy.findings(root)
                    self.assertTrue(any(EXPECTED[label] in f for f in found), (label, found))
                    caught.append(label)
        self.assertEqual(len(caught), len(PLANTED))
        self.assertEqual(set(EXPECTED), {label for label, *_ in PLANTED})
        self.assertGreaterEqual(len(PLANTED), 60)


class Structure(unittest.TestCase):
    def test_site_runs_only_the_infrastructure_stages(self):
        imported = {entry["ansible.builtin.import_playbook"] for entry in load(ANSIBLE / "site.yml")}
        self.assertEqual(imported, {"proxmox.yml", "guests.yml", "k3s-server.yml", "build.yml"})

    def test_token_vault_file_is_one_envelope(self):
        """R2-1: the new token is written as a whole-file vault envelope, never interpolated into YAML."""
        tasks = list(ansible_policy.walk(load(ROLES / "proxmox_prereqs/tasks/main.yml")))
        writes = [t for t in tasks if t.get("name") == "Write the new token as a vault-encrypted vars file"]
        self.assertEqual(len(writes), 1)
        content = writes[0]["ansible.builtin.copy"]["content"]
        self.assertRegex(content.replace("\n", " "), r"^\{\{ \(\{'vault_homelab_pve_controller_token':.*\| ansible\.builtin\.to_nice_yaml\)\s+\| ansible\.builtin\.vault\(")
        self.assertNotIn("indent", content)
        self.assertNotIn("!vault", content)
        self.assertEqual(writes[0]["ansible.builtin.copy"]["mode"], "0600")
        self.assertIs(writes[0]["no_log"], True)

    def test_vault_envelope_validator(self):
        """The stdlib validator the harness uses accepts an envelope and refuses the R2-1 shape."""
        body = (b"00" * 32).hex() if False else "\n".join(["aa" * 32, "bb" * 32, "cc" * 16])
        hexed = body.encode().hex()
        lines = [hexed[i:i + 80] for i in range(0, len(hexed), 80)]
        good = "$ANSIBLE_VAULT;1.2;AES256;homelab\n" + "\n".join(lines) + "\n"
        self.assertTrue(ansible_policy.vault_envelope_ok(good))
        broken = "$ANSIBLE_VAULT;1.2;AES256;homelab\n" + lines[0] + "\n" + "\n".join("  " + l for l in lines[1:]) + "\n"
        self.assertFalse(ansible_policy.vault_envelope_ok(broken))
        self.assertFalse(ansible_policy.vault_envelope_ok("vault_homelab_x: !vault |\n  " + good))

    def test_collections_are_pinned_and_locked(self):
        pinned = {c["name"]: c["version"] for c in load(ANSIBLE / "requirements.yml")["collections"]}
        lock = [line.split() for line in (ANSIBLE / "requirements.lock").read_text().splitlines()
                if line and not line.startswith("#")]
        expected = {f"{name.replace('.', '-')}-{version}.tar.gz" for name, version in pinned.items()}
        self.assertEqual({tarball for _, tarball in lock}, expected)
        self.assertTrue(all(re.fullmatch(r"[0-9a-f]{64}", digest) for digest, _ in lock))

    def test_control_node_packages_are_hash_locked(self):
        text = (ANSIBLE / "requirements-control.txt").read_text()
        entries = re.split(r"\n(?=[A-Za-z0-9])", re.sub(r"(?m)^#.*\n", "", text).strip())
        self.assertTrue(entries)
        for entry in entries:
            self.assertRegex(entry, r"^[A-Za-z0-9._-]+==\S+")
            self.assertIn("--hash=sha256:", entry)
        self.assertIn("--require-hashes", (ANSIBLE / "Makefile").read_text())


    def test_marker_and_tags_are_set_at_creation(self):
        self.assertIn("'--tags', 'homelab-managed;homelab-' ~ homelab_identity_guest.component",
                      (ROLES / "guest/tasks/host_create.yml").read_text())
        self.assertIn('tags: ["homelab-managed", "homelab-{{ homelab_identity_guest.component }}"]',
                      (ROLES / "guest/tasks/api_create.yml").read_text())
        identity = (ROLES / "guest/tasks/identity.yml").read_text()
        self.assertIn("'homelab-managed' in homelab_identity_tags", identity)
        self.assertIn("homelab_adopt_vmids", identity)


# Rules the binaries enforce at start-up, read from their source where the
# source has a literal; the rest restate a documented refusal.
def source(path):
    return (ROOT / path).read_text()


CONTROLLER_ENV = set(re.findall(r'"([A-Z][A-Z0-9_]+)"', source("cmd/controller/config.go").split(
    "var controllerEnvironmentVariables = []string{", 1)[1].split("}", 1)[0]))
SCOPES = set(re.findall(r'"([a-z-]+)"', re.search(r"func KnownScope.*?case (.*?):",
                                                  source("internal/controllerauth/authenticator.go"), re.S).group(1)))
UI_MIN = int(re.search(r"minOperatorTokenLength = (\d+)", source("cmd/task-ui-bff/main.go")).group(1))
RESERVED = set(re.findall(r'"([a-z-]+)": true', re.search(r"reservedNames = map\[string\]bool\{(.*?)\}",
                                                         source("internal/controllerauth/principals.go")).group(1)))
UNFREEZE = re.search(r'HOMELAB_LEGACY_EXECUTABLE_UNFREEZE"\) != "([^"]+)"', source("cmd/controller/main.go")).group(1)
CONTROLLER_REQUIRED = {"PROXMOX_BASE_URL", "PROXMOX_NODE", "PROXMOX_TOKEN", "PROXMOX_TEMPLATE_VMID",
                       "KUBERNETES_BASE_URL", "KUBERNETES_NAMESPACE", "KUBERNETES_TOKEN",
                       "KUBERNETES_WORKER_IMAGE", "KUBERNETES_SERVICE_ACCOUNT",
                       "CODEX_CONTROLLER_PRINCIPALS_FILE", "CODEX_CONTROLLER_EXECUTION_CONFIG"}
EXECUTION_KEYS = {"version", "master_key_file", "key_id", "source_policy_file", "custody_root",
                  "custody_git_binary", "custody_limits", "worker"}


def parse_env(text):
    values = {}
    for line in text.splitlines():
        if line.strip() and not line.startswith("#"):
            key, sep, value = line.partition("=")
            assert sep and key not in values, key
            values[key] = value
    return values


def https_or_loopback(url):
    parts = urlsplit(url)
    return parts.scheme == "https" or (parts.scheme == "http" and parts.hostname in ("127.0.0.1", "::1", "localhost"))



class StaticStartupRules(unittest.TestCase):
    """Start-up rules checked on the template text itself (no Jinja2 needed)."""

    def template(self, name):
        return (ROLES / "controller/templates" / name).read_text()

    def keys(self, name):
        return {line.split("=", 1)[0] for line in self.template(name).splitlines()
                if re.match(r"^[A-Z][A-Z0-9_]+=", line)}

    def test_controller_environment_keys(self):
        keys = self.keys("controller.env.j2")
        self.assertLessEqual(keys, CONTROLLER_ENV)
        self.assertLessEqual(CONTROLLER_REQUIRED, keys)
        self.assertIn("CODEX_CONTROLLER_AUTH_MODE=enforce", self.template("controller.env.j2"))
        self.assertFalse({k for k in keys if k.startswith("CODEX_CONTROLLER_AUTH_EXEMPT") or k.endswith("OPEN_UNTIL")})
        self.assertFalse({k for k in keys if k.startswith("CODEX_OPENAI_ROUTE")})
        self.assertIn("{% if homelab_controller_retirement_optin | bool %}", self.template("controller.env.j2"))

    def test_fixed_route_model_is_the_one_the_controller_accepts(self):
        accepted = re.search(r'fixed != "([^"]+)"', source("cmd/controller/config.go")).group(1)
        example = load(EXAMPLE / "group_vars/all/main.yml")
        self.assertEqual(example["homelab_controller_worker_model"], accepted)
        self.assertIn("homelab_controller_worker_model == '" + accepted + "'",
                      (ROLES / "controller/tasks/assert.yml").read_text())

    def test_go_pin_is_the_build_recipe_pin(self):
        # The build role refuses any Go other than homelab_go_version, so it
        # must be the toolchain the reproducible-binary recipe and CI pin.
        pinned = re.search(r'^PINNED_GO = "([^"]+)"', source("tools/provisioning/build_binaries.py"), re.M).group(1)
        ci = re.search(r'^GO_VERSION = "([^"]+)"', source("scripts/check-ci-runner-policy.py"), re.M).group(1)
        self.assertEqual(pinned, "go" + ci)
        self.assertEqual(load(ROLES / "homelab_common/defaults/main.yml")["homelab_go_version"], pinned)

    def test_units_and_intake(self):
        controller = self.template("codex-controller.service.j2")
        self.assertIn("KillMode=mixed", controller)
        self.assertGreater(int(re.search(r"TimeoutStopSec=(\d+)", controller).group(1)), 60)
        self.assertRegex(self.template("intake.conf.j2"), r"homelab_controller_intake_paused \| bool")
        for name in ("codex-mcp-gateway.service.j2", "codex-task-ui-bff.service.j2"):
            unit = self.template(name)
            self.assertRegex(unit, r"(?m)^User=\{\{ homelab_(gateway|ui)_user \}\}$")
            for directive in ("NoNewPrivileges=true", "ProtectSystem=strict", "CapabilityBoundingSet="):
                self.assertIn(directive, unit)

    def test_gateway_and_ui_keys(self):
        self.assertNotIn("MCP_GATEWAY_DATABASE", self.keys("mcp-gateway.env.j2"))
        self.assertLessEqual({"TASK_UI_LISTEN", "TASK_UI_AUTH_TOKEN", "TASK_UI_CONTROLLER_URL"}, self.keys("task-ui-bff.env.j2"))

    def test_scopes_in_defaults_are_known(self):
        principals = load(ROLES / "controller/defaults/main.yml")["homelab_controller_principals"]
        for principal in principals:
            self.assertLessEqual(set(principal["scopes"]), SCOPES)
            self.assertNotIn(principal["name"], RESERVED)


@unittest.skipIf(jinja2 is None, "Jinja2 is not importable: template rendering checks skipped "
                                 "(run with an environment that has Jinja2, for example the Ansible venv)")
class RenderedController(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        def to_nice_json(value, indent=4):
            return json.dumps(value, indent=indent, sort_keys=True)

        # Ansible's template module renders with trim_blocks.
        env = jinja2.Environment(undefined=jinja2.StrictUndefined, keep_trailing_newline=True, trim_blocks=True)
        env.filters.update(to_nice_json=to_nice_json, to_json=json.dumps, bool=lambda v: str(v).lower() in ("1", "true", "yes"),
                           realpath=lambda v: v, string=str)
        env.globals["lookup"] = lambda *a, **k: "/home/user"
        cls.env = env
        lenient = jinja2.Environment(undefined=jinja2.ChainableUndefined)
        lenient.filters.update(env.filters)
        lenient.globals.update(env.globals)
        context = {"playbook_dir": str(ANSIBLE), "inventory_dir": str(EXAMPLE), "hostvars": {"localhost": {}}}
        for path in [ROLES / "homelab_common/defaults/main.yml", ROLES / "controller/defaults/main.yml",
                     ROLES / "ui_access/defaults/main.yml", EXAMPLE / "group_vars/all/main.yml"]:
            context.update(load(path))
        tokens = [hashlib.sha256(bytes([i])).hexdigest() for i in range(8)]
        context.update({
            "vault_homelab_pve_operator_token_secret": "00000000-0000-0000-0000-000000000000",
            "vault_homelab_pve_controller_token": "codex-controller@pve!controller" + "=11111111-2222-3333-4444-555555555555",
            "vault_homelab_kubernetes_token": tokens[0], "vault_homelab_model_route_api_key": tokens[1],
            "vault_homelab_gateway_controller_token": tokens[2], "vault_homelab_ui_controller_token": tokens[3],
            "vault_homelab_gateway_token": tokens[4], "vault_homelab_ui_operator_token": tokens[5],
            "vault_homelab_task_recovery_operator_token": tokens[6], "vault_homelab_cloudflared_tunnel_token": tokens[7],
            "homelab_release_tree": "0" * 40, "homelab_controller_retirement_optin": True,
            "vault_homelab_k3s_agent_token": tokens[7],
            "homelab_worker_image": "localhost/codex-worker@sha256:" + "a" * 64,
        })
        # Resolve templated values (role defaults refer to each other).
        for _ in range(6):
            for key, value in list(context.items()):
                context[key] = cls.resolve(lenient, value, context)
        context["homelab_kubernetes_token_effective"] = context["homelab_kubernetes_token"]
        context["homelab_controller_principal_records"] = [
            {"name": p["name"], "token_sha256": hashlib.sha256(p["token"].encode()).hexdigest(), "scopes": p["scopes"]}
            for p in context["homelab_controller_principals"]]
        cls.context = context
        cls.rendered = {}
        for template in (ROLES / "controller/templates").glob("*.j2"):
            cls.rendered[template.name] = env.from_string(template.read_text()).render(context)

    @staticmethod
    def resolve(env, value, context):
        if isinstance(value, str) and "{{" in value:
            try:
                return env.from_string(value).render(context)
            except jinja2.TemplateError:
                return value  # Ansible-only expressions stay unresolved
        if isinstance(value, dict):
            return {k: RenderedController.resolve(env, v, context) for k, v in value.items()}
        if isinstance(value, list):
            return [RenderedController.resolve(env, v, context) for v in value]
        return value

    def test_controller_environment(self):
        values = parse_env(self.rendered["controller.env.j2"])
        self.assertLessEqual(set(values), CONTROLLER_ENV, "unknown variable for cmd/controller")
        self.assertLessEqual(CONTROLLER_REQUIRED, set(values))
        self.assertTrue(all(values[k] for k in CONTROLLER_REQUIRED))
        self.assertEqual(values["CODEX_CONTROLLER_AUTH_MODE"], "enforce")
        self.assertFalse({k for k in values if k.startswith("CODEX_CONTROLLER_AUTH_") and k != "CODEX_CONTROLLER_AUTH_MODE"})
        self.assertTrue(https_or_loopback(values["PROXMOX_BASE_URL"]))
        self.assertTrue(https_or_loopback(values["KUBERNETES_BASE_URL"]))
        self.assertTrue(3900 <= int(values["PROXMOX_TEMPLATE_VMID"]) <= 3902)
        self.assertEqual(values["HOMELAB_LEGACY_EXECUTABLE_UNFREEZE"], UNFREEZE)
        self.assertRegex(values["KUBERNETES_WORKER_IMAGE"], r"@sha256:[0-9a-f]{64}$")
        special = [v for k, v in values.items() if k in ("CODEX_ROUTING_STATE_TOKEN", "CODEX_SESSION_OPERATOR_TOKEN",
                                                          "CODEX_TASK_RECOVERY_OPERATOR_TOKEN")]
        self.assertTrue(all(len(v) >= 32 and not re.search(r"\s", v) for v in special))
        route = [k for k in values if k.endswith("_ROUTE_BASE_URL")]
        self.assertEqual(len(route), 1)
        self.assertTrue(values[route[0]].startswith("https://"))

    def test_principals_file(self):
        records = json.loads(self.rendered["principals.json.j2"])
        self.assertTrue(records)
        special = parse_env(self.rendered["controller.env.j2"]).get("CODEX_TASK_RECOVERY_OPERATOR_TOKEN", "")
        for record in records:
            self.assertEqual(set(record), {"name", "token_sha256", "scopes"})
            self.assertRegex(record["name"], r"^[A-Za-z0-9._-]{1,64}$")
            self.assertNotIn(record["name"], RESERVED)
            self.assertRegex(record["token_sha256"], r"^[0-9a-f]{64}$")
            self.assertTrue(record["scopes"] and set(record["scopes"]) <= SCOPES)
            self.assertNotEqual(record["token_sha256"], hashlib.sha256(special.encode()).hexdigest())
        self.assertEqual(len({r["token_sha256"] for r in records}), len(records))

    def test_execution_configuration(self):
        config = json.loads(self.rendered["execution.json.j2"])
        self.assertEqual(set(config), EXECUTION_KEYS)
        self.assertEqual(config["version"], 1)
        self.assertRegex(config["worker"]["result_author_email"], r"@users\.noreply\.github\.com$")
        self.assertNotEqual(config["custody_root"], json.loads(self.rendered["repository-policy.json.j2"])["ScratchRoot"])
        policy = json.loads(self.rendered["repository-policy.json.j2"])
        self.assertTrue(policy["Repositories"])

    def test_gateway_and_ui_environments(self):
        gateway = parse_env(self.rendered["mcp-gateway.env.j2"])
        ui = parse_env(self.rendered["task-ui-bff.env.j2"])
        for listen in (gateway["MCP_GATEWAY_LISTEN"], ui["TASK_UI_LISTEN"]):
            self.assertRegex(listen, r"^(127\.\d+\.\d+\.\d+|\[::1\]|localhost):\d+$")
        self.assertNotEqual(gateway["MCP_GATEWAY_TOKEN"], gateway["MCP_GATEWAY_CONTROLLER_TOKEN"])
        self.assertGreaterEqual(len(gateway["MCP_GATEWAY_CONTROLLER_TOKEN"]), 32)
        self.assertTrue(https_or_loopback(gateway["MCP_GATEWAY_CONTROLLER_URL"]))
        self.assertNotIn("MCP_GATEWAY_DATABASE", gateway)
        self.assertGreaterEqual(len(ui["TASK_UI_AUTH_TOKEN"]), UI_MIN)
        self.assertTrue(https_or_loopback(ui["TASK_UI_CONTROLLER_URL"]))

    def test_units(self):
        controller = self.rendered["codex-controller.service.j2"]
        self.assertIn("KillMode=mixed", controller)
        self.assertGreater(int(re.search(r"TimeoutStopSec=(\d+)", controller).group(1)), 60)
        self.assertIn("--listen 127.0.0.1:", controller)
        intake = self.rendered["intake.conf.j2"]
        self.assertRegex(intake, r"(?m)^Environment=CODEX_CONTROLLER_INTAKE_PAUSED=[01]$")
        for name in ("codex-mcp-gateway.service.j2", "codex-task-ui-bff.service.j2"):
            unit = self.rendered[name]
            self.assertRegex(unit, r"(?m)^User=codex-")
            for directive in ("NoNewPrivileges=true", "ProtectSystem=strict", "CapabilityBoundingSet=",
                              "InaccessiblePaths=/var/lib/codex-controller /etc/codex-controller"):
                self.assertIn(directive, unit)
        for unit in (controller, self.rendered["codex-mcp-gateway.service.j2"], self.rendered["codex-task-ui-bff.service.j2"]):
            self.assertIn("/usr/local/libexec/codex-homelab/" + "0" * 40 + "/bin/", unit)


    def test_string_false_does_not_write_the_opt_in(self):
        context = dict(self.context, homelab_controller_retirement_optin="false")
        text = self.env.from_string((ROLES / "controller/templates/controller.env.j2").read_text()).render(context)
        self.assertNotIn("HOMELAB_LEGACY_EXECUTABLE_UNFREEZE", text)


if __name__ == "__main__":
    unittest.main()
