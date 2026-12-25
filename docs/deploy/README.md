**English** · [简体中文](README.zh-CN.md) · [繁體中文](README.zh-TW.md) · [日本語](README.ja.md) · [한국어](README.ko.md)

# Deploying agent-homelab with Ansible

This is the entry point for anyone who wants to run agent-homelab on their own
Proxmox VE host. The playbooks live in [`deploy/ansible`](../../deploy/ansible).

> **Live baseline update (2026-12-19):** The maintainer homelab now runs `k3s-pod` + Kueue on a dedicated KVM K3s worker VM (with optional `gVisor` `RuntimeClass` manifest `deploy/k3s/runtimeclass-gvisor.yaml` alongside default `runc`), an active authenticated TLS MCP bridge from Hermes (9 tools including read-only `list_tasks`), a read-only `codex-task-ui-bff` console serving `ui/dist` (PR #281 UX & header hardening), converged `deploy/ansible/roles/controller` variables (`CODEX_CONTROLLER_STRONG_WORKER_MODEL`, `KUBERNETES_TOOLCHAIN_HOST_PATH`/`PATHS`, `KUBERNETES_RUNTIME_CLASS_NAME`, `CODEX_WORKFLOW_ALLOWLIST_FILE`), unified `cmd/codex-publish` / `cmd/codex-custody` ops CLIs (enabled via `homelab_install_ops_clis` and `homelab_custody_check_enabled` / `homelab_custody_prom_out`), `tools/ops/sync-homelab-repos.sh` (`--mirrors-only` and full worker OCI refresh), Hermes Kanban <-> Controller + Telegram closed-loop automation (`tools/ops/hermes-failure-retry-card.py`, `tools/ops/homelab-kanban-bridge.py`, `deploy/hermes/homelab-kanban-bridge.{service,timer}`), and `node_exporter` textfile monitoring ([`deploy/monitoring`](../../deploy/monitoring/README.md), [`tools/ops`](../../tools/ops/homelab-healthcheck.sh)). See [`docs/CURRENT_STATE.md`](../CURRENT_STATE.md) for the live rollout record; the 2026-12-13 Ansible role audit notes below remain valid for turnkey Ansible bring-up limits.

> **Status (2026-12-13). Read this box before you start.**
>
> **Run end to end once, then fixed; the fixed tree has not been re-run.**
> On 2026-12-13 an operator ran the guide literally, as an outside deployer,
> against a freshly installed, nested Proxmox VE 9.3.1 (a throwaway VM, since
> destroyed), at commit `3e163c53`. A stranger could not deploy with the guide
> as it was: 13 defects stopped the run, `verify.yml` reported a false PASS
> (it silently dropped every K3s and Controller check), and 7 setup steps were
> missing from the guide. With local workarounds for them, these stages reached PASS:
> prerequisites and the Controller's token, both persistent guests, K3s with
> Kueue, the build, the worker image (Gate G passed), the worker template,
> the Controller stack, `verify.yml` (all rows PASS), a template upgrade, and a
> second `site.yml` run. The safety model held against a real Proxmox VE:
> foreign and forged guests were refused, `--skip-tags always` and
> `--start-at-task` reached no guest, the token was never rotated, and the
> least-privilege Controller token cloned, started, stopped and destroyed a
> worker while calls outside its scope got 403.
>
> **This version contains the fixes for every finding of that run** (the
> workarounds, or root-cause fixes where a workaround was only minimal) and
> the missing setup steps (below). It has been checked by lint, the offline
> contract tests (123 planted defects), local runs and a scratch harness
> (mock Proxmox API, fake `pct`/`debugfs`). **A confirmation run of this fixed
> tree against a real Proxmox VE is still pending**; until it has run, treat
> every stage as "fixed but not re-run".
>
> **Never exercised:** `first-task.yml` (it submits a real task and needs a
> model-provider credential), the Cloudflare connector (`ui_access`), Kueue
> admitting a real worker Job, the Controller's own clone and destroy calls,
> a worker joining from an upgraded template, and hosts unlike the test node
> (ZFS or LVM-thin guest storage, several bridges, a publicly trusted API
> certificate, a privileged Controller guest). The project as a whole has
> **not yet completed an end-to-end task on the current build**.
>
> The Session runtime (persistent Sessions) and the Hermes scheduler are not
> deployed by these playbooks. Read every changed file, and expect to adjust
> details for your environment.

## Guarantees: the playbooks never adopt and never delete

These playbooks run as root on your Proxmox host. They may sit next to guests
they did not create, so every role is built so that it cannot damage
something it did not create:

- **Ownership marker.** Every guest the playbooks create carries two Proxmox
  tags, `homelab-managed` and `homelab-<component>` (`controller`, `k3s`,
  `template`), a description marker, and inside the guest the file
  `/etc/homelab-managed` with its component and VMID.
  - The file is written only by the play that created the guest: that is
    the only moment ownership is known.
  - Afterwards the tags AND the file are both required. A guest with only
    one of them is refused.
  - The marker is read with `pct exec … cat` from a running guest, or from
    the root disk with `debugfs -c` (read-only, nothing is mounted) from a
    stopped guest or template.
- **Identity before every change.** Before any step changes a guest, the
  roles read its configuration on the Proxmox host. The guest must have:
  - a VMID in the documented range of its component (templates 3900-3902;
    persistent guests outside 3000-4999);
  - the expected host name, privilege mode and template state;
  - the tags and the marker.
- **The check cannot be skipped, by construction.**
  - Guests are not inventory hosts. A playbook first runs an identity play on
    the Proxmox host (tagged `always`). Only that play adds the guest for
    this run, under a name that contains this run's random nonce
    (`verified-<component>-<nonce>`, group `verified_<component>_<nonce>`).
    The guest plays target exactly the group that play recorded; no
    inventory can define it in advance. When no group was recorded, a play
    targets `all:!all`, a pattern that matches no host.
  - The identity play refuses an inventory that defines any host or group
    whose name starts with `verified` or `homelab_no_verified`.
  - The first task of every guest play is untagged. It requires the host to
    carry this run's nonce, matching the nonce file on the control node.
    `--tags` that select only a role's own tags (for example
    `controller-install`), and `--start-at-task`, can skip it. As defence that
    does not depend on the play's host pattern, every changing task of the
    controller role also takes its paths or its condition from a per-run
    proof (`homelab_guest_proof`). On a host without this run's nonce that
    proof is an undefined variable, so the task fails before it acts.
  - Every host-side change takes the guest's VMID only through a per-run
    proof: the same nonce, written by the identity check (0600) and compared
    on use. If the check did not run in this run, or the proof was supplied
    with `-e` without that run's nonce, the task fails before it acts.
  - Tested on a real Proxmox VE 9.3.1 (2026-12-13, nested): a hand-made
    container without tags and one with forged tags, each placed in a
    component's VMID, were refused by `controller.yml`, `guests.yml` (API and
    root-step paths) and `k3s-server.yml`; their configurations were
    byte-identical afterwards. `--skip-tags always` and `--start-at-task`
    reached no guest.
  - Tested in the scratch harness against a foreign guest configuration:
    - a plain run, check mode and `--start-at-task` at the first changing
      task;
    - `--skip-tags always`, `--tags k3s` and `--limit`;
    - forged identity facts with `-e`;
    - a site inventory that statically defines `verified_k3s`, alone and
      with `--skip-tags always`;
    - a site inventory that defines the group `homelab_no_verified_guest`,
      with `--skip-tags always --tags controller-install` and with
      `--skip-tags always --start-at-task`;
    - the controller role run directly on a host that has no proof.

    In every case no task reached the guest, the static host was never used,
    and no changing `pct` call was made. With a guest of this deployment,
    the guest was reached.
  - Two limits.
    - `--skip-tags always` is unsupported. It skips the identity plays, so no
      verified group is recorded and every guest play targets `all:!all`,
      which matches no host. Other plays (on the Proxmox host, the API or the
      build host) still run.
    - Extra vars override every variable, including the connection itself
      (`proxmox_vmid`). Never pass identity, connection or guest variables
      with `-e`. That is deliberate forgery, which the playbooks do not
      defend against.
