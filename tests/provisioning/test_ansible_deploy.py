"""Offline contracts of deploy/ansible: no network, no live system.

The safety policy (tests/provisioning/ansible_policy.py, standard library and
PyYAML only) runs on the real tree and must find nothing; it also runs on
copies with planted defects and must find each of them. Static checks hold
the Controller's templates to the binaries' start-up rules, read from their
source, and hold the playbooks to the fixes of the 2026-12-13 scratch
deployment (one test per finding, named after it).

Two groups need more than PyYAML and skip with a message otherwise (the CI
environment pins PyYAML only; a skip is never a safety test):
- RenderedController renders the Controller's templates with plain Jinja2;
- AnsibleRendering is HARNESS-ONLY: it renders the playbooks' own Jinja
  expressions with the installed ansible-core (run it from the venv of
  deploy/ansible/requirements-control.txt, ansible-core 2.21.7), because the
  escape handling it guards against is ansible-core's, and a pure-Python
  imitation of it would not be honest; the pure-Python policy instead bans
  every backslash inside Jinja expressions. CollectionArguments also needs
  community.proxmox (ANSIBLE_COLLECTIONS_PATH or deploy/ansible/.collections).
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

try:
    from ansible.parsing.dataloader import DataLoader
    from ansible.template import Templar, trust_as_template
except ImportError:
    Templar = None

import base64
import importlib.util
import io
import os
import tarfile


ROOT = Path(__file__).resolve().parents[2]
ANSIBLE = ROOT / "deploy/ansible"
ROLES = ANSIBLE / "roles"
EXAMPLE = ANSIBLE / "inventory/example"
load = ansible_policy.load
flat = ansible_policy.flat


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
    # The 2026-12-13 scratch deployment's findings (one planted defect per rule).
    ("backslash escape in a folded split", "roles/controller/tasks/verify.yml",
     ".split(homelab_nul)", ".split('\\x00')"),
    ("escaped regex in a condition", "roles/k3s_server/tasks/main.yml",
     "match('^v1[.][0-9]+[.][0-9]+[+]k3s[0-9]+$')", "match('^v1\\.[0-9]+\\.[0-9]+\\+k3s[0-9]+$')"),
    ("backslash in a template expression", "roles/controller/templates/mcp-gateway.env.j2", None,
     "# {{ 'a' ~ '\\n' }}\n"),
    ("YAML-escaped backslash that reaches Jinja", "roles/controller/tasks/config.yml", None, task("""
