# Deploying agent-homelab with Ansible

This is the entry point for anyone who wants to run agent-homelab on their own
Proxmox VE host. The playbooks live in [`deploy/ansible`](../../deploy/ansible).

> **Status (2026-12-12): early. Read this box before you start.**
>
> **What was executed while the playbooks were validated:**
> - `ansible-playbook --syntax-check` on every playbook, and `ansible-lint` with
>   the production profile.
> - The offline contract tests in `tests/provisioning/test_ansible_deploy.py`.
>   They also plant 87 defects in a copy of the tree, and each one must be
>   found by the reason it was planted for.
> - The `controller` role, run locally into a temporary directory. It ran in
>   check mode, then applied twice (the second run changed nothing), with and
>   without Cloudflare Access mode. String `false` values passed with `-e` were
>   handled correctly.
> - The real Controller, MCP gateway and UI backend binaries started on the
>   files that local run rendered, and answered health, authentication and MCP
>   `initialize` requests.
> - A scratch harness: a mock Proxmox API, a fake `pct`/`debugfs` and a fake
>   `/etc/pve/lxc` directory, with the real playbooks run against them.
>   - `proxmox.yml` in apply mode created the token. The vault file it wrote
>     decrypts to the mock's secret, and the controller role rendered the
>     token from it.
>   - A rerun sent no change.
>   - In verify mode, roles that are present, absent and different were
>     reported correctly. A role was replaced only when named exactly.
>   - The identity bypass matrix passed (see "Guarantees").
>
> **What was NOT executed (unproven until a scratch deployment has run):**
> - Every Proxmox-side step: the prerequisites in verify and apply modes, the
>   token creation, the identity checks against real guest configurations,
>   creating guests through the API and as root, the raw LXC keys, start, stop
>   and template conversion.
> - Every K3s-side step: the K3s installation and its addons, RBAC, Kueue,
>   the Secrets and the token issuance.
> - `build.yml` as a playbook, `worker-image.yml` (build, gate and pin),
>   `worker-template.yml`, `template-upgrade.yml`, `verify.yml`,
>   `first-task.yml`, the Cloudflare connector (`ui_access`), and the
>   Controller role inside a real guest.
> - The project as a whole has **not yet completed an end-to-end task on the
>   current build**.
>
> The Session runtime (persistent Sessions) and the Hermes scheduler are not
> deployed by these playbooks. Use `--check --diff` per stage, read every
> changed file, and expect to fix details for your environment.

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
      There is a hash allowlist, which is empty.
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
| Proxmox VE | 9.x (the reference deployment runs 9.3). One node. |
| Storage | A directory storage for root disks (raw files) with at least ~100 GB free: Controller 32 GB, K3s server 32 GB, template 16 GB, one 16 GB full clone per running task, and during a template upgrade a second copy of the template disk plus a 10 GiB reserve. Large build files go to a separate root-only directory on large storage (`homelab_pve_record_dir`). |
| Network | One bridge with DHCP for workers and fixed addresses for the two guests. The Controller must reach the Proxmox API (8006) and the K3s API (6443); workers must reach the K3s API. |
| Outbound internet | Control node: Python package index, Ansible Galaxy, GitHub releases (K3s, Kueue, cloudflared), the Go module proxy and the npm registry (build), the Go download site (when `homelab_go_install`), and the Git release directory on the kernel archive (worker image). Guests: the Ubuntu package mirrors (apt). Workers need no internet for the image (it is preloaded). |
| Container template | An Ubuntu standard container template on a storage with `vztmpl` content (the example names 24.04; the reference deployment runs 26.04). |
| Control node | Linux with Python 3.11 or newer, `git`, and SSH access as root to the Proxmox host (for root steps, identity checks and the template). For builds: Go 1.27.5 (or `homelab_go_install`, with `homelab_go_tarball_sha256` set to the published sha256 of `go1.27.5.linux-amd64.tar.gz`, `174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91` on the Go download page; Go 1.24.11 was required before 2026-12-13) and Node.js 22 with npm. For the worker image: `bwrap`, `gpg`/`gpgv`, `xz`, `taskset`. |
| Operator credential | An administrator's Proxmox API token for Ansible itself (role `Administrator` on `/` is the simple choice). It is used only by the playbooks, never by the Controller. Privileged containers cannot be created with any API token (see "Guests"). |
| Model provider | A Chat Completions endpoint that serves the model id `glm-5.3-flash`, and its API key. That is the single-provider route `cmd/controller` accepts. |
| Worker base image | An OCI layout archive of the worker base, with its sha256 and manifest digest (see "The worker image build"). |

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

