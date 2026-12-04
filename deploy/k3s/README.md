# K3s control-node addons

The existing server keeps `codex-control=true:NoSchedule`. Merge
`control-taint.yaml.example` into a new server's configuration; do not replace
an existing server configuration or remove its unit's taint flag.

`tools/provisioning/render_k3s_addons.py` prepares an offline bundle from the
installed K3s packaged manifests. It adds the exact toleration to CoreDNS,
local-path-provisioner and metrics-server, preserving all other parsed content.
It emits separate custom AddOns and `.skip` markers for their packaged sources.
It does not contact Kubernetes, install files or restart anything.

Use the [rollout and recovery runbook](../../docs/runbooks/k3s-control-addons.md).
The renderer needs Python 3.9+ and PyYAML 6.0.3 (available in the repository's
test environment). Generated bundles contain local configuration: keep them
outside Git in private storage, with their receipt and exact K3s version.
Refresh the bundle on each K3s upgrade; the custom addons do not automatically
inherit new upstream images or settings. Live acceptance remains required.