- name: Planted
  ansible.builtin.set_fact:
    homelab_planted: "{{ 'a.b' | regex_search('a\\\\.b') }}\"""")),
    ("splitlines replaced by a split on an escaped newline", "roles/worker_template/tasks/upgrade.yml",
     "(homelab_up_conf_raw.content | b64decode).splitlines()", "(homelab_up_conf_raw.content | b64decode).split('\\n')"),
    ("validate_certs false", "roles/proxmox_prereqs/tasks/main.yml",
     "    validate_certs: true\n    ca_path", "    validate_certs: false\n    ca_path"),
    ("Proxmox module without ca_path", "roles/verify/tasks/api.yml",
     '    ca_path: "{{ homelab_pve_ca_file | default(omit, true) }}"\n', ""),
    ("TLS switch in the example", "inventory/example/group_vars/all/main.yml", None,
     "homelab_pve_validate_certs: false\n"),
    ("Controller token in the example vault", "inventory/example/group_vars/all/vault.example.yml", None,
     'vault_homelab_pve_controller_token: "<controller-token>"\n'),
    ("bare disk size on the API path", "roles/guest/tasks/api_create.yml",
     'disk: "{{ homelab_pve_storage }}:{{ homelab_identity_guest.disk_gib | int }}"',
     'disk: "{{ homelab_identity_guest.disk_gib | string }}"'),
    ("role default in a play-level when", "controller.yml",
     "        tasks_from: controller_token.yml\n",
     "        tasks_from: controller_token.yml\n      when: homelab_k3s_issue_controller_token | bool\n"),
    # Review RV-ansiblefix (NB-1, NB-2, NB-3, NB-5, NB-6 and the reviewer's missed defects).
    ("curl -k in argv", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [curl, -k, -o, /root/planted, "https://192.0.2.10:8006/pve-root-ca.pem"]
  changed_when: true""")),
    ("curl --insecure in a shell", "roles/homelab_common/tasks/pve_ca.yml", None, task("""
- name: Planted
  ansible.builtin.shell:
    cmd: set -o pipefail; curl --insecure -s https://192.0.2.10:8006/ | head -1
    executable: /bin/bash
  changed_when: false""")),
    ("wget --no-check-certificate", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [wget, --no-check-certificate, -O, /root/planted, "https://192.0.2.10/x"]
  changed_when: true""")),
    ("git http.sslVerify false", "roles/build_artifacts/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [git, -c, http.sslVerify=false, -C, /tmp, fetch]
  changed_when: true""")),
    ("GIT_SSL_NO_VERIFY in the environment", "roles/build_artifacts/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [git, -C, /tmp, fetch]
  environment:
    GIT_SSL_NO_VERIFY: "1"
  changed_when: true""")),
    ("PYTHONHTTPSVERIFY=0 in the environment", "roles/worker_image/tasks/build.yml", None, task("""
- name: Planted
  ansible.builtin.command:
    argv: [python3, -I, /tmp/planted.py]
  environment:
    PYTHONHTTPSVERIFY: "0"
  changed_when: true""")),
    ("get_url with validate_certs no", "roles/k3s_server/tasks/main.yml", None, task("""
- name: Planted
  ansible.builtin.get_url:
    url: https://github.com/example/planted
    dest: /root/planted
    checksum: "sha256:0000000000000000000000000000000000000000000000000000000000000000"
    mode: "0600"
    validate_certs: no""")),
    ("host_key_checking off in ansible.cfg", "ansible.cfg", "[defaults]\n", "[defaults]\nhost_key_checking = False\n"),
    ("StrictHostKeyChecking=no in the inventory", "inventory/example/hosts.yml",
     "          ansible_user: root", "          ansible_user: root\n          ansible_ssh_common_args: -o StrictHostKeyChecking=no"),
    ("UserKnownHostsFile=/dev/null in the inventory", "inventory/example/hosts.yml",
     "          ansible_user: root", "          ansible_user: root\n          ansible_ssh_common_args: -o UserKnownHostsFile=/dev/null"),
    ("host-key checking variable off in group_vars", "inventory/example/group_vars/all/main.yml", None,
     "ansible_host_key_checking: false\n"),
    ("CA fetch without the host-key assert", "roles/homelab_common/tasks/pve_ca.yml",
     "      - lookup('ansible.builtin.config', 'HOST_KEY_CHECKING') | bool\n", ""),
    ("CA fetch even when the file exists", "roles/homelab_common/tasks/pve_ca.yml",
     "    - not homelab_pve_ca_stat.stat.exists\n", ""),
    ("CA pin not compared", "roles/homelab_common/tasks/pve_ca.yml",
     "homelab_pve_ca_hash.stat.checksum == homelab_pve_ca_sha256 | lower", "true"),
    ("missing rows FAIL only when none ran", "roles/verify/tasks/report.yml",
     "  when: item.ran != item.expected", "  when: item.ran == 0"),
    ("report included dynamically", "verify.yml",
     "    - name: PASS/FAIL table\n      ansible.builtin.import_role:", "    - name: PASS/FAIL table\n      ansible.builtin.include_role:"),
    ("final gate only tagged verify", "verify.yml",
     "- name: Verification result\n  hosts: proxmox_api\n  gather_facts: false\n",
     "- name: Verification result\n  hosts: proxmox_api\n  gather_facts: false\n  tags: [verify]\n"),
    ("verification without the limit refusal", "verify.yml", "          - ansible_limit is not defined\n", ""),
    ("attempt numbered by a count", "roles/worker_image/tasks/attempt.yml",
     "{{ homelab_attempt_name }}-{{ homelab_attempt_suffix }}", "{{ homelab_attempt_name }}-{{ homelab_attempt_dirs.matched + 1 }}"),
    ("attempt directory created non-exclusively", "roles/worker_image/tasks/attempt.yml",
     'argv: [mkdir, -m, "0700", --, "{{ homelab_attempt.dir }}"]', 'argv: [mkdir, -p, -m, "0700", --, "{{ homelab_attempt.dir }}"]'),
    ("attempt reused from a receipt of other inputs", "roles/worker_image/tasks/attempt.yml",
     " | selectattr('inputs_sha256', 'equalto', homelab_wi_inputs_sha256)", ""),
    ("assembly numbered by a count", "roles/worker_image/tasks/assemble.yml",
     "{{ homelab_assemble_name }}-{{ homelab_attempt_suffix }}", "{{ homelab_assemble_name }}-1"),
    ("build attempt numbered by a count", "roles/build_artifacts/tasks/main.yml",
     "{{ homelab_build_tree }}-{{ homelab_attempt_suffix }}\"\n        homelab_build_stage",
     "{{ homelab_build_tree }}-1\"\n        homelab_build_stage"),
    ("queue changed_when false", "roles/k3s_server/tasks/objects.yml",
     "      changed_when: >-\n        item.1.resources | default([]) | length == 0\n        or (item.1.resources[0].spec | default({})) != (homelab_kueue_queue_applied.result.spec | default({}))\n",
     "      changed_when: false\n"),
    ("escape inside a set_fact key", "roles/controller/tasks/config.yml", None, task("""
- name: Planted
  ansible.builtin.set_fact:
    "{{ 'homelab_planted' ~ '\\\\x41' }}": true""")),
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
    'vault example with a real-looking value': 'not a <placeholder>',
    'backslash escape in a folded split': 'backslash escape inside a Jinja expression',
    'escaped regex in a condition': 'backslash escape inside a Jinja expression',
    'backslash in a template expression': 'backslash escape inside a Jinja expression',
    'YAML-escaped backslash that reaches Jinja': 'backslash escape inside a Jinja expression',
    'splitlines replaced by a split on an escaped newline': 'backslash escape inside a Jinja expression',
    'validate_certs false': 'TLS verification not enforced',
    'Proxmox module without ca_path': 'without validate_certs: true and ca_path',
    'TLS switch in the example': 'TLS verification switch',
    'Controller token in the example vault': 'shadows the token file',
    'bare disk size on the API path': 'is not <storage>:<GiB>',
    'role default in a play-level when': 'not defined where the condition is evaluated',
    'curl -k in argv': 'TLS verification disabled (curl',
    'curl --insecure in a shell': 'TLS verification disabled (curl',
    'wget --no-check-certificate': 'TLS verification disabled (wget',
    'git http.sslVerify false': 'TLS verification disabled (git',
    'GIT_SSL_NO_VERIFY in the environment': 'TLS verification disabled (GIT_SSL_NO_VERIFY)',
    'PYTHONHTTPSVERIFY=0 in the environment': 'TLS verification disabled (PYTHONHTTPSVERIFY=0)',
    'get_url with validate_certs no': 'TLS verification',
    'host_key_checking off in ansible.cfg': 'SSH host-key checking disabled',
    'StrictHostKeyChecking=no in the inventory': 'SSH host-key checking disabled',
    'UserKnownHostsFile=/dev/null in the inventory': 'SSH host-key checking disabled',
    'host-key checking variable off in group_vars': 'SSH host-key checking disabled',
    'CA fetch without the host-key assert': 'require effective SSH host-key checking',
    'CA fetch even when the file exists': 'only when the CA file is absent',
    'CA pin not compared': 'compared with homelab_pve_ca_sha256',
    'missing rows FAIL only when none ran': 'fewer rows than expected must get a FAIL row',
    'report included dynamically': 'import the report statically',
    'final gate only tagged verify': 'untagged play whose result gate',
    'verification without the limit refusal': 'refusing --limit',
    'attempt numbered by a count': 'numbered by a count',
    'attempt directory created non-exclusively': 'not created exclusively',
    'attempt reused from a receipt of other inputs': 'only from receipts of the same inputs',
    'assembly numbered by a count': 'unique per-run suffix',
    'build attempt numbered by a count': 'unique per-run suffix',
    'queue changed_when false': 'exactly when an object was absent or its spec differs',
    'escape inside a set_fact key': 'backslash escape inside a Jinja expression'}


