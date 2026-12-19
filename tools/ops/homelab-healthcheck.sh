#!/usr/bin/env bash
# Read-only infrastructure health check run from the Proxmox host covering the
# Controller LXC, Hermes LXC, and KVM K3s worker VM.
set -euo pipefail

CONTROLLER_CTID="210"
HERMES_CTID="231"
K3S_HOST="ubuntu@192.0.2.20"
K3S_IDENTITY=""
K3S_VMID=""
QUOTA_WARN_PERCENT="80"

usage() {
  cat <<'EOF'
Usage: homelab-healthcheck.sh [options]

Options:
  --controller-ctid CTID  Proxmox LXC ID for Controller (default: 210)
  --hermes-ctid CTID      Proxmox LXC ID for Hermes Ops (default: 231)
  --k3s-host USER@IP      SSH target for KVM K3s worker VM (default: ubuntu@192.0.2.20)
  --ssh-key PATH          Optional SSH private key path for K3s VM
  --k3s-vmid VMID         Proxmox VMID for KVM K3s worker VM (uses qm guest exec instead of SSH)
  --quota-warn-pct N      Warn if custody usage reaches N percent (default: 80)
  -h, --help              Show this help
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --controller-ctid) CONTROLLER_CTID="${2:?}"; shift 2 ;;
    --hermes-ctid) HERMES_CTID="${2:?}"; shift 2 ;;
    --k3s-host) K3S_HOST="${2:?}"; shift 2 ;;
    --ssh-key) K3S_IDENTITY="${2:?}"; shift 2 ;;
    --k3s-vmid) K3S_VMID="${2:?}"; shift 2 ;;
    --quota-warn-pct) QUOTA_WARN_PERCENT="${2:?}"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

echo "=== Controller LXC ${CONTROLLER_CTID} ==="
pct exec "$CONTROLLER_CTID" -- bash -s -- "$QUOTA_WARN_PERCENT" <<'EOF'
set -euo pipefail
WARN_PCT="$1"
for unit in codex-controller-v3 codex-mcp-gateway codex-task-ui-bff; do
  printf '%s=%s\n' "$unit" "$(systemctl is-active "$unit")"
done
if systemctl list-unit-files codex-custody-check.timer --no-legend | grep -q .; then
  printf 'codex-custody-check.timer=%s\n' "$(systemctl is-active codex-custody-check.timer)"
fi
curl -fsS http://127.0.0.1:8080/ >/dev/null
echo "ui_index=200"
sqlite3 /var/lib/codex-controller/controller.sqlite "
SELECT 'capacity_nodes', count(*) FROM capacity_nodes;
SELECT 'unknown_attempts', count(*) FROM task_attempts WHERE state='UNKNOWN';
SELECT 'open_release', count(*) FROM release_progress WHERE state!='COMPLETED';
"
if [ -x /usr/local/bin/codex-custody ]; then
  CUSTODY_JSON="$(/usr/local/bin/codex-custody \
    --db /var/lib/codex-controller/controller.sqlite \
    --execution-config /etc/codex-controller/revival-20261110/execution.json \
    --max-usage-pct "$WARN_PCT" \
    --check-invariants)"
  python3 - "$CUSTODY_JSON" <<'PY'
import json, sys
d = json.loads(sys.argv[1])
print("custody_keys=%s settled=%s live=%s used_bytes=%s usage_pct=%s%%" % (
    d["total_keys"], d["settled_keys"], d["live_keys"], d["total_bytes"], d["usage_percent"]
))
PY
fi
EOF

echo "=== Hermes LXC ${HERMES_CTID} ==="
pct exec "$HERMES_CTID" -- bash -lc '
set -euo pipefail
for unit in $(systemctl list-unit-files "hermes*.service" "cloudflared-hermes.service" --no-legend | awk "{print \$1}" | sort -u); do
  printf "%s=%s\n" "${unit%.service}" "$(systemctl is-active "$unit" || true)"
done
if systemctl list-unit-files homelab-kanban-bridge.timer --no-legend | grep -q .; then
  printf "homelab-kanban-bridge.timer=%s\n" "$(systemctl is-active homelab-kanban-bridge.timer)"
fi
'

K3S_CHECK_CMD=$(cat <<'K3SEOF'
set -euo pipefail
sudo k3s kubectl get nodes -o wide
sudo k3s kubectl get clusterqueue codex -o jsonpath='kueue_admitted={.status.admittedWorkloads} pending={.status.pendingWorkloads} reserving={.status.reservingWorkloads}{"\n"}'
sudo k3s kubectl -n codex get jobs,pods,workloads -o name
K3SEOF
)

if [ -n "$K3S_VMID" ]; then
  echo "=== K3s VM (VMID ${K3S_VMID}) ==="
  QM_OUT="$(qm guest exec "$K3S_VMID" -- bash -c "$K3S_CHECK_CMD")"
  python3 - "$QM_OUT" <<'PY'
import json, sys
d = json.loads(sys.argv[1])
out = d.get("out-data", "")
err = d.get("err-data", "")
if out:
    sys.stdout.write(out)
if err:
    sys.stderr.write(err)
sys.exit(int(d.get("exitcode", 1)))
PY
else
  echo "=== K3s VM (${K3S_HOST}) ==="
  SSH_OPTS=(-o BatchMode=yes)
  if [ -n "$K3S_IDENTITY" ]; then
    SSH_OPTS+=(-i "$K3S_IDENTITY")
  fi
  ssh "${SSH_OPTS[@]}" "$K3S_HOST" "$K3S_CHECK_CMD"
fi
