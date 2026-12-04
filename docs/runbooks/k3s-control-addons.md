# Durable addons on the tainted K3s server

K3SDNS is a source-only repair. Keep `codex-control=true:NoSchedule`; only the
three named system Deployments gain this toleration:

```yaml
key: codex-control
operator: Equal
value: "true"
effect: NoSchedule
```

Ordinary workloads receive no new toleration or admission exemption. This taint
is a scheduling boundary, not authorization against users allowed to set their
own tolerations or `nodeName`. No worker, Controller or Hermes change is needed.

## Source and mechanism

`deploy/bootstrap/v3/Invoke-V3Migration.ps1` lists phases and refuses execution;
the V2 bootstrap is frozen. `docs/migration/p8-p10-k3s-lxc-2026-09-19.md` records
the historical installation and deliberate taint. There is no existing K3s
server installer to amend. The new provisioning entry is
`tools/provisioning/render_k3s_addons.py` plus this ordered installation procedure.
For a new server, merge `deploy/k3s/control-taint.yaml.example` into its reviewed
configuration before the first start. Existing units keep
`--node-taint codex-control=true:NoSchedule` and all their other arguments.
`versions.lock` is a source pin, not proof of the currently installed version.

The upstream [K3s AddOns documentation](https://docs.k3s.io/installation/packaged-components)
describes these behaviors: manifests under the server manifests directory are
applied at startup and on change; packaged manifests are rewritten at startup;
an adjacent file with `.skip` appended prevents a manifest from being processed
without removing already installed resources. `--disable` instead uninstalls
the packaged component. The [K3s Helm documentation](https://docs.k3s.io/helm)
describes `HelmChartConfig` values for an actual `HelmChart`; it is not an overlay
on raw Deployment manifests. The [server options](https://docs.k3s.io/cli/server)
document `--node-taint`, `--data-dir` and component disabling.

We use `.skip` plus separately named custom AddOns, rendered from the installed
packaged files. This avoids maintaining copies of upstream images, RBAC, DNS
addresses, Corefiles or storage configuration in source. The renderer changes
only the exact three Deployment pod-template tolerations, and rejects unknown
workloads, duplicate/missing targets and conflicting control tolerations.
Do not edit a packaged manifest or combine this procedure with `--disable`.
Do not delete the old AddOn objects: their resource inventories may still
reference the same objects. All other metrics-server files remain managed by K3s.

| Packaged source, relative to the manifests directory | Adjacent marker | Custom replacement |
| --- | --- | --- |
| `coredns.yaml` | `coredns.yaml.skip` | `homelab-coredns.yaml` |
| `local-storage.yaml` | `local-storage.yaml.skip` | `homelab-local-path-provisioner.yaml` |
| `metrics-server/metrics-server-deployment.yaml` | `metrics-server/metrics-server-deployment.yaml.skip` | `homelab-metrics-server.yaml` |

These upstream links are references, **not freshly fetched evidence**. This
offline change did not inspect the live release or verify the manifest paths,
skip behavior on existing AddOns, cross-AddOn ownership transfer, DNS, restart
or upgrade behavior. Verify those on the exact deployed release in an approved
rehearsal before production rollout; a Helm-based or differently packaged release
requires a new reviewed mapping. The renderer fails rather than guessing.

The custom files and skip markers persist across a documented packaged-file
rewrite. They intentionally pin the addon manifests until the operator refreshes
them. **Automatic addon upgrades are not implemented.** Each K3s upgrade includes
the refresh procedure below; keeping an old bundle indefinitely would miss
upstream fixes and may become incompatible with the new API version.

## Symptoms and read-only diagnosis

Typical symptoms are cluster-name resolution failures, a `kube-dns` Service
without ready endpoints, and Pending CoreDNS, local-path-provisioner and
metrics-server Pods. Scheduling events mention the untolerated control taint.
A successful temporary patch that disappears after a restart matches this
failure; image pulls, resource exhaustion and other taints require separate diagnosis.

Run locally on the owner-identified K3s server using its authorized kubeconfig.
Keep output in private evidence; it can contain deployment topology. Do not
print environment files, join tokens or full credential-bearing unit contents.
Set `CONTROL_NODE`, `MANIFESTS`, `EVIDENCE`, `BUNDLE`, `SOURCE_COPY`, `K3S_VERSION`,
`CLUSTER_DOMAIN` and `PYTHON` from the private deployment record. `MANIFESTS` is the effective
data directory's `server/manifests` (default `/var/lib/rancher/k3s/server/manifests`),
not an assumed path. `PYTHON` selects Python 3.9+ with PyYAML 6.0.3, provisioned
on the staging machine; no Python installation on the server is required.

```sh
k3s --version
systemctl is-active k3s
k3s kubectl get nodes -o json
k3s kubectl get node "$CONTROL_NODE" -o jsonpath='{.spec.taints}'
k3s kubectl -n kube-system get deployment coredns local-path-provisioner metrics-server -o json
k3s kubectl -n kube-system get pods -o wide
k3s kubectl -n kube-system get events --field-selector reason=FailedScheduling
k3s kubectl -n kube-system get service kube-dns -o json
k3s kubectl -n kube-system get endpointslice -l kubernetes.io/service-name=kube-dns -o json
k3s kubectl -n kube-system get addons.k3s.cattle.io -o json
k3s kubectl -n kube-system get helmcharts.helm.cattle.io -o json
```

Privately inspect the effective server unit/configuration for the exact taint,
data directory, cluster domain, disable/skip settings and other overrides.
Confirm `CLUSTER_DOMAIN` against the rendered CoreDNS Corefile; use the effective
domain instead of assuming the upstream default. Read the three
packaged files and their hashes without modifying them. Confirm the exact
Deployment names/namespaces, matching AddOn source paths, and absence of another
reconciler. Abort on an API/read error, missing file, conflicting toleration,
unexpected ownership, absent taint or mismatched release. Do not infer success
from empty output. Confirm a single server; for multiple servers, stop here and
plan coordinated identical files on every server (K3s does not synchronize them).

## Ordered durable rollout on an existing cluster

One designated runtime operator owns the window. These are instructions for a
separately owner-confirmed live change, not authorization from a source commit.
Before **each** numbered mutation, append and flush durable intent in the private
operation record: target identity, source commit, input/output hashes, expected
state, exact submission and rollback. Submit once, record exit/result, read back.
On timeout or lost reply mark **UNKNOWN**, inspect filesystem/API/service state,
and stop dependent steps. Never retry a mutation to discover its outcome.

1. **Prepare and validate, before any service interruption.** Complete diagnosis
   and the exact-release rehearsal above, including takeover reversal and renewed
   packaged reconciliation. Capture private copies of the three
   packaged files, existing Deployment JSON, existing custom files/skip markers
   (including proof of absence), and effective taint configuration. Keep relative
   paths in `SOURCE_COPY`. Record `k3s --version` independently as `K3S_VERSION`.
   Existing unowned custom files or skip markers block initial installation.
   Make a new private bundle directory outside the watched manifests directory:

   ```sh
   "$PYTHON" -B tools/provisioning/render_k3s_addons.py \
     --manifests-dir "$SOURCE_COPY" --k3s-version "$K3S_VERSION" \
     --output-dir "$BUNDLE"
   ```

   The output directory must not already exist. Read `receipt.json`, verify every
   input and output SHA-256, and compare parsed originals/replacements: only the
   three exact additions are allowed. Confirm all original images, service
   addresses, RBAC, storage paths and tolerations remain unchanged. Copy the
   reviewed bundle to private staging on the server, outside `MANIFESTS`, and
   verify hashes again. No bundle or live export belongs in Git. Abort before
   installation on any difference or incomplete output. I/O failure can leave a
   partial staging directory; retain it as evidence and do not install it.

2. **Stop reconciliation for the file transition.** Reserve a DNS/control-plane
   maintenance window from this stop until the checks in step 5 finish; DNS may
   be unavailable throughout, and its duration cannot be promised offline.
   Do not submit new workloads. Recheck target identity, exact source hashes and
   healthy/known service state. Record intent, then submit once:

   ```sh
   systemctl stop k3s
   ```

   Read back `systemctl show k3s -p ActiveState -p SubState -p MainPID` and require
   inactive/dead with no server process. API unavailability during the stop is
   expected, not proof of a successful stop. Abort file installation on ambiguous
   service state; do not run a kill/uninstall command. Retained workload processes
   may continue, but this is not a DNS availability guarantee.

3. **Install the three skips before their replacements, while K3s is stopped.**
   Record each file's intent. For each row in the table, confirm that its source
   still matches the receipt and that the original parent directories are real
   directories. Set `RELATIVE` to that row's marker path, then install it once:

   ```sh
   install -o root -g root -m 0600 "$BUNDLE/manifests/$RELATIVE" "$MANIFESTS/$RELATIVE"
   cmp "$BUNDLE/manifests/$RELATIVE" "$MANIFESTS/$RELATIVE"
   ```

   Read back mode/owner and the empty-file hash after each submission. Repeat
   those same commands with `RELATIVE` set to each custom replacement path only
   after **all three** skips are confirmed. The service remains stopped, so it
   cannot observe partial writes. Require a complete receipt match for all six
   files before continuing. Do not copy `receipt.json` into the watched directory,
   install temporary YAML there, overwrite original packaged files, or remove
   other metrics-server manifests. On a failure keep the service stopped and
   reconcile exact files; recovery is a separately recorded decision, not an
   automatic partial start.

4. **Start once.** Read back that all six files match, the original unit/config
   taint is unchanged, and no disable flags were introduced. Record start intent:

   ```sh
   systemctl start k3s
   ```

   Read service state, then API readiness (`k3s kubectl get --raw=/readyz`). Stop
   dependent steps on timeout or error; inspect the service journal privately,
   without repeating the start or replaying any cluster action.

5. **Verify convergence.** Check AddOn conditions/events for apply/ownership
   failures and compare all three live pod-template toleration arrays with the
   reviewed bundle. Run these read-only waits one at a time:

   ```sh
   k3s kubectl -n kube-system rollout status deployment/coredns --timeout=120s
   k3s kubectl -n kube-system rollout status deployment/local-path-provisioner --timeout=120s
   k3s kubectl -n kube-system rollout status deployment/metrics-server --timeout=120s
   ```

   Re-run diagnosis: require the server Ready with its original taint, all three
   Deployments available with the exact toleration, and ready `kube-dns`
   EndpointSlices. Resolve `kubernetes.default.svc.$CLUSTER_DOMAIN` using `nslookup`
   from an existing authorized worker diagnostic Pod; executing a diagnostic is
   separately recorded, submitted once with `kubectl exec`, and its exit/result
   retained. A ready endpoint alone is not DNS proof. Check ordinary workload
   templates have no new toleration; in the approved rehearsal, a synthetic Pod
   constrained to this server by `nodeSelector` or required node affinity,
   without the toleration, must remain unschedulable. Do not use `nodeName`,
   which bypasses the scheduler and invalidates this probe.
   Do not create production probe workloads implicitly. Fail the acceptance on
   lost taint, other widened tolerations, ownership errors or DNS failure.

6. **Prove restart persistence in the approved window.** Record a separate
   restart intent and submit `systemctl restart k3s` once. Read service/API state
   and repeat every check in step 5, including file hashes and actual resolution.
   This extends the DNS outage window. Abort and diagnose on failure; repeated
   restarts are not a repair. Store the exact K3s version, source commit, receipt,
   before/after evidence and verifier verdict. Close the window only on success.

## Upgrade and durable rollback

Before an approved K3s upgrade, retain the current bundle/receipt and prove the
skip mapping on the target release in rehearsal. If upstream changes file paths,
resource identities, packaging or ownership rules, block the upgrade until a
reviewed renderer/mapping exists; otherwise a new unskipped source could compete.
After the one authorized upgrade/restart, verify skips and old custom-file hashes
before taking any further action. The old custom addons retain the toleration,
but still use their previous images/settings. Copy the newly rendered packaged
files from that version, then repeat rollout steps 1–6 with a new bundle and
version. The intermediate combination must have passed rehearsal; do not run an
unvalidated old addon version with a new server. Upgrades are not complete until
the new addon bundle and DNS pass. Do not use an installer that drops the taint
or removes custom files. No upgrade, package fetch or compatibility probe ran here.

To roll back a **bundle update**, record a separate stop, read it back, restore
the prior verified custom files and all three skip markers, compare hashes,
then record a single start and repeat step 5. Preserve both bundles and evidence.
Do not remove resources, PVCs, AddOn objects or the taint.

To reverse the **initial takeover**, first settle any UNKNOWN and inspect current
resource ownership. In a separately approved window stop K3s and verify it is
stopped. Move only the six newly installed files into retained private rollback
storage outside `MANIFESTS` (record each move and read both locations back).
Restore exactly the prior presence/content of custom files/skip markers from
step 1; never delete a pre-existing marker. Start once and verify packaged AddOns
regain authority. Removing manifest files alone does not uninstall resources.
The packaged Deployments can lose the toleration again: expect DNS failure and,
if separately authorized, use the temporary repair below after reading back the
packaged state. Do not delete the custom AddOn objects as a cleanup shortcut.

## Temporary live patch and its rollback

This is emergency relief only, before durable takeover or after its verified
reversal. It is not restart-safe. Use a fresh operation-specific private
`EVIDENCE` directory (mode 0700) for each attempt; enable shell `set -C` to refuse
overwriting captured JSON or patch files. Retain that directory for rollback;
never reuse it for a later repair. Work on **one** of `coredns`,
`local-path-provisioner`, `metrics-server` at a time by setting `ADDON` to that
exact name. Keep the namespace fixed. Capture current JSON privately:

```sh
k3s kubectl -n kube-system get deployment "$ADDON" -o json > "$EVIDENCE/$ADDON.before.json"
TOLERATION='{"key":"codex-control","operator":"Equal","value":"true","effect":"NoSchedule"}'
jq --argjson t "$TOLERATION" '
  . as $d | (.spec.template.spec.tolerations // []) as $old |
  if any($old[]; (.key // "") == "" or .key == "codex-control") then
    error("existing control or wildcard toleration: inspect, do not overwrite")
  else [
    {op:"test", path:"/metadata/resourceVersion", value:$d.metadata.resourceVersion},
    {op:"add", path:"/spec/template/spec/tolerations", value:($old + [$t])}
  ] end' "$EVIDENCE/$ADDON.before.json" > "$EVIDENCE/$ADDON.patch.json"
```

Abort if either command fails. Review the patch; record intent and the before
resourceVersion, then make **one** submission:

```sh
k3s kubectl -n kube-system patch deployment "$ADDON" --type=json \
  --patch-file "$EVIDENCE/$ADDON.patch.json" -o name
```

Read the Deployment back, compare tolerations, wait for its rollout, and for
CoreDNS verify endpoints and actual DNS resolution. A conflict means no blind
retry; inspect fresh state and record a new decision. A lost reply is UNKNOWN
until read-back establishes whether that exact addition landed.

For rollback, require that this operation actually added the entry, no durable
custom AddOn is reconciling it, and the current tolerations still equal the
captured original plus exactly that entry. Read current JSON to
`$EVIDENCE/$ADDON.current.json`, then prepare a patch guarded by current
resourceVersion and the whole array. Restore just the tolerations field to its
captured prior value/presence, never the stale whole Deployment:

```sh
jq --slurpfile before "$EVIDENCE/$ADDON.before.json" --argjson t "$TOLERATION" '
  . as $now | $before[0].spec.template.spec as $old |
  (($old.tolerations // []) + [$t]) as $expected |
  if $now.spec.template.spec.tolerations != $expected then
    error("tolerations changed: stop and reconcile")
  else [
    {op:"test", path:"/metadata/resourceVersion", value:$now.metadata.resourceVersion},
    {op:"test", path:"/spec/template/spec/tolerations", value:$expected},
    (if $old | has("tolerations") then
       {op:"replace", path:"/spec/template/spec/tolerations", value:$old.tolerations}
     else {op:"remove", path:"/spec/template/spec/tolerations"} end)
  ] end' "$EVIDENCE/$ADDON.current.json" > "$EVIDENCE/$ADDON.rollback.json"
```

Abort on preparation failure. Record rollback intent, submit once using the same
`kubectl patch --type=json --patch-file` command with the rollback file, and read
back the exact prior field and rollout status. Removing the toleration can make
the addon Pending and take DNS down; obtain the outage decision first. Unknown
outcomes are read back, never replayed. Retain all evidence; no cleanup is implied.