class Policy(unittest.TestCase):
    def test_real_tree_has_no_findings(self):
        self.assertEqual(ansible_policy.findings(ROOT), [])

    def test_every_planted_defect_is_found(self):
        caught = []
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "tree"
            shutil.copytree(ANSIBLE, root / "deploy/ansible", ignore=shutil.ignore_patterns(".collections", ".venv"))
            for label, relative, old, new in PLANTED:
                with self.subTest(defect=label):
                    target = root / "deploy/ansible" / relative
                    existed = target.exists()
                    original = target.read_bytes() if existed else None
                    created_dirs = []
                    parent = target.parent
                    while not parent.exists():
                        created_dirs.append(parent)
                        parent = parent.parent
                    try:
                        target.parent.mkdir(parents=True, exist_ok=True)
                        text = original.decode("utf-8") if existed else ""
                        if old is None:
                            text += new
                        else:
                            self.assertIn(old, text, "planted defect no longer applies")
                            text = text.replace(old, new, 1)
                        target.write_text(text, encoding="utf-8")
                        found = ansible_policy.findings(root)
                        self.assertTrue(any(EXPECTED[label] in f for f in found), (label, found))
                        caught.append(label)
                    finally:
                        if existed:
                            target.write_bytes(original)
                        else:
                            if target.exists():
                                target.unlink()
                            for d in created_dirs:
                                if d.exists():
                                    d.rmdir()
        self.assertEqual(len(caught), len(PLANTED))
        self.assertEqual(set(EXPECTED), {label for label, *_ in PLANTED})
        self.assertGreaterEqual(len(PLANTED), 123)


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



# --- The 2026-12-13 scratch deployment (one test per finding) ---------------

def tasks_of(relative):
    return list(ansible_policy.walk(load(ANSIBLE / relative) or []))


def named(relative, name):
    found = [t for t in tasks_of(relative) if t.get("name") == name]
    assert len(found) == 1, (relative, name, len(found))
    return found[0]