- **No implicit adoption.** The only way to make the roles change a guest
  they did not create is to list its VMID in `homelab_adopt_vmids`. That is
  dangerous, and you must decide it deliberately.
- **Nothing is deleted.** No role deletes guests, disks, volumes, databases,
  backups, Proxmox users, tokens, roles or ACL entries. The one exception is
  inside the worker template: its own SSH host keys, so that every clone
  generates its own.
  - A pattern-based contract test, `tests/provisioning/ansible_policy.py`,
    adds defence in depth; it is not a proof. It walks every task, block,
    rescue, always, handler and role task file. It flags:
    - destructive commands and modules (also with a Jinja-built
      subcommand);
    - `raw`/`script`, pipe lookups, rendered files that are executed, and
      dynamic includes;
    - writes under `/etc/pve` other than the verified guest's own raw LXC
      keys, and writes to network, sysctl, fstab, hosts, resolver and apt
      source files;
    - unit masking, apt upgrades or removals, firewall resets and flushes
      (iptables, nft, ufw, firewalld), sysctl changes, node drains, host
      reboot and shutdown, and unmount/remount outside the template
      upgrade's own mount point;
    - decoded commands (`base64 -d`, `xxd -r`);
    - inline interpreter code in an argv list: python, perl, ruby, node,
      bash, sh, dash, zsh or ksh with `-c`/`-e`/`--eval` (four reviewed uses
      are allowlisted with a reason), and in scripts `python -c` running
      code;
    - cron jobs: the cron modules, writes under `/etc/cron*` or
      `/var/spool/cron`, and `crontab`;
    - stopping, disabling, restarting or masking host-critical services
      (`pve*`, `corosync`, `networking`, `ssh`, `lxcfs`, `zfs*` and similar),
      by module or with `systemctl`;
    - `pct`/`qm`/Proxmox guest changes without the verified VMID;
    - any module, plugin or code file shipped inside the roles or the
      playbook directory (`library/`, `*_plugins/`, `module_utils/`, `.py`).
      There is a hash allowlist, which is empty;
    - any backslash inside a Jinja expression or condition, after YAML
      parsing and in templates (the pinned ansible-core does not process
      escapes in Jinja string literals; other versions do, so such code means
      different things on different versions);
    - a Proxmox VE API call without `validate_certs: true` and `ca_path`, a
      TLS switch in the example inventory, and the Controller token in the
      example vault;
    - a bare size as the API path's root disk, and a playbook-level `when:`
      that uses a role default;
    - disabled TLS verification in a command or environment (`curl -k`,
      `wget --no-check-certificate`, `http.sslVerify=false`,
      `GIT_SSL_NO_VERIFY`, `PYTHONHTTPSVERIFY=0`, `verify=False`,
      `validate_certs: false`), and disabled SSH host-key checking
      (`host_key_checking = False`, `StrictHostKeyChecking=no`,
      `UserKnownHostsFile=/dev/null`);
    - the reviewed structure of logic only the harness can run: the
      verification gate, attempt directories (unique names, exclusive
      creation, reuse only through a receipt of the same inputs), the queue
      change detection and the CA fetch's preconditions.
  - It cannot see what a program does once it runs, nor code that arrives
    through an installed collection or package.
- **Nothing existing is rewritten in Proxmox access control.** Roles, the
  pool, the user and the token are created only when they are absent. An
  existing role whose privileges differ is reported and the run fails; it is
  replaced only when `homelab_pve_replace_role` names exactly that role. The
  user and token are never managed if they already exist, and a token is
  never rotated on a rerun.
- **Irreversible steps take a confirmation that names the target.** The
  confirmation variable's value is the exact VMID (and, for a template
  upgrade, the image digest). A generic "yes" cannot authorise it.

## What a deployment consists of

```text
                Proxmox VE node (one host)
 ┌──────────────────────────────────────────────────────────────────────┐
 │ Controller guest (LXC, unprivileged)  K3s server guest (LXC, priv.)  │
 │  codex-controller-v3  :18080          k3s server (tainted control)   │
 │  codex-mcp-gateway    :8090           Kueue, namespace "codex", RBAC │
 │  codex-task-ui-bff    :8081           Secrets: model route, policy   │
 │  (all on 127.0.0.1)                                                  │
 │  optional: cloudflared ──► Cloudflare Access ──► browser console     │
 │                                                                      │
 │ Worker template 3900-3902 (privileged LXC template, K3s agent,       │
 │  preloaded worker image)                                             │
 │      └─ full clones 3000-3899, created and destroyed by the          │
 │         Controller only; each joins K3s and runs one task's Job      │
 └──────────────────────────────────────────────────────────────────────┘
```

- **Controller guest.** The Controller (task store in SQLite, execution,
  worker lifecycle), the private MCP gateway and the task UI backend with the
  web console. One release tree per build lives under
  `/usr/local/libexec/codex-homelab/<tree>/`. The units name the tree, so an
  upgrade or a rollback changes one variable.
- **K3s server guest.** A single K3s server; the workers join it as agents
  with a separate agent token. Its control taint keeps worker Pods off it.
  Kueue is required, because the Controller names a LocalQueue and sets
  resource requests.
- **Worker template.** A stopped, privileged container template. The K3s
  agent is installed and enabled but never started in the template. The
  worker image is preloaded as a K3s air-gap archive. The Controller
  full-clones the template for every task and destroys the clone afterwards.
- **Optional console access.** A Cloudflare Tunnel connector on the
  Controller guest. The UI backend verifies Cloudflare Access tokens itself.
- **Scheduler: separate and optional.** In the intended architecture, Hermes
  Kanban drives the Controller through the MCP gateway
  ([Hermes integration](../integrations/hermes.md)). A first deployment does
  not need it.

## Prerequisites