Grant each entry to the user and to its token. With `privsep=1`, the token's
rights are the intersection of both. The token needs no `Pool.Allocate`
(pool membership on a clone is checked with `VM.Allocate` on the pool), no
`VM.Config.*`, `VM.Console`, `VM.Snapshot*`, `Sys.*`,
`Permissions.Modify` or `Datastore.Audit`, and nothing on `/`. The reference
deployment grants more. This minimum is **not yet proven by a live clone**.
If your version refuses a clone, add only the missing privilege, by hand,
and note why.

Without `-e homelab_pve_prereqs_mode=apply`, `proxmox.yml` only reads and
reports. To create the user and token by hand:

```sh
pveum user add codex-controller@pve --comment "agent-homelab Controller"
pveum user token add codex-controller@pve controller --privsep 1   # prints the secret once
# then: vault_homelab_pve_controller_token = codex-controller@pve!controller=<secret>
```

With `homelab_pve_create_controller_token: true` (and
`homelab_pve_vault_password_file`), the apply run creates them instead. It
does so only when both are absent. It writes the secret encrypted with your
vault password to `group_vars/all/pve_controller_token.vault.yml` and never
prints it. A rerun finds that file and changes nothing.

## Guests

| Guest | Mode | Settings | Created by |
| --- | --- | --- | --- |
| Controller | unprivileged (default) | `nesting=1` | the API, with the operator token (`guests.yml`) |
| K3s server | privileged | `nesting=1`, `/dev/kmsg`, `lxc.apparmor.profile: unconfined`, `lxc.mount.auto: proc:rw sys:rw` | a **root step** on the Proxmox host, or by hand |
| Worker template and its clones | privileged | `nesting=1`, `/dev/kmsg` | a **root step** on the Proxmox host, or by hand |

- **Why root steps.** Proxmox VE lets only `root@pam` create a privileged
  container, set its feature flags, or pass a device through. No API token
  can do it, so those steps run as root on the Proxmox host over SSH
  (`pct create`/`pct set`/`pct start`, `lineinfile` on
  `/etc/pve/lxc/<vmid>.conf`).
- **Root steps are off by default** (`homelab_pve_root_steps: false`). Then
  you create the privileged guests yourself, and the playbooks only check
  them:
  - use the same settings and the tags `homelab-managed;homelab-k3s` (or
    `homelab-template`); the exact `pct create` arguments are in
    `deploy/ansible/roles/guest/tasks/host_create.yml`;
  - then start the guest and write its marker:
    `pct exec <vmid> -- sh -c 'echo "agent-homelab component=k3s vmid=<vmid>" > /etc/homelab-managed'`.
- **Editing the cluster filesystem is untested.** Writing the raw keys with
  `lineinfile` on `/etc/pve` has not been tried on a real host.
- **The Controller guest's mode is a choice.** The reference deployment runs
  it privileged. Unprivileged is the safer default and is **not yet proven**
  live; set `homelab_controller_guest.unprivileged: false` to match the
  reference.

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

## Supported topology and what is not automated

Supported: one Proxmox VE node, one Controller guest, one K3s server guest,
one worker template in 3900-3902, workers in 3000-3899, all on one bridge.
The worker and template ranges are fixed in the Controller's code. Persistent
Sessions use 4000-4999. Keep the two persistent guests outside 3000-4999.

Not automated, on purpose:

| Item | Why |
| --- | --- |
| Deleting anything | See "Guarantees". Clean-up is a manual, deliberate decision. |
| The worker **base** image | The worker image is derived from a base OCI image that this repository does not yet provide a recipe for (see below). |
| Cloudflare account setup | Ansible never automates a third-party account. |
| The Session runtime, Hermes | Separate components, outside a first deployment. |
| Privileged guest creation without `homelab_pve_root_steps` | Needs `root@pam`; you decide whether Ansible may act as root on the host. |