def load_tool(name):
    spec = importlib.util.spec_from_file_location(name, ROOT / "tools/provisioning" / (name + ".py"))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class ScratchDeploymentFindings(unittest.TestCase):
    """Static contracts, PyYAML only (they run in CI)."""

    def test_f_pve_ca_every_api_call_verifies_with_a_ca_file(self):
        common = load(ROLES / "homelab_common/defaults/main.yml")
        self.assertEqual(common["homelab_pve_ca_file"], "")
        example = load(EXAMPLE / "group_vars/all/main.yml")
        self.assertNotIn("homelab_pve_validate_certs", example)
        self.assertTrue(example["homelab_pve_ca_file"])
        for playbook in ("proxmox.yml", "guests.yml", "verify.yml"):
            # The first play, after verify.yml's scope guard.
            first = [p for p in load(ANSIBLE / playbook) if p.get("name") != "Refuse a partial verification"][0]
            self.assertEqual(first["hosts"], "proxmox_nodes")
            self.assertEqual(first["tags"], ["always"])
            self.assertEqual(first["tasks"][0]["ansible.builtin.include_role"]["tasks_from"], "pve_ca.yml")
        ca = tasks_of("roles/homelab_common/tasks/pve_ca.yml")
        fetch = [t for t in ca if t.get("ansible.builtin.slurp")]
        self.assertEqual(fetch[0]["ansible.builtin.slurp"]["src"], "/etc/pve/pve-root-ca.pem")
        write = [t for t in ca if t.get("ansible.builtin.copy")][0]
        self.assertIs(write["ansible.builtin.copy"]["force"], False)

    def test_f_api_rootfs_disk_names_its_storage(self):
        create = named("roles/guest/tasks/api_create.yml", "Create the guest with its ownership tags")
        self.assertEqual(create["community.proxmox.proxmox"]["disk"],
                         "{{ homelab_pve_storage }}:{{ homelab_identity_guest.disk_gib | int }}")

    def test_f_k3s_readyz_asks_as_the_admin(self):
        main = tasks_of("roles/k3s_server/tasks/main.yml")
        self.assertFalse([t for t in main if "readyz" in flat(t.get("ansible.builtin.uri", ""))])
        wait = named("roles/k3s_server/tasks/main.yml", "Wait until the API server is ready")
        self.assertEqual(wait["ansible.builtin.command"]["argv"],
                         ["/usr/local/bin/k3s", "kubectl", "--kubeconfig", "{{ homelab_k3s_kubeconfig }}", "get", "--raw=/readyz"])
        self.assertIn("stdout == 'ok'", wait["until"])

    def test_f_kueue_queues_are_applied_after_a_mandatory_wait(self):
        objects = "roles/k3s_server/tasks/objects.yml"
        wait = named(objects, "Wait for the Kueue controller")
        self.assertEqual(wait.get("when"), "not ansible_check_mode")
        queues = [t for t in tasks_of(objects) if t.get("name") == "Apply the Controller's queues"][0]
        # Only the API's existence (and only in check mode) may gate the queues,
        # never the number of existing queue objects.
        self.assertNotIn("resources", flat(queues["when"]))
        self.assertIn("not ansible_check_mode or homelab_kueue_api.api_found", queues["when"])

    def test_f_kueue_taint_manager_gets_the_renderers_toleration(self):
        renderer = load_tool("render_k3s_addons")
        defaults = load(ROLES / "k3s_server/defaults/main.yml")
        self.assertEqual(defaults["homelab_k3s_control_toleration"], renderer.TOLERATION)
        toleration = renderer.TOLERATION
        self.assertIn(f"{toleration['key']}={toleration['value']}:{toleration['effect']}",
                      defaults["homelab_k3s_server_config"]["node-taint"])
        apply = [t for t in tasks_of("roles/k3s_server/tasks/objects.yml")
                 if t.get("name", "").startswith("Apply the Kueue manifest")][0]
        self.assertIn("homelab_k3s_control_toleration", apply["vars"]["homelab_kueue_documents"])
        self.assertEqual(apply["kubernetes.core.k8s"]["definition"], "{{ homelab_kueue_documents }}")

    def test_f_queues_idempotence_change_means_a_spec_change(self):
        apply = named("roles/k3s_server/tasks/objects.yml", "Apply the Controller's queues from deploy/kueue")
        self.assertIn("item.1.resources | default([]) | length == 0", apply["changed_when"])
        self.assertIn(".spec", apply["changed_when"])

    def test_f_release_tree_comes_from_the_build_receipt(self):
        common = load(ROLES / "homelab_common/defaults/main.yml")
        self.assertIn("homelab_release_receipt_file", common["homelab_release_tree"])
        receipt = named("roles/build_artifacts/tasks/main.yml", "Write the release receipt")
        self.assertEqual(receipt["ansible.builtin.copy"]["dest"], "{{ homelab_release_receipt_file }}")
        for relative in ("roles/worker_image/tasks/build.yml", "roles/controller/tasks/assert.yml"):
            task = named(relative, "Require a built release (build.yml writes its receipt)")
            self.assertIn("homelab_release_receipt_file", task["ansible.builtin.assert"]["fail_msg"])

    def test_f_build_is_published_only_complete(self):
        build = tasks_of("roles/build_artifacts/tasks/main.yml")
        publish = named("roles/build_artifacts/tasks/main.yml", "Publish the complete build as <artifact root>/<tree>")
        self.assertEqual(publish["ansible.builtin.command"]["argv"][:3], ["mv", "--no-target-directory", "--"])
        order = [t.get("name") for t in build]
        self.assertLess(order.index("Write the build manifest (the completion receipt of the build)"),
                        order.index("Publish the complete build as <artifact root>/<tree>"))

    def test_f_gcc12_symlink_build_root_hashes_regular_files_of_a_bookworm_base(self):
        rootfs = load_tool("worker_image_rootfs")
        derive = load_tool("worker_image_derive")
        hashed = load(ROLES / "worker_image/defaults/main.yml")["homelab_worker_image_build_root_sha256"]

        def layer(entries):
            buffer = io.BytesIO()
            with tarfile.open(fileobj=buffer, mode="w", format=tarfile.PAX_FORMAT) as archive:
                for name, kind, value in entries:
                    member = tarfile.TarInfo(name)
                    if kind == "dir":
                        member.type, member.mode = tarfile.DIRTYPE, 0o755
                        archive.addfile(member)
                    elif kind == "link":
                        member.type, member.linkname, member.mode = tarfile.SYMTYPE, value, 0o777
                        archive.addfile(member)
                    else:
                        member.size, member.mode = len(value), 0o755
                        archive.addfile(member, io.BytesIO(value))
            return buffer.getvalue()

        # Debian bookworm amd64: usr/bin/gcc-12 is a symbolic link to the real driver.
        raw = layer([("usr", "dir", None), ("usr/bin", "dir", None),
                     ("usr/bin/x86_64-linux-gnu-gcc-12", "file", b"synthetic compiler driver"),
                     ("usr/bin/gcc-12", "link", "x86_64-linux-gnu-gcc-12")])
        config = derive.encoded({"architecture": "amd64", "os": "linux", "config": {},
                                 "rootfs": {"type": "layers", "diff_ids": [derive.digest(raw)]}})
        manifest = derive.encoded({"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
                                   "config": {"mediaType": "application/vnd.oci.image.config.v1+json",
                                              "digest": derive.digest(config), "size": len(config)},
                                   "layers": [{"mediaType": "application/vnd.oci.image.layer.v1.tar",
                                               "digest": derive.digest(raw), "size": len(raw)}]})
        with tempfile.TemporaryDirectory() as directory:
            archive = Path(directory) / "base.tar"
            with tarfile.open(archive, "w") as out:
                derive.add_bytes(out, "index.json", derive.encoded({"schemaVersion": 2, "manifests": [
                    {"mediaType": "application/vnd.oci.image.manifest.v1+json",
                     "digest": derive.digest(manifest), "size": len(manifest)}]}))
                for blob in (config, manifest, raw):
                    derive.add_bytes(out, "blobs/sha256/" + derive.digest(blob)[7:], blob)
            result = rootfs.assemble_rootfs(archive, derive.digest(manifest), Path(directory) / "root-1", 1, hashed)
            self.assertEqual(result["sha256"][hashed[0]], hashlib.sha256(b"synthetic compiler driver").hexdigest())
            # The root cause: the rootfs tool hashes no final symbolic link (kept).
            with self.assertRaises(ValueError):
                rootfs.assemble_rootfs(archive, derive.digest(manifest), Path(directory) / "root-2", 1, ["usr/bin/gcc-12"])

    def test_f_derive_receipt_and_f_partial_output_steps_finish_with_receipts(self):
        build = "roles/worker_image/tasks/build.yml"
        tool_tasks = [t for t in tasks_of(build) if "worker_image_layers.py" in flat(t.get("ansible.builtin.command", ""))
                      or "worker_image_derive.py" in flat(t.get("ansible.builtin.command", ""))]
        self.assertTrue(tool_tasks)
        for task in tool_tasks:
            self.assertNotIn("creates", task["ansible.builtin.command"], task.get("name"))
        blocks = [t for t in tasks_of(build) if "block" in t and t.get("when") == "homelab_attempt.reuse is not mapping"]
        self.assertEqual(len(blocks), 4)  # Git build, Git layer, worker layer, derived image
        for block in blocks:
            receipt = block["block"][-1]["ansible.builtin.copy"]
            self.assertEqual(receipt["dest"], "{{ homelab_attempt.dir }}.json")
            self.assertIs(receipt["force"], False)
        derived = [t for t in tasks_of(build) if t.get("name") == "B7 write the completion receipt of the derived image"][0]
        self.assertIn("homelab_wi_derive.stdout | from_json", derived["ansible.builtin.copy"]["content"])

    def test_f_pin_mnt_inspection_mount_point_is_created(self):
        create = named("roles/worker_image/tasks/pin.yml",
                       "A1 create the record directory and the inspection mount point on the K3s server")
        self.assertIn("{{ homelab_wi_k3s }}/mnt", create["loop"])
        mount = named("roles/worker_image/tasks/pin.yml", "A2d mount the image read-only")
        self.assertEqual(mount["ansible.builtin.command"]["argv"][-1], "{{ homelab_wi_k3s }}/mnt")

    def test_f_selftest_policy_and_f_mirror_bare(self):
        mirror = load(ROLES / "worker_image/defaults/main.yml")["homelab_worker_image_mirror_path"]
        self.assertIn("'" + mirror.lstrip("/") + "'", (ROOT / "tools/provisioning/worker_image_layers.py").read_text())
        example = load(EXAMPLE / "group_vars/all/main.yml")
        for repository in example["homelab_worker_repositories"].values():
            self.assertEqual(repository, {"Transport": "file", "Location": mirror, "AllowFile": True})
        bare = named("roles/worker_image/tasks/build.yml", "Require a bare mirror source")
        self.assertIn("git clone --bare", bare["ansible.builtin.assert"]["fail_msg"])

    def test_f_image_vars_example_lists_every_worker_image_input(self):
        example = load(EXAMPLE / "group_vars/all/main.yml")
        inputs = named("roles/worker_image/tasks/build.yml", "Check the worker image inputs")
        names = set(re.findall(r"\b(homelab_(?:worker_image_base|git|worker_mirror)\w*)\b", flat(inputs)))
        self.assertGreaterEqual(len(names), 9)
        # Every input except the pinned public fingerprint is set in the example
        # (the guide's table lists the same names; tests read no documentation).
        self.assertLessEqual(names - {"homelab_git_release_fingerprint"}, set(example))

    def test_f_issue_token_undefined_condition_inside_the_role(self):
        self.assertIn("homelab_k3s_issue_controller_token", load(ROLES / "homelab_common/defaults/main.yml"))
        block = tasks_of("roles/k3s_server/tasks/controller_token.yml")[0]
        self.assertEqual(block["when"], "homelab_k3s_issue_controller_token | bool")

    def test_f_token_override_one_source_for_the_controller_token(self):
        self.assertNotIn("vault_homelab_pve_controller_token", load(EXAMPLE / "group_vars/all/vault.example.yml"))
        for relative in ("roles/proxmox_prereqs/tasks/main.yml", "roles/controller/tasks/assert.yml"):
            task = named(relative, "Require one source for the Controller's Proxmox token")
            self.assertEqual(task["ansible.builtin.assert"]["that"], "homelab_pve_token_sources_agree | bool")

    def test_f_verify_rows_every_expected_check_is_counted(self):
        expected = load(ROLES / "verify/defaults/main.yml")["homelab_verify_expected_rows"]
        api = named("roles/verify/tasks/api.yml", "Record the Proxmox rows")
        self.assertEqual(len(api["vars"]["rows"]), expected["proxmox"])
        k3s = "roles/verify/tasks/k3s.yml"
        objects = named(k3s, "Read the Controller's Kubernetes objects")["loop"]
        node_rows = named(k3s, "Record the K3s node rows")["ansible.builtin.set_fact"]["homelab_verify_rows"].count("'check':")
        self.assertEqual(len(objects) + node_rows, expected["k3s"])
        controller = named("roles/verify/tasks/controller.yml", "Record the Controller rows")
        self.assertEqual(flat(controller).count("'check':"), expected["controller"])
        report = (ROLES / "verify/tasks/report.yml").read_text()
        self.assertNotIn("ansible_play_hosts_all", report)
        self.assertIn("homelab_verified_groups", report)
        self.assertIn("expected checks ran", report)

    def test_f_upgrade_parse_accepts_the_template_disk_name(self):
        upgrade = "roles/worker_template/tasks/upgrade.yml"
        patterns = named(upgrade, "U1 list the existing disk files of the template (none is touched)")
        self.assertIn("base-{{ homelab_worker_template_vmid }}-disk-*.raw", patterns["ansible.builtin.find"]["patterns"])
        current = named(upgrade, "U1 set the paths")["ansible.builtin.set_fact"]["homelab_up_current"]
        self.assertIn("homelab_up_volume.split('/') | last", current)

    def test_nb4_make_venv_refuses_an_old_python(self):
        """The pinned ansible-core 2.21.7 requires Python >= 3.12; make venv says so before pip fails."""
        pin = re.search(r"(?m)^ansible-core==([0-9.]+)", (ANSIBLE / "requirements-control.txt").read_text()).group(1)
        self.assertEqual(pin, "2.21.7")
        venv = (ANSIBLE / "Makefile").read_text().split("venv:\n", 1)[1].split("\n\n", 1)[0]
        first = venv.splitlines()[0]
        self.assertIn("sys.version_info >= (3, 12)", first)
        self.assertIn("python3 -m venv", venv.splitlines()[1])

    def test_check_mode_reports_instead_of_failing(self):
        units = named("roles/controller/tasks/units.yml", "Enable and start the services")
        self.assertIn("item.stat.exists or not ansible_check_mode", units["when"])
        link = named("roles/k3s_server/tasks/main.yml", "Link the K3s client commands")
        self.assertEqual(link["when"], "not homelab_k3s_check_only | bool")
        plan = named("roles/proxmox_prereqs/tasks/main.yml", "Plan of the apply run (absent objects that apply would create)")
        self.assertIn("ansible_check_mode", plan["changed_when"])
        first = tasks_of("roles/worker_image/tasks/build.yml")[0]
        self.assertEqual(first["ansible.builtin.assert"]["that"], "not ansible_check_mode")