| Item | Requirement |
| --- | --- |
| Proxmox VE | 9.x, one node (the test run used 9.3.1). |
| Storage | A **directory** storage with the content types `rootdir` and `images`, holding raw root-disk files, with at least ~100 GB free: Controller 32 GB, K3s server 32 GB, template 16 GB, one 16 GB full clone per running task, and during a template upgrade a second copy of the template disk plus a 10 GiB reserve. The identity check reads a stopped guest's marker from its raw file with `debugfs`, and the template upgrade copies that file, so ZFS and LVM-thin volumes are not supported for these guests. |
| Record directory | A root-only directory on the node for preload archives and the upgrade's mount point (`homelab_pve_record_dir`, several GiB free). |
| Network | One bridge. The two persistent guests get fixed addresses; the template and every worker take an address by **DHCP** on that bridge. The Controller must reach the Proxmox API (8006) and the K3s API (6443); workers must reach the K3s API. |
| Outbound internet | Control node: the Python package index, Ansible Galaxy, GitHub releases (K3s, Kueue, cloudflared), the Go module proxy and the npm registry (build), the Go download site (with `homelab_go_install`), the Linux kernel archive (Git release and its signing key, worker image). Guests: the Ubuntu package mirrors (apt). Workers need no internet for the image (it is preloaded). |
| Container template | An Ubuntu standard container template on a storage with `vztmpl` content (the example names 24.04; the reference deployment runs 26.04). |
| Control node | Linux with Python 3.12 or newer (the pinned ansible-core 2.21.7 requires it; `make venv` refuses an older one), `git`, and SSH as root to the Proxmox host with a key and a pinned host key (below). For builds: Go 1.27.5 (or `homelab_go_install`, with `homelab_go_tarball_sha256` set to the published sha256 of `go1.27.5.linux-amd64.tar.gz`, `174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91` on the Go download page) and Node.js 22 with npm. For the worker image: `bwrap`, `gpg`/`gpgv`, `xz`, `taskset`, and the base image (below). |
| Operator credential | An administrator's Proxmox API token for Ansible itself (below). It is used only by the playbooks, never by the Controller. Privileged containers cannot be created with any API token (see "Guests"). |
| Model provider | A Chat Completions endpoint that serves the model id `glm-5.3-flash`, and its API key. That is the single-provider route `cmd/controller` accepts. |

### Prepare the Proxmox VE node (by hand, once)

These are the steps the test run had to do by hand before the first
playbook. The playbooks check most of them and stop with a message, but they
do not make these changes to your node.

1. **Packages on the node** (only if you install anything there with apt):
   a fresh node without a subscription has only the enterprise repository
   enabled; switch to the no-subscription repository as the Proxmox VE
   documentation describes. The playbooks themselves install nothing on the
   node; they use `pct`, `debugfs` (e2fsprogs) and Python, which a standard
   install has.
2. **A directory storage for root disks.** A fresh node's `local` storage is
   a directory but allows only `iso`, `vztmpl` and `backup`. Either allow
   root disks there, if the root filesystem has the space:

   ```sh
   pvesm set local --content iso,vztmpl,backup,rootdir,images
   ```

   or add a separate directory storage on a large filesystem and name it in
   `homelab_pve_storage` and `homelab_pve_storage_path`:

   ```sh
   mkdir -p /srv/homelab-disks
   pvesm add dir homelab-disks --path /srv/homelab-disks --content rootdir,images
   ```

   On a ZFS install, `/srv/homelab-disks` can be its own dataset; on an
   LVM-thin install, it must be a filesystem with enough space.
3. **A bridge with DHCP.** Either the node's LAN bridge with a DHCP server on
   that LAN, or a private bridge with NAT and a DHCP server on the node (the
   test run used a bridge without an uplink, NAT to the node's address, and
   `dnsmasq` serving DHCP and DNS on it). Set `homelab_pve_bridge`,
   `homelab_guest_gateway`, `homelab_guest_nameserver` and the two fixed
   guest addresses accordingly.