## Run sequence

All commands run in `deploy/ansible` on the control node; add
`--ask-vault-pass` (or `--vault-password-file`). `--check --diff` is
meaningful per stage once the previous stages exist. On a fresh host, the
later stages' checks cannot read guests or clusters that do not exist yet, and
they stop with a clear message.

1. **Control node.** `make venv` (pip with `--require-hashes`) and
   `make collections` (downloads the pinned collections and checks their
   sha256 before installing).
2. **Inventory.**
   - Copy `inventory/example` to `inventory/<site>` (ignored by Git) and
     replace every documentation value. The guests are not inventory hosts;
     their VMIDs are the variables `homelab_controller_vmid`,
     `homelab_k3s_vmid` and `homelab_worker_template_vmid`.
   - Create `group_vars/all/vault.yml` from `vault.example.yml`, fill it in,
     run `ansible-vault encrypt` on it, and delete the example file from your
     copy. Generate tokens with
     `python3 -c 'import secrets; print(secrets.token_urlsafe(48))'`.
   - Pin `homelab_k3s_binary_sha256`. The play also checks it against the
     release's published `sha256sum-amd64.txt`; both come from the same
     release origin.
   - Pin `homelab_kueue_manifest_sha256` by hashing the release's
     `manifests.yaml` after reviewing it.
   - Set `homelab_controller_retirement_optin: true` if you accept running
     the retained executable line (see "Security notes"). Without it the
     roles refuse to deploy the Controller.
3. **Proxmox prerequisites.** `ansible-playbook proxmox.yml` reports what
   exists. Create what is missing by hand, or run with
   `-e homelab_pve_prereqs_mode=apply`.
4. **Guests.** `ansible-playbook guests.yml`, with
   `-e homelab_pve_root_steps=true` if Ansible may create the privileged K3s
   guest as root (otherwise create it by hand first).
5. **K3s server.** `ansible-playbook k3s-server.yml`.
6. **Build.** `ansible-playbook build.yml` builds the binaries, the UI and
   `codex-agentd` from one exported Git tree. Steps 3-6 together are
   `site.yml`.
7. **Worker image.** `ansible-playbook worker-image.yml` (long-running). It
   prints the image digest; set
   `homelab_worker_image: localhost/codex-worker@sha256:<digest>`.
8. **Worker template.**

   ```sh
   ansible-playbook worker-template.yml -e homelab_pve_root_steps=true \
     -e homelab_confirm_create_template=<vmid> -e homelab_confirm_convert_template=<vmid>
   ```

9. **Controller.** `ansible-playbook controller.yml`. Intake stays paused
   (`homelab_controller_intake_paused: true` in the example).
10. **Verify** (read-only, any time): `ansible-playbook verify.yml`.
11. **First test task** (optional). Open intake with
    `controller.yml --tags intake -e homelab_controller_intake_paused=false`,
    then run
    `first-task.yml -e homelab_first_task_confirm=submit-one-task`. It submits
    one task, starts at most one attempt and only reads the states back.

## What each playbook does