@unittest.skipIf(Templar is None, "HARNESS-ONLY: ansible-core is not importable; run from the deploy/ansible venv "
                                  "(requirements-control.txt) to render the playbooks' Jinja expressions")
class AnsibleRendering(unittest.TestCase):
    """Renders the playbooks' own expressions with the installed ansible-core."""

    @classmethod
    def setUpClass(cls):
        from ansible.plugins.loader import init_plugin_loader
        init_plugin_loader()

    def render(self, expression, **variables):
        return Templar(loader=DataLoader(), variables=variables).template(trust_as_template(expression))

    def condition(self, expression, **variables):
        return Templar(loader=DataLoader(), variables=variables).evaluate_conditional(trust_as_template(expression))

    def test_root_cause_jinja_literals_keep_their_backslashes(self):
        # The behaviour the policy guards against (F-readback-escapes).
        self.assertEqual(self.render("{{ s.split('\\x00') }}", s="a\0b"), ["a\0b"])

    def test_controller_readback_splits_the_environment_and_finds_listeners(self):
        task = named("roles/controller/tasks/verify.yml", "Compare the running environment with the rendered one (no values shown)")
        environ = base64.b64encode(b"PROXMOX_TEMPLATE_VMID=3900\0KUEUE_QUEUE_NAME=default\0").decode()
        lines = self.render(task["ansible.builtin.set_fact"]["homelab_env_lines"],
                            homelab_controller_environ={"content": environ}, **task["vars"])
        self.assertEqual(lines, ["PROXMOX_TEMPLATE_VMID=3900", "KUEUE_QUEUE_NAME=default"])
        summary = named("roles/controller/tasks/verify.yml", "Summarise the read-back")["ansible.builtin.set_fact"]
        listeners = ["LISTEN 0 4096 127.0.0.1:18080 0.0.0.0:*", "LISTEN 0 4096 [::1]:8090 [::]:*",
                     "LISTEN 0 4096 0.0.0.0:8081 0.0.0.0:*"]
        exposed = self.render(summary["homelab_controller_readback"]["non_loopback_listeners"],
                              homelab_listeners={"stdout_lines": listeners}, homelab_controller_listen="127.0.0.1:18080",
                              homelab_gateway_listen="127.0.0.1:8090", homelab_ui_listen="127.0.0.1:8081")
        self.assertEqual(exposed, ["0.0.0.0:8081"])
        verify_role = named("roles/verify/tasks/controller.yml", "Record the Controller rows")["vars"]["exposed"]
        self.assertEqual(self.render(verify_role, homelab_verify_ss={"stdout_lines": listeners},
                                     ports=["18080", "8090", "8081"]), ["0.0.0.0:8081"])

    def test_identity_parses_the_main_section(self):
        task = named("roles/guest/tasks/identity.yml", "Parse the guest configuration")
        conf = "hostname: k3s-control\ntags: homelab-managed;homelab-k3s\n[snap]\nhostname: other\n"
        expression = task["ansible.builtin.set_fact"]["homelab_identity_config"]
        parsed = self.render(expression, homelab_identity_conf={"content": base64.b64encode(conf.encode()).decode()})
        self.assertEqual(parsed, {"hostname": "k3s-control", "tags": "homelab-managed;homelab-k3s"})
        # Proxmox VE writes "key: value"; anything else keeps its extra characters
        # in the value, so the exact comparisons of identity.yml fail closed.
        odd = base64.b64encode(b"hostname:\tk3s-control\n").decode()
        self.assertNotEqual(self.render(expression, homelab_identity_conf={"content": odd})["hostname"], "k3s-control")

    def test_template_upgrade_parses_a_converted_template(self):
        upgrade = "roles/worker_template/tasks/upgrade.yml"
        conf = "arch: amd64\nrootfs: local:3900/base-3900-disk-0.raw,size=16G\ntemplate: 1\n"
        parse = named(upgrade, "U0 parse the current root disk")["ansible.builtin.set_fact"]
        rootfs = self.render(parse["homelab_up_rootfs"], homelab_up_conf_raw={"content": base64.b64encode(conf.encode()).decode()})
        self.assertEqual(rootfs, "local:3900/base-3900-disk-0.raw,size=16G")
        names = named(upgrade, "U0 derive the disk names")["ansible.builtin.set_fact"]
        self.assertEqual(self.render(names["homelab_up_disk_n"], homelab_up_rootfs=rootfs), "0")
        layout = named(upgrade, "U0 require a stopped template on directory storage")["ansible.builtin.assert"]["that"][1]
        self.assertTrue(self.condition(layout, homelab_up_volume="local:3900/base-3900-disk-0.raw",
                                       homelab_pve_storage="local", homelab_worker_template_vmid=3900))
        self.assertTrue(self.condition(layout, homelab_up_volume="local:3900/vm-3900-disk-4.raw",
                                       homelab_pve_storage="local", homelab_worker_template_vmid=3900))
        self.assertFalse(self.condition(layout, homelab_up_volume="local:3900/vm-3900-disk-4xraw",
                                        homelab_pve_storage="local", homelab_worker_template_vmid=3900))

    def test_assert_regular_expressions(self):
        rules = named("roles/controller/tasks/assert.yml", "Check the platform endpoints and the worker settings")
        email = [r for r in rules["ansible.builtin.assert"]["that"] if "homelab_worker_result_author_email" in r][0]
        self.assertTrue(self.condition(email, homelab_worker_result_author_email="0+example@users.noreply.github.com"))
        self.assertFalse(self.condition(email, homelab_worker_result_author_email="0+example@usersXnoreplyXgithubXcom"))
        listen = named("roles/controller/tasks/assert.yml", "Check that every listener is loopback")["ansible.builtin.assert"]["that"][0]
        for value, ok in (("127.0.0.1:18080", True), ("[::1]:8090", True), ("localhost:1", True),
                          ("127x0x0x1:1", False), ("0.0.0.0:8081", False)):
            self.assertEqual(self.condition(listen, item=value), ok, value)
        version = named("roles/k3s_server/tasks/main.yml", "Check the K3s variables")["ansible.builtin.assert"]["that"][0]
        self.assertTrue(self.condition(version, homelab_k3s_version="v1.37.0+k3s1"))
        self.assertFalse(self.condition(version, homelab_k3s_version="v1x37x0+k3s1"))
        gate = named("roles/worker_image/tasks/gate.yml", "G5 source checkout through the shipped agentd, on one CPU")["failed_when"]
        good = {"rc": 0, "stdout": "self-test: pass source_checkout 5.103"}
        self.assertFalse(self.condition(gate, homelab_wi_g5=good, homelab_worker_selftest_max_seconds=15))
        self.assertTrue(self.condition(gate, homelab_wi_g5=dict(good, stdout="self-test: pass source_checkout 5x103"),
                                       homelab_worker_selftest_max_seconds=15))

    def test_release_tree_from_the_receipt(self):
        expression = load(ROLES / "homelab_common/defaults/main.yml")["homelab_release_tree"]
        with tempfile.TemporaryDirectory() as directory:
            receipt = Path(directory) / "release-receipt.json"
            self.assertEqual(self.render(expression, hostvars={"localhost": {}}, homelab_release_receipt_file=str(receipt)), "")
            receipt.write_text(json.dumps({"tree": "a" * 40}))
            self.assertEqual(self.render(expression, hostvars={"localhost": {}}, homelab_release_receipt_file=str(receipt)), "a" * 40)
            self.assertEqual(self.render(expression, hostvars={"localhost": {"homelab_build_tree": "b" * 40}},
                                         homelab_release_receipt_file=str(receipt)), "b" * 40)

    def test_kueue_manager_gets_the_toleration_and_keeps_its_own(self):
        apply = [t for t in tasks_of("roles/k3s_server/tasks/objects.yml")
                 if t.get("name", "").startswith("Apply the Kueue manifest")][0]
        manifest = ("apiVersion: v1\nkind: Namespace\nmetadata: {name: kueue-system}\n---\n"
                    "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: kueue-controller-manager, namespace: kueue-system}\n"
                    "spec:\n  template:\n    spec:\n      tolerations: [{key: other, operator: Exists}]\n"
                    "      containers: [{name: manager, image: example.invalid/kueue}]\n")
        toleration = load(ROLES / "k3s_server/defaults/main.yml")["homelab_k3s_control_toleration"]
        variables = {"homelab_kueue_manifest_read": {"content": base64.b64encode(manifest.encode()).decode()},
                     "homelab_k3s_control_toleration": toleration}
        upstream = self.render(apply["vars"]["homelab_kueue_upstream"], **variables)
        documents = self.render(apply["vars"]["homelab_kueue_documents"], homelab_kueue_upstream=upstream, **variables)
        self.assertEqual([d["kind"] for d in documents], ["Namespace", "Deployment"])
        spec = documents[1]["spec"]["template"]["spec"]
        self.assertEqual(spec["tolerations"], [{"key": "other", "operator": "Exists"}, toleration])
        self.assertEqual(spec["containers"][0]["name"], "manager")

    def test_api_disk_renders_storage_and_size(self):
        create = named("roles/guest/tasks/api_create.yml", "Create the guest with its ownership tags")
        self.assertEqual(self.render(create["community.proxmox.proxmox"]["disk"], homelab_pve_storage="local",
                                     homelab_identity_guest={"disk_gib": 32}), "local:32")