4. **The container template:**

   ```sh
   pveam update
   pveam download local ubuntu-24.04-standard_24.04-2_amd64.tar.zst
   ```

   (`pveam` verifies the template's checksum.) Set `homelab_pve_ostemplate`
   to `<storage>:vztmpl/<file>`.
5. **The operator's API token** (for Ansible only):

   ```sh
   pveum user add ansible@pve --comment "agent-homelab deployment (Ansible)"
   pveum acl modify / --users ansible@pve --roles Administrator
   pveum user token add ansible@pve deploy --privsep 0   # prints the secret once
   ```

   Put the secret (the UUID) into `vault_homelab_pve_operator_token_secret`.
6. **SSH from the control node to `root` on the node, with a pinned host
   key.** Compare the host key's fingerprint with the node's console
   (`ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` there) before the first
   login, and keep it in the `known_hosts` file of the user who runs
   Ansible (or the system-wide one). Name the key in the inventory
   (`ansible_private_key_file` on the node's entry; the playbooks pass the
   same port and key to the guest connection). The guests are reached with
   `pct exec` through this same connection (paramiko), which reads only
   those `known_hosts` files, not an `ssh_args` option.
7. **The API certificate's CA** (next section).

### The Proxmox VE API certificate

Certificate verification of the Proxmox VE API is always on; there is no
setting that turns it off (the old `homelab_pve_validate_certs` is refused).
A fresh node's API certificate is issued by the node's own cluster CA, which
the control node does not trust, so name that CA's file:

- `homelab_pve_ca_file: "{{ inventory_dir }}/pve-root-ca.crt"` (the example)
  and `homelab_pve_ca_fetch: true`. Then `proxmox.yml`, `guests.yml` and
  `verify.yml` copy `/etc/pve/pve-root-ca.pem` from the node into that file
  over the SSH connection whose host key you pinned (step 6), never over
  the unverified API connection, and print its sha256.
- Compare that sha256 with `sha256sum /etc/pve/pve-root-ca.pem` on the
  node's console once, and record it in `homelab_pve_ca_sha256`: every later
  run then requires the CA file to match it and stops otherwise. The file is
  never overwritten; to replace it, move it away by hand.
- **The trust chain, plainly.** TLS verification proves only that the API
  presents a certificate issued by the CA in that file. The file is as
  trustworthy as the way you got it: the fetch uses the SSH connection to the
  node, so it is sound only if you verified the node's SSH host key out of
  band once (preparation step 6), or compared the CA's sha256 with the
  console and pinned it. Without either, verification only proves
  consistency with whatever was fetched. The fetch therefore refuses to run
  when SSH host-key checking is off in effect: `host_key_checking`,
  `ANSIBLE_HOST_KEY_CHECKING`, the node's `ansible_*host_key_checking`, and
  `StrictHostKeyChecking=no`/`accept-new` or `UserKnownHostsFile=/dev/null`
  in its ssh arguments.
- Or copy the file yourself (`scp root@<node>:/etc/pve/pve-root-ca.pem
  inventory/<site>/pve-root-ca.crt`, same comparison) and leave
  `homelab_pve_ca_fetch` off.
- With a certificate from a publicly trusted CA, leave `homelab_pve_ca_file`
  empty: the control node's system CAs are used.

The Controller trusts the same CA inside its guest (`controller.yml` installs
it), so its own API calls verify too.

### The Controller's Proxmox identity (least privilege)

The Controller uses its own privilege-separated API token, distinct from the
operator's. The privileges come from the calls in
`internal/capacity/proxmox.go` and from Proxmox VE's own permission checks:

| Controller call | Proxmox check |
| --- | --- |
| Full clone of the template into the pool | `VM.Clone` on `/vms/<template>`; `VM.Allocate` on `/pool/<pool>`; `Datastore.AllocateSpace` on the storage; `SDN.Use` on the bridge |
| Status, configuration and cluster resource reads of its workers | `VM.Audit` (inherited from the pool) |
| Start and stop of its workers | `VM.PowerMgmt` (inherited from the pool) |
| Destroy of its workers | `VM.Allocate` (inherited from the pool) |
| Status of its own clone tasks | none (a user may read its own tasks) |

The roles that `proxmox.yml` creates (prefix `homelab_pve_role_prefix`,
default `HomelabCodex`):

| Path | Propagate | Role | Privileges |
| --- | --- | --- | --- |
| `/pool/<worker-pool>` | yes | `HomelabCodexPool` | `VM.Allocate`, `VM.Audit`, `VM.PowerMgmt` |
| `/vms/<template-vmid>` | no | `HomelabCodexTemplate` | `VM.Audit`, `VM.Clone` |
| `/storage/<storage>` | no | `HomelabCodexStorage` | `Datastore.AllocateSpace` |
| `/sdn/zones/localnetwork/<bridge>` | no | `HomelabCodexBridge` | `SDN.Use` |

Each entry is granted to the user and to its token. With `privsep=1`, the
token's rights are the intersection of both. The token needs no
`Pool.Allocate` (pool membership on a clone is checked with `VM.Allocate` on
the pool), no `VM.Config.*`, `VM.Console`, `VM.Snapshot*`, `Sys.*`,
`Permissions.Modify` or `Datastore.Audit`, and nothing on `/`. The test run
proved this minimum on Proxmox VE 9.3.1: with this token a full clone into
the pool, its status, configuration and resource reads, start, stop and
destroy all succeeded, while stopping the K3s guest and reading the
Controller guest's configuration were refused (403).

Without `-e homelab_pve_prereqs_mode=apply`, `proxmox.yml` only reads and
reports. To create the user and token by hand instead:

```sh
pveum user add codex-controller@pve --comment "agent-homelab Controller"
pveum user token add codex-controller@pve controller --privsep 1   # prints the secret once
# then, in vault.yml: vault_homelab_pve_controller_token = codex-controller@pve!controller=<secret>
```

With `homelab_pve_create_controller_token: true` (and
`homelab_pve_vault_password_file`), the apply run creates them. It does so
only when both are absent, writes the secret encrypted with your vault
password to `group_vars/all/pve_controller_token.vault.yml` (one vault
envelope) and never prints it. A rerun finds that file and changes nothing.

**One source for the Controller's token.** When that file exists it is the
only place that defines `vault_homelab_pve_controller_token`: do not put the
key into `vault.yml` as well. Group-vars files load alphabetically, so a
second definition in `vault.yml` would silently replace the created token
(in the test run, with the example's placeholder). The example vault
therefore does not define it, and `proxmox.yml` and `controller.yml` refuse to
continue when the token file exists and the effective value differs from it.

## Guests

| Guest | Mode | Settings | Created by |
| --- | --- | --- | --- |
| Controller | unprivileged (default) | `nesting=1` | the API, with the operator token (`guests.yml`) |
| K3s server | privileged | `nesting=1`, `/dev/kmsg`, `lxc.apparmor.profile: unconfined`, `lxc.mount.auto: proc:rw sys:rw` | a **root step** on the Proxmox host, or by hand |
| Worker template and its clones | privileged | `nesting=1`, `/dev/kmsg` | a **root step** on the Proxmox host, or by hand |

- **What the API path may do.** Creating an unprivileged container with
  `nesting=1` needs no root: the operator token does it. Its root disk is
  requested as `<storage>:<GiB>`, which makes Proxmox VE allocate a new
  volume. (A bare size was sent by the collection as `rootfs=<n>`, which
  Proxmox VE 9 reads as a host path and refuses for any token: "Only root
  can pass arbitrary filesystem paths". That was the API failure of the test
  run; nothing about the Controller guest needs root.)
- **Why root steps.** Proxmox VE lets only `root@pam` create a privileged
  container, set its feature flags, or pass a device through. No API token
  can do it, so those steps run as root on the Proxmox host over SSH
  (`pct create`/`pct set`/`pct start`, `lineinfile` on
  `/etc/pve/lxc/<vmid>.conf`, tested on the test node).
- **Root steps are off by default** (`homelab_pve_root_steps: false`). Then
  you create the privileged guests yourself, and the playbooks only check
  them:
  - use the same settings and the tags `homelab-managed;homelab-k3s` (or
    `homelab-template`); the exact `pct create` arguments are in
    `deploy/ansible/roles/guest/tasks/host_create.yml`;
  - then start the guest and write its marker:
    `pct exec <vmid> -- sh -c 'echo "agent-homelab component=k3s vmid=<vmid>" > /etc/homelab-managed'`.
- **The Controller guest's mode is a choice.** Unprivileged is the default
  and ran in the test run. The reference deployment runs it privileged; set
  `homelab_controller_guest.unprivileged: false` to match it (not tested by
  these playbooks).

What the privileged settings mean. They apply only to guests that carry this
project's tags:

- **Privileged container.** Root in the guest is root on the host, as far as
  the kernel is concerned. A compromise of the K3s server or of a worker is a
  compromise of the host.
- **`nesting=1`.** It lets the guest create its own namespaces and mount
  `/proc` and `/sys` for nested containers. systemd sandboxing needs it, and
  so does containerd.
- **`/dev/kmsg` (mode 0666).** The guest can read and write the host
  kernel's log; kubelet's OOM watcher reads it.
- **`lxc.apparmor.profile: unconfined`.** It removes the host's AppArmor
  confinement of the K3s guest, because containerd cannot load its own
  profiles inside LXC. Its CRI AppArmor is disabled by a drop-in.
- **`lxc.mount.auto: proc:rw sys:rw`.** It makes `/proc` and `/sys`
  writable, so kubelet and kube-proxy can set kernel parameters, and the
  guest can change host-wide sysctls.

Give the K3s guest and the workers no other workload, keep their network
private, and keep the Proxmox API reachable only from where it must be.

## The K3s server and Kueue

- The server carries the taint `codex-control=true:NoSchedule`, so worker
  Pods never run on it. CoreDNS, local-path-provisioner and metrics-server get
  the matching toleration from `tools/provisioning/render_k3s_addons.py`.
- **The Kueue controller gets the same toleration**
  (`homelab_k3s_control_toleration`, compared with the renderer's by the
  contract test). On a new deployment the server is the only node that never
  goes away (workers are cloned and destroyed per task), and an upstream
  Kueue manager without the toleration stays Pending, so no Job is ever
  admitted (the test run's finding). The reference deployment runs Kueue on
  a persistent worker node instead; a fresh deployment has none.
- Readiness is read as the server's admin (`k3s kubectl get --raw=/readyz`
  with the server's kubeconfig): K3s runs the API server with anonymous
  access off, so an unauthenticated probe is refused (401) forever.
- After the Kueue manifest is applied, the play waits for its controller to
  be Available and only then applies `deploy/kueue/codex-queues.yaml`
  (retrying while the controller's webhook starts). A queue object counts
  as changed only when it was absent or its spec differs, so a rerun changes
  nothing.
- Known, without effect in the test run: K3s 1.37 also ships a packaged
  `helm-install-gateway-api-crd` Job that stays Pending on the tainted
  server (the renderer does not cover it). Workers carry no taint, so it will
  schedule onto the first worker clone that joins: it pulls its image there,
  shares the worker with the task's Job, and starts again on the next clone
  after that worker is destroyed. It blocks nothing, but expect it in
  `kubectl get pods -A` during the first task. A cloned worker's agent also
  logs `failed to retag images ... can't cast reference.canonicalReference
  to NamedTagged` for the digest name while both names are present.

## The worker base image

`worker-image.yml` derives the worker image from a **base image** that you
provide as a file. The repository does not ship one. What it must be, and
why:

| Requirement | Why |
| --- | --- |
| linux/amd64 | The rootfs tool refuses other platforms; the K3s binary and the Go toolchain are amd64. |
| Debian 12 (bookworm) userland, glibc 2.36 | Git is built offline *inside* the base's own userland and must link only against its libraries (`libc.so.6`, `libz.so.1`, `libpcre2-8.so.0`). |
| `gcc-12`, `make`, the zlib and PCRE2 headers | Building Git (with `USE_LIBPCRE2`). The build root records the sha256 of `usr/bin/x86_64-linux-gnu-gcc-12`, the real compiler driver (`usr/bin/gcc-12` is a symbolic link to it in bookworm). |
| `/bin/sh`, `ldd`, `/usr/bin/prlimit` (util-linux), `/etc/os-release` | Gate G and the worker's source policy (`ResourceLimiterBinary`). |
| Node.js and the Codex CLI (`codex` on `PATH`) | `codex-agentd` runs the Codex CLI for every turn. |
| No credential in its configuration | The derive tool refuses a base with a non-empty credential-named environment variable. |
| An OCI image layout archive (`index.json`, `blobs/sha256/...`) | The form the tools read; they select the image by its manifest digest, never by name. |

The reference deployment's base was built from the official Docker
`node:20-bookworm` image (a Debian bookworm image with the build tools
above) plus the Codex CLI. One way to make such a base yourself, pinned by
digest:

```sh
# 1. The public base, by digest. <docker-hub> is Docker Hub's registry host.
#    The sha256 of the raw manifest the tag names today is its digest (an
#    index over all platforms, which pins each of them). Compare it with a
#    second, independent record of the same tag (the official images'
#    published digest list) before you use it.
skopeo inspect --raw docker://<docker-hub>/library/node:20-bookworm | sha256sum
# 2. Add the Codex CLI in one layer (pin its version).
cat > Containerfile <<'EOF'
FROM <docker-hub>/library/node@sha256:<digest-recorded-by-the-deployer>
RUN npm install --global @openai/codex@<version> && codex --version
EOF
buildah build --platform linux/amd64 -t localhost/codex-worker-base:<version> .
# 3. Export it as an OCI layout archive and record what the inventory needs.
skopeo copy containers-storage:localhost/codex-worker-base:<version> \
  oci-archive:/srv/codex-images/worker-base.tar
sha256sum /srv/codex-images/worker-base.tar          # homelab_worker_image_base_sha256
tar -xOf /srv/codex-images/worker-base.tar index.json # manifests[0].digest: homelab_worker_image_base_manifest
```

`docker build` and then `docker save` (Docker 25 or newer writes an OCI
layout) work as well. Set `homelab_worker_image_base_layers` to the number of
layers of that manifest.

**The digest of `node:20-bookworm` is not given here**: it changes with every
rebuild of that image, and it could not be verified offline when this guide
was written. Record the index digest that `skopeo inspect --raw ... |
sha256sum` prints, and compare it with the digest that the Docker official
images' `repo-info` repository lists for `node:20-bookworm` on the same day
(`repos/node/remote/20-bookworm.md`). Use the image only when both agree,
write the digest into your site notes next to
`homelab_worker_image_base_sha256`, and pin `@openai/codex@<version>`. The
Codex CLI layer is a supply-chain input **without a hash pin**: that npm
install relies on the registry's integrity data.
The optional layer-by-layer comparison with a previous image
(`homelab_worker_image_control_archive`) assumes the reference deployment's
12-layer base; leave it empty for any other base.

## Supported topology and what is not automated

Supported: one Proxmox VE node, one Controller guest, one K3s server guest,
one worker template in 3900-3902, workers in 3000-3899, all on one bridge.
The worker and template ranges are fixed in the Controller's code. Persistent
Sessions use 4000-4999. Keep the two persistent guests outside 3000-4999.

Not automated, on purpose:

| Item | Why |
| --- | --- |
| Deleting anything | See "Guarantees". Clean-up is a manual, deliberate decision. |
| The node preparation above | It changes the node's storage, network and access control. |
| The worker **base** image | It is a supply-chain input you choose and verify (see above). |
| Cloudflare account setup | Ansible never automates a third-party account. |
| The Session runtime, Hermes | Separate components, outside a first deployment. |
| Privileged guest creation without `homelab_pve_root_steps` | Needs `root@pam`; you decide whether Ansible may act as root on the host. |

## First deployment, step by step

All commands run in `deploy/ansible` on the control node with
`-i inventory/<site>/hosts.yml` and `--ask-vault-pass` (or
`--vault-password-file <file>`). Before each run, `ansible-inventory --graph`
shows what the inventory names. Times are from the nested test run.

1. **Control node.** `make venv` (pip with `--require-hashes`) and
   `make collections` (downloads the pinned collections and checks their
   sha256 before installing). `make lint` is optional.
2. **Prepare the node** as described above (storage, bridge, template,
   operator token, SSH with a pinned host key, CA file).
3. **Inventory.**
   - Copy `inventory/example` to `inventory/<site>` (ignored by Git) and
     replace every documentation value (see "Settings you must set").
   - Create `group_vars/all/vault.yml` from `vault.example.yml`, fill it in,
     `ansible-vault encrypt` it, and delete the example file from your copy.
     Generate tokens with
     `python3 -c 'import secrets; print(secrets.token_urlsafe(48))'`. Leave
     `vault_homelab_pve_controller_token` out when `proxmox.yml` creates the
     token (step 4).
4. **Proxmox prerequisites.** `ansible-playbook proxmox.yml` reads and
   reports (and fetches the CA file, step 2). Then create what is missing:
   `-e homelab_pve_prereqs_mode=apply -e homelab_pve_create_controller_token=true`
   (with `homelab_pve_vault_password_file` set). The token goes into
   `group_vars/all/pve_controller_token.vault.yml`. A rerun changes nothing.
5. **Guests.** `ansible-playbook guests.yml -e homelab_pve_root_steps=true`
   (or create the K3s guest by hand first). About 2 minutes.
6. **K3s server.** `ansible-playbook k3s-server.yml`. About 12 minutes
   (every task in a guest is a `pct exec` round trip).
7. **Build.** `ansible-playbook build.yml` builds the binaries, the UI and
   `codex-agentd` from one exported Git tree into
   `<artifact root>/<tree>/` and writes the **release receipt**
   `<private dir>/release-receipt.json`. Every later playbook takes
   `homelab_release_tree` from that receipt and prints the tree it uses
   (with a warning when an explicit `homelab_release_tree` differs from the
   receipt); you never copy the tree by hand (set `homelab_release_tree`
   only to roll back). The receipt is read on the control node, so with a
   separate build host set `homelab_release_tree` explicitly. Steps 4-7
   together are `site.yml`.
8. **Worker image.** Make the base image (above), clone the mirror bare
   (`git clone --bare <this repository> /srv/codex-mirror/agent-homelab.git`,
   then read its `git -C <mirror> rev-parse refs/heads/main` into
   `homelab_worker_mirror_commit`), and set the image settings. Then
   `ansible-playbook worker-image.yml` (build 3-5 minutes, pin about 6). It
   prints the image digest; set
   `homelab_worker_image: localhost/codex-worker@sha256:<digest>`.
9. **Worker template.** About 8 minutes:

   ```sh
   ansible-playbook worker-template.yml -e homelab_pve_root_steps=true \
     -e homelab_confirm_create_template=<vmid> -e homelab_confirm_convert_template=<vmid>
   ```

10. **Controller.** `ansible-playbook controller.yml` (about 20 minutes on
    the first run, most of it copying the UI file by file). Intake stays
    paused (`homelab_controller_intake_paused: true` in the example). It
    ends with a read-back of health, readiness, the UI and gateway, the
    running environment and the listeners.
11. **Verify** (read-only, any time): `ansible-playbook verify.yml`. It
    prints one PASS/FAIL row per check and how many checks ran against how
    many were expected (26: 6 Proxmox, 13 K3s, 7 Controller). A check that
    did not run is a FAIL. To leave a component out deliberately (for
    example before step 10), pass
    `-e '{"homelab_verify_skip": ["controller"]}'` (a list; `k3s` and
    `controller` only); it is then reported as SKIPPED, never as PASS.
    The run ends with `VERIFIED: N of N expected checks ran, all PASS`, or
    fails with `NOT VERIFIED`: `--limit` is refused, and a tag selection or
    `--start-at-task` that skips the report fails the final gate. **A run
    that does not end with the `VERIFIED` line is not a verification.**
12. **First test task** (optional; not exercised yet). Open intake with
    `controller.yml --tags intake -e homelab_controller_intake_paused=false`,
    then run
    `first-task.yml -e homelab_first_task_confirm=submit-one-task`. It submits
    one task, starts at most one attempt and only reads the states back.

### Settings you must set

Documentation values below; the example inventory has every one of them.
Secrets go into `vault.yml` (see `vault.example.yml`), never into `main.yml`.

| Setting | Meaning | Example |
| --- | --- | --- |
| `ansible_host`, `ansible_user`, `ansible_private_key_file` (in `hosts.yml`) | SSH to the node as root | `192.0.2.10`, `root`, `/home/<user>/.config/homelab/node_ed25519` |
| `homelab_pve_api_url`, `homelab_pve_api_host`, `homelab_pve_node` | The API endpoint and the node's name | `https://192.0.2.10:8006`, `192.0.2.10`, `pve-node` |
| `homelab_pve_ca_file`, `homelab_pve_ca_fetch` | The API certificate's CA (above) | `{{ inventory_dir }}/pve-root-ca.crt`, `true` |
| `homelab_pve_operator_token_user`, `_id`, `vault_homelab_pve_operator_token_secret` | The operator token (step 5 of the preparation) | `ansible@pve`, `deploy` |
| `homelab_pve_storage`, `homelab_pve_storage_path` | The directory storage for root disks and its path | `local`, `/var/lib/vz` |
| `homelab_pve_bridge`, `homelab_guest_gateway`, `homelab_guest_nameserver` | The bridge and the guests' gateway and resolver | `vmbr0`, `192.0.2.1`, `192.0.2.53` |
| `homelab_pve_ostemplate` | The container template | `local:vztmpl/ubuntu-24.04-standard_24.04-2_amd64.tar.zst` |
| `homelab_pve_record_dir` | Root-only directory on the node for archives | `/var/lib/homelab-records` |
| `homelab_controller_vmid`, `homelab_k3s_vmid`, `homelab_worker_template_vmid` | Guest VMIDs (persistent guests outside 3000-4999; template 3900-3902) | `2300`, `2301`, `3900` |
| `homelab_controller_guest_address`, `homelab_k3s_guest_address`, `homelab_k3s_api_url` | Fixed guest addresses and the K3s API as the Controller reaches it | `192.0.2.30/24`, `192.0.2.31/24`, `https://192.0.2.31:6443` |
| `homelab_k3s_version`, `homelab_k3s_binary_sha256` | The pinned K3s release and the sha256 of its `k3s` binary (also checked against the release's `sha256sum-amd64.txt`) | `v1.37.0+k3s1` |
| `homelab_kueue_version`, `homelab_kueue_manifest_sha256` | The pinned Kueue release and the sha256 of its reviewed `manifests.yaml` | `v0.19.5` |
| `homelab_worker_image_base_archive`, `_base_sha256`, `_base_manifest`, `_base_layers` | The base image (above) | `/srv/codex-images/worker-base.tar`, `12` |
| `homelab_git_version`, `homelab_git_tarball_url`, `homelab_git_tarball_sha256`, `homelab_git_signature_url`, `homelab_git_release_key_url` | Git's signed release tarball on the Linux kernel archive (`pub/software/scm/git/`) and the release key (kernel `pgpkeys` repository); the key's fingerprint is pinned in `homelab_git_release_fingerprint` | `2.56.1` |
| `homelab_worker_mirror_source`, `homelab_worker_mirror_commit` | A **bare** clone of this repository and the commit its `refs/heads/main` names | `/srv/codex-mirror/agent-homelab.git` |
| `homelab_worker_repositories` | The worker's source policy: `Location` must be `/opt/codex-repositories/agent-homelab.git` (where the image keeps the mirror), `Transport: file`, `AllowFile: true` | see the example |
| `homelab_controller_repositories` | Repositories the Controller may fetch (same names as above) | see the example |
| `homelab_worker_image` | The gated image, by digest (printed by step 8) | `localhost/codex-worker@sha256:<digest>` |
| `homelab_controller_routes.cch.base_url`, `vault_homelab_model_route_api_key` | The model endpoint and its key | `https://llm-gateway.example.invalid/v1` |
| `homelab_worker_result_author_name`, `_email` | GitHub noreply identity of worker commits | `0+example@users.noreply.github.com` |
| `homelab_controller_retirement_optin` | You accept the retained executable line (see "Security notes") | `true` |
| `vault_homelab_*` | Every credential (see `vault.example.yml`) | |

The private directory on the control node (`homelab_private_dir`, default
under `$HOME/.local/share/codex-homelab`) holds the build artifacts, the
release receipt, the identity nonces and the worker image's work
directories; keep it on a filesystem with ~10 GB free.

### Check mode (`--check --diff`), stage by stage

Check mode never changes anything. Where a stage needs the output of an
earlier step that check mode does not produce, it reports what an apply run
would do (as a change) instead of failing:

| Playbook | What `--check --diff` shows |
| --- | --- |
| `proxmox.yml` | In apply mode, the list of what an apply run would create (pool, roles, user and token, ACL entries), reported as a change; nothing is sent. Needs the CA file: on a fresh control node check mode stops with that reason (it does not write the file); run once without `--check` first, or copy it by hand. |
| `guests.yml` | Guests that would be created; existing guests are checked. |
| `k3s-server.yml` | On a guest without K3s: one "would install K3s ..." change, and nothing that needs the binary or the API. With K3s running: the real differences, and the queues only once the Kueue API exists. |
| `build.yml` | A complete build of this tree: nothing to do. Otherwise: "would build tree ...". |
| `worker-image.yml` | Not supported; the play stops with that message (every step needs the previous step's output). |
| `worker-template.yml` | Without the template: a clear refusal ("does not exist"). |
| `controller.yml` | The files that would change. Units not yet installed are reported as "would install and start"; a Kubernetes token that only an apply run can read is noted, not refused. The read-back runs only in apply mode. |
| `template-upgrade.yml`, `first-task.yml` | Not meaningful (they act on the confirmed target); use the confirmations instead. |

### Restarting after a failure

Every stage can be rerun after a failure; nothing has to be deleted by hand:

- `build.yml` builds each attempt into a new work directory and a staging
  directory that becomes `<artifact root>/<tree>/` only after its manifest is
  written. An interrupted attempt is left as it is; the next run starts a new
  one. Attempt names carry a timestamp and a random suffix and are created
  with an exclusive `mkdir`, so a name never comes back, even after you
  removed directories by hand, and nothing of an interrupted attempt can be
  published.
- `worker-image.yml` keeps one work directory per set of inputs. Every step
  (Git build, Git layer, worker layer, derived image) writes into its own
  numbered attempt directory and is finished only when its completion
  receipt `<step>-<n>.json` exists; that receipt is written only by the run
  that produced the output. A rerun reuses finished steps and starts an
  unfinished one in a new directory; the tools themselves write to a
  `.pending` name and link the output only after their checks. The build
  root and the gate's rootfs work the same way. Every run prints how many
  unfinished attempt directories it found (kept, never deleted).
- On the K3s server, the preload archive is exported to a pending name and
  becomes `worker-image-pinned.tar` only after its check passed.
- Abandoned attempt directories are never deleted by the playbooks; remove
  them yourself when you need the space.

## What each playbook does

| Playbook | Hosts | Changes |
| --- | --- | --- |
| `site.yml` | all | `proxmox.yml`, `guests.yml`, `k3s-server.yml`, `build.yml` in order |
| `proxmox.yml` | control node (API), Proxmox host (CA file) | reads and reports (default); apply mode creates absent pool, roles, ACL entries and, opt-in, the user and token |
| `guests.yml` | API + Proxmox host | creates the Controller guest through the API if absent; creates the K3s guest as root if absent and allowed; checks identity; starts them |
| `k3s-server.yml` | K3s guest | pinned K3s binary (checked against the release's checksums), config with the control taint and agent token, containerd drop-in, tolerating addons rendered by `tools/provisioning/render_k3s_addons.py`, namespace, accounts, RBAC (`deploy/kubernetes` plus the namespaced Role), Kueue with the control-taint toleration and the queues (`deploy/kueue`), the two Secrets and the Controller's token Secret |
| `build.yml` | build host | builds from one exported Git tree (`CGO_ENABLED=0 -mod=readonly -trimpath -buildvcs=false`, Go version and Node major enforced); writes `manifest.json` with every sha256 and the release receipt |
| `controller.yml` | host, K3s guest, Controller guest | reads the CAs and the Controller's token; validates every input against the binaries' start-up rules; installs the release tree (hashes compared); renders `0600` root-owned configuration, units and the intake drop-in; restarts only what changed; reads back health, loopback listeners and the running environment |
| `worker-image.yml` | build host + K3s guest | builds the worker image with `tools/provisioning/worker_image_*.py`, runs the offline in-image gate, then imports it and names it by digest on the K3s server |
| `worker-template.yml` | host, K3s guest, template guest | first creation of the template (root steps, two confirmations) |
| `template-upgrade.yml` | Controller + host | new image into a **copy** of the template disk (`pct template` names it `base-<vmid>-disk-<n>.raw`; the copy gets the next `vm-<vmid>-disk-<n>.raw`), archive checked against the confirmed digest, pointer switch; once per image |
| `verify.yml` | all | read-only PASS/FAIL table with the count of checks that ran |
| `first-task.yml` | Controller guest | optional, confirm-gated single task |

### The worker image build

`worker-image.yml` orders the repository's tools and checks their outputs.
The domain logic stays in the tools: `worker_image_rootfs.py`,
`worker_image_layers.py`, `worker_image_derive.py` and
`worker_image_check.py`.

- **Inputs.** The work directory is named after every input (release tree,
  base manifest, mirror commit, Git version); `inputs.json` records them,
  and a directory made from other inputs is refused, never reused. Before
  anything runs, the play checks that a release receipt exists, that the
  mirror source is a bare repository, and that the worker repository points
  at the image's mirror path.
- **Steps:**
  1. **Build root.** The base archive is checked against its sha256 and
     assembled offline.
  2. **Git from the signed upstream tarball.** The release key's primary
     fingerprint must equal the pinned value (and an optional second copy of
     the key must match). The signature must produce `VALIDSIG` with that
     full fingerprint. Git is built twice without network inside the base's
     userland, and the two install trees must be identical.
  3. **Layers and image.** A Git layer and a worker layer: `codex-agentd`
     from the same release as the Controller, the Go toolchain and the
     pinned mirror. Their receipts are checked against the files and the
     inputs. Then the derived OCI archive.
  4. **Gate G (mandatory, offline).** It runs in a rootfs assembled from the
     derived archive and checks:
     - the expected number of layers and the release's agentd hash;
     - the Git version and Git's library links;
     - three runs of `codex-agentd -self-test-source`: a real source checkout
       on one CPU within 15 s, with the policy bound under a tmpfs at `/run`;
     - the route's tools.

     No variable or tag skips the gate. The pin step refuses a build without
     a gate result for exactly these inputs. Two further read-only checks of
     the reference procedure are not automated here: no foreign Git
     executable, and the gate fails on the old image.
  5. **Pin.** On the K3s server: import, add the digest name, export both
     names into one archive (checked), and inspect the image as containerd
     unpacked it (in `<record dir>/mnt`, created by the play).
- The self-test runs `codex-agentd`, which refuses to run without
  `homelab_controller_retirement_optin: true`.

## Day-2 operations

| Task | How |
| --- | --- |
| Upgrade the Controller, gateway and UI | Check out the new revision, run `build.yml`, then `controller.yml`. A new tree gets its own directory; units switch to it and only changed services restart. |
| Roll back | `controller.yml -e homelab_release_tree=<previous tree>` (the old tree is still installed and its artifacts are still in the artifact root). The release receipt keeps naming the last build; set the variable in the inventory to stay on the older tree. |
| Pause or resume intake | `controller.yml --tags intake -e homelab_controller_intake_paused=true` (or `false`). Paused: new work is refused with `503 intake_paused`; observation, cancellation and settlement continue. The switch is read at start-up, so the Controller restarts. |
| Rotate a credential | Change it in the vault and run `controller.yml` (or `k3s-server.yml` for the Kubernetes Secrets). The principals file stores only sha256 hashes. Rotate the Proxmox token in Proxmox by hand first, then the vault. |
| Rebuild the worker image | Pause intake; run `worker-image.yml`; run `template-upgrade.yml -e homelab_confirm_template_upgrade=<vmid>:<digest-hex>`; run `controller.yml` with the new `homelab_worker_image`; verify; resume intake when satisfied. Roll back with the reverse pointer switch printed by the upgrade and the previous digest. |
| Back up the database | Pause intake and wait until no attempt runs, then `sqlite3 /var/lib/codex-controller/controller.sqlite ".backup <file>"` to a root-only location. Keep `/etc/codex-controller/worker-control-master` with it: existing attempts depend on it. Also back up the guests with your usual Proxmox backup job. |
| Read the state | `verify.yml`. |

## Optional: console behind Cloudflare Access

1. In your Cloudflare account, by hand:
   - Create a tunnel and copy its connector token.
   - Add a public hostname that points to `http://127.0.0.1:8081`, the UI
     backend's loopback listener.
   - Create an Access application for that hostname with your policy, and
     copy its application audience (AUD) tag.
2. In the inventory, set:
   - `homelab_ui_access_enabled: true`;
   - `homelab_ui_access_team` (the `<team>` part of your Access team domain);
   - `homelab_ui_access_aud` (the 64-hex tag);
   - `homelab_ui_public_origin` (the console's exact `https://` origin);
   - `homelab_cloudflared_sha256`;
   - the connector token in the vault (`vault_homelab_cloudflared_tunnel_token`).
3. Run `controller.yml`. The UI backend then verifies every browser
   request's Access token. Never let a proxy inject the operator bearer token
   for browser traffic. Details:
   [self-hosted UI, Cloudflare Access mode](../integrations/self-hosted-ui.md#cloudflare-access-mode).

### `k3s-pod` worker mode, read-only console, and TLS MCP gateway

The `controller` role defaults (`deploy/ansible/roles/controller/defaults/main.yml`)
also support:

- **`k3s-pod` mode** (`homelab_capacity_mode: k3s-pod`, `homelab_worker_pod_hardening: true`,
  `homelab_worker_ephemeral_storage_limit: 8Gi`, `homelab_worker_active_deadline_seconds: "1800"`,
  `homelab_worker_node_selector: codex.homelab/role=worker`): runs ephemeral
  hardened worker Pods scheduled via Kueue on a dedicated KVM K3s worker VM
  without requiring runtime Proxmox LXC cloning. Keep `ephemeral-storage` quota
  configured in `deploy/kueue/codex-queues.yaml`. An attempt that reaches the
  deadline fails, and frees its capacity once its Pods are proven ended
  ([details](../operations.md#worker-jobs-that-fail-on-the-platform)).
- **Read-only Task Console** (`homelab_ui_read_only: true`): sets
  `TASK_UI_READ_ONLY=true` on `codex-task-ui-bff` so browser views remain
  strictly diagnostic while Hermes Kanban schedules work (`403 read_only_mode`
  on mutations).
- **Private TLS MCP gateway** (`homelab_gateway_principals_file`,
  `homelab_gateway_tls_cert`, `homelab_gateway_tls_key`): serves HTTPS/TLS on a
  firewall-restricted private address (such as `192.0.2.30:8090`) with
  per-principal tool allowlists and per-principal Controller credentials.

## Security notes

- **Vault.** `vault.yml` holds every credential and nothing else: the
  operator's token secret, the K3s agent token, the optional Kubernetes
  token, the model provider key, every bearer token and the tunnel token. The
  Controller's Proxmox token is in `pve_controller_token.vault.yml` when
  `proxmox.yml` created it, and only then not in `vault.yml` (see "One source
  for the Controller's token"). Encrypt both, keep the password file outside
  the repository (`0600`), and never commit a site inventory.
- **No secret in output.** Every task that reads, sends or derives a
  credential is `no_log: true` (enforced by the contract test, including
  aliases), so `--diff` never shows a secret file. Read-backs print only
  status codes, key names and match/mismatch.
- **Files.** Every file with a credential is root-owned, mode `0600`, with
  one link. The playbook checks this before any restart.
- **Listeners.** The Controller, the gateway and the UI backend listen on
  loopback only. The playbook refuses any other address, and the read-back
  fails on a non-loopback listener on their ports. Every Controller route
  except health and readiness requires a named principal. Reach the gateway
  only over a private path you control.
- **Retained executable opt-in.** The Controller and `codex-agentd` refuse to
  start unless `HOMELAB_LEGACY_EXECUTABLE_UNFREEZE` carries the documented
  value; their refusal calls the line "retired and frozen"
  ([Controller README](../../cmd/controller/README.md#start-and-stop)).
  - This line of the code has **known retained defects**, listed in the
    [frozen audit disposition](../migration/frozen-audit-disposition-2026-10-14.md#legacy-go-executable-guard-n02).
    For example, the legacy agentd control and result endpoints have no
    caller authentication. Read it before you set the opt-in.
  - The roles write the value, and deploy the Controller at all, only with
    `homelab_controller_retirement_optin: true`. That states that you have
    read that list and accept it.
- **Supply chain.**
  - Collections are pinned with a sha256 lock, and control-node Python
    packages with `--require-hashes`.
  - The K3s binary, the Kueue manifest, cloudflared, the Git tarball and the
    optional Go tarball are pinned by sha256; Git is also checked by
    signature.
  - The Ubuntu container template and the guests' apt packages rely on
    Proxmox VE's and Ubuntu's own verification; the npm and Go module
    downloads of `build.yml` rely on the lock files; the worker base image is
    pinned by the digest you record.
  - The Proxmox VE API certificate is always verified (with the node's CA
    file); nothing is fetched by `curl | sh`.

## Validation of the playbooks (for contributors)

- `tests/provisioning/test_ansible_deploy.py` (registered in
  `scripts/run-python-contracts.py`) runs the safety policy in
  `tests/provisioning/ansible_policy.py` (standard library and PyYAML only)
  on the tree and on 123 planted defects; each must be found for its reason.
- It also checks the Controller's templates against start-up rules read from
  the binaries' source, and holds the playbooks to the fixes of the
  2026-12-13 test run (one test per finding).
- With Jinja2 installed, it renders the Controller's templates as well.
  **Harness-only:** with ansible-core installed (the `make venv`
  environment), it renders the playbooks' own Jinja expressions with
  ansible-core itself, and with `community.proxmox` it checks the
  collection's disk argument handling. Without them only those tests skip.
- `make lint` in `deploy/ansible` runs `--syntax-check` on every playbook and
  `ansible-lint --profile production`.