| Playbook | Hosts | Changes |
| --- | --- | --- |
| `site.yml` | all | `proxmox.yml`, `guests.yml`, `k3s-server.yml`, `build.yml` in order |
| `proxmox.yml` | control node (API) | reads and reports (default); apply mode creates absent pool, roles, ACL entries and, opt-in, the user and token |
| `guests.yml` | API + Proxmox host | creates the Controller guest through the API if absent; creates the K3s guest as root if absent and allowed; checks identity; starts them |
| `k3s-server.yml` | K3s guest | pinned K3s binary (checked against the release's checksums), config with the control taint and agent token, containerd drop-in, tolerating addons rendered by `tools/provisioning/render_k3s_addons.py`, namespace, accounts, RBAC (`deploy/kubernetes` plus the namespaced Role), Kueue and queues (`deploy/kueue`), the two Secrets and the Controller's token Secret |
| `build.yml` | build host | builds from one exported Git tree (`CGO_ENABLED=0 -mod=readonly -trimpath -buildvcs=false`, Go version and Node major enforced); writes `manifest.json` with every sha256 |
| `controller.yml` | host, K3s guest, Controller guest | reads the CAs and the Controller's token; validates every input against the binaries' start-up rules; installs the release tree (hashes compared); renders `0600` root-owned configuration, units and the intake drop-in; restarts only what changed; reads back health, loopback listeners and the running environment |
| `worker-image.yml` | build host + K3s guest | builds the worker image with `tools/provisioning/worker_image_*.py`, runs the offline in-image gate, then imports it and names it by digest on the K3s server |
| `worker-template.yml` | host, K3s guest, template guest | first creation of the template (root steps, two confirmations) |
| `template-upgrade.yml` | Controller + host | new image into a **copy** of the template disk, archive checked against the confirmed digest, pointer switch; once per image |
| `verify.yml` | all | read-only PASS/FAIL table |
| `first-task.yml` | Controller guest | optional, confirm-gated single task |

### The worker image build

`worker-image.yml` orders the repository's tools and checks their outputs.
The domain logic stays in the tools: `worker_image_rootfs.py`,
`worker_image_layers.py`, `worker_image_derive.py` and
`worker_image_check.py`.

- **Resumable.** Every step writes into a work directory named after all
  inputs (release tree, base manifest, mirror commit, Git version).
  `inputs.json` records them, and a directory made from other inputs is
  refused, never reused.
- **Steps:**
  1. **Build root.** The base archive is checked against its sha256 and
     assembled offline.
  2. **Git from the signed upstream tarball.** The release key's primary
     fingerprint must equal the pinned value (and an optional second copy of
     the key must match). The signature must produce `VALIDSIG` with that
     full fingerprint. Git is built twice without network inside the base's
     userland, and the two install trees must be identical.
  3. **Layers and image.** A Git layer and a worker layer: `codex-agentd`
     from the same release as the Controller, the Go toolchain and a pinned
     bare source mirror. Their receipts are checked against the files and
     the inputs. Then the derived OCI archive.
  4. **Gate G (mandatory, offline).** It runs in a rootfs assembled from the
     derived archive and checks:
     - the expected number of layers and the release's agentd hash (from the
       tool's receipt);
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
     unpacked it.
- **Base image requirements.**
  - A 12-layer linux/amd64 Debian bookworm (glibc 2.36) userland with
    `gcc`, `make`, the zlib and pcre2 headers, `prlimit`, `ldd`, `bash`,
    `python3` and the `codex` CLI.
  - The image check tool assumes 12 base layers: 12, then 13 with the Git
    layer, then 14 with the worker layer.
  - The self-test runs `codex-agentd`, which refuses to run without
    `homelab_controller_retirement_optin: true`.

## Day-2 operations

| Task | How |
| --- | --- |
| Upgrade the Controller, gateway and UI | Check out the new revision, run `build.yml`, then `controller.yml`. A new tree gets its own directory; units switch to it and only changed services restart. |
| Roll back | `controller.yml -e homelab_release_tree=<previous tree>` (the old tree is still installed and its artifacts are still in the artifact root). |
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

## Security notes

- **Vault.** `vault.yml` holds every credential and nothing else. That
  includes the operator's token secret, the Controller's Proxmox token, the
  K3s agent token, the optional Kubernetes token, the model provider key,
  every bearer token and the tunnel token. Encrypt it, keep the password file
  outside the repository (`0600`), and never commit a site inventory.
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
  - Nothing is fetched by `curl | sh`.

## Validation of the playbooks (for contributors)

- `tests/provisioning/test_ansible_deploy.py` (registered in
  `scripts/run-python-contracts.py`) runs the safety policy in
  `tests/provisioning/ansible_policy.py` (standard library and PyYAML only)
  on the tree and on 87 planted defects; each must be found for its reason.
- It also checks the Controller's templates against start-up rules read from
  the binaries' source.
- With Jinja2 installed, it renders the templates as well. Without Jinja2,
  only those rendering tests skip.
- `make lint` in `deploy/ansible` runs `--syntax-check` on every playbook and
  `ansible-lint --profile production`.