def collection_root():
    for candidate in [*(os.environ.get("ANSIBLE_COLLECTIONS_PATH", "").split(os.pathsep)), str(ANSIBLE / ".collections")]:
        if candidate and (Path(candidate) / "ansible_collections/community/proxmox/plugins/modules/proxmox.py").is_file():
            return Path(candidate)
    return None


@unittest.skipIf(Templar is None or collection_root() is None,
                 "HARNESS-ONLY: needs ansible-core and community.proxmox (ANSIBLE_COLLECTIONS_PATH or deploy/ansible/.collections)")
class CollectionArguments(unittest.TestCase):
    """F-api-rootfs against the pinned community.proxmox's own argument handling."""

    def test_disk_strings_become_rootfs(self):
        sys.path.insert(0, str(collection_root()))
        try:
            from ansible_collections.community.proxmox.plugins.modules import proxmox as module
        finally:
            sys.path.pop(0)
        cls = [c for c in vars(module).values() if isinstance(c, type) and hasattr(c, "process_disk_keys")][0]
        instance = cls.__new__(cls)
        instance.VZ_TYPE = "lxc"

        class Absent:
            def __getattr__(self, name):
                return self

            def __call__(self, *args, **kwargs):
                if args == ("config",):
                    raise RuntimeError("guest does not exist yet")
                return self

        instance.proxmox_api = Absent()
        self.assertEqual(instance.process_disk_keys(2300, "pve-node", "local:32", None), {"rootfs": "local:32"})
        # The root cause: a bare number is sent unchanged as rootfs=<n>.
        self.assertEqual(instance.process_disk_keys(2300, "pve-node", "32", None), {"rootfs": "32"})


if __name__ == "__main__":
    unittest.main()
